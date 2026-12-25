package auth

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"flowcbt/backend/internal/config"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/argon2"
)

// ---------- Password (argon2id) ----------

type argonParams struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
	saltLength  uint32
	keyLength   uint32
}

func p() argonParams {
	// Parameter keamanan tetap; yang dikonfigurasi hanya jumlah operasi yang
	// boleh berjalan serentak agar host 2 GB tidak kehabisan memori.
	return argonParams{memory: 64 * 1024, iterations: 2, parallelism: 2, saltLength: 16, keyLength: 32}
}

type argonConcurrencyLimiter struct {
	mu  sync.RWMutex
	sem chan struct{}
}

var globalArgonLimiter = &argonConcurrencyLimiter{sem: make(chan struct{}, config.Argon2ConcurrencyFromEnv())}

// ConfigureArgon2Concurrency mengganti batas global tanpa pernah melebihi cap
// selama transisi: writer lock menahan acquirer baru dan seluruh slot channel
// lama dikumpulkan (operasi lama selesai) sebelum channel baru dipasang.
func ConfigureArgon2Concurrency(concurrency int) error {
	if concurrency < 1 || concurrency > 64 {
		return fmt.Errorf("concurrency Argon2 harus antara 1 dan 64")
	}
	l := globalArgonLimiter
	l.mu.Lock()
	defer l.mu.Unlock()
	old := l.sem
	for i := 0; i < cap(old); i++ {
		old <- struct{}{}
	}
	l.sem = make(chan struct{}, concurrency)
	return nil
}

func (l *argonConcurrencyLimiter) acquire(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// RLock ditahan sampai slot benar-benar diperoleh. Dengan demikian
	// Configure tidak dapat menguras/mengganti channel di antara pembacaan
	// pointer dan pengiriman slot yang dapat menyebabkan deadlock.
	l.mu.RLock()
	sem := l.sem
	select {
	case sem <- struct{}{}:
		l.mu.RUnlock()
		return func() { <-sem }, nil
	case <-ctx.Done():
		l.mu.RUnlock()
		return nil, ctx.Err()
	}
}

func HashPassword(password string) (string, error) {
	return HashPasswordContext(context.Background(), password)
}

// HashPasswordContext adalah bentuk context-aware untuk job/import batch.
func HashPasswordContext(ctx context.Context, password string) (string, error) {
	c := p()
	salt := make([]byte, c.saltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	release, err := globalArgonLimiter.acquire(ctx)
	if err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, c.iterations, c.memory, c.parallelism, c.keyLength)
	release()
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, c.memory, c.iterations, c.parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

func VerifyPassword(password, encoded string) bool {
	return VerifyPasswordContext(context.Background(), password, encoded)
}

// VerifyPasswordContext membatasi parameter hash yang diterima sebelum argon2
// mengalokasikan memori. Hash legacy yang normal tetap diverifikasi; encoded
// hash berbahaya/ekstrem ditolak alih-alih menjadi vektor memory-DoS.
func VerifyPasswordContext(ctx context.Context, password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var mem, iter uint32
	var par uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &iter, &par); err != nil {
		return false
	}
	// Batas verifikasi melindungi proses dari hash yang dimanipulasi. Parameter
	// hashing p() di atas tidak diubah atau diturunkan.
	if iter == 0 || iter > 10 || par == 0 || par > 16 || mem < 8*uint32(par) || mem > 256*1024 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 || len(salt) > 64 {
		return false
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) == 0 || len(key) > 128 {
		return false
	}
	release, err := globalArgonLimiter.acquire(ctx)
	if err != nil {
		return false
	}
	calc := argon2.IDKey([]byte(password), salt, iter, mem, par, uint32(len(key)))
	release()
	return subtle.ConstantTimeCompare(calc, key) == 1
}

// RandomToken menghasilkan token acak hex sepanjang n byte.
func RandomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func SHA256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ---------- JWT ----------

type Claims struct {
	UserID   string `json:"sub"`
	TenantID string `json:"tid,omitempty"`
	Role     string `json:"role"` // superadmin|owner|teacher|student
	Typ      string `json:"typ"`  // staff|student
	SID      string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

func SignAccessToken(secret string, c *Claims, ttl time.Duration) (string, error) {
	now := time.Now()
	c.RegisteredClaims = jwt.RegisteredClaims{
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		IssuedAt:  jwt.NewNumericDate(now),
		Issuer:    "flowcbt",
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(secret))
}

func VerifyAccessToken(secret, tokenStr string) (*Claims, error) {
	tok, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("metode signing tak terduga: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil {
		return nil, err
	}
	if claims, ok := tok.Claims.(*Claims); ok && tok.Valid {
		return claims, nil
	}
	return nil, fmt.Errorf("token tidak valid")
}

// ---------- Rate limiter in-memory per kunci (IP / akun) ----------

// Hard cap jumlah bucket. LRU mencegah IP/token acak menumbuhkan map tanpa
// batas bahkan ketika seluruh bucket masih segar.
const maxRateBuckets = 10000
const rateBucketTTL = time.Hour

type bucket struct {
	tokens    float64
	last      time.Time
	maxTokens float64
	refill    float64 // token per detik

	key     string
	element *list.Element
}

type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	lru     *list.List // depan = paling baru dipakai; belakang = kandidat eviksi
}

func NewRateLimiter() *RateLimiter {
	return &RateLimiter{buckets: map[string]*bucket{}, lru: list.New()}
}

// Allow mencoba mengambil 1 token untuk kunci: max per menit.
func (r *RateLimiter) Allow(key string, maxPerMinute int) bool {
	if key == "" || maxPerMinute <= 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.buckets == nil {
		r.buckets = map[string]*bucket{}
	}
	if r.lru == nil {
		r.lru = list.New()
	}
	refillPerSec := float64(maxPerMinute) / 60.0
	if b, ok := r.buckets[key]; ok {
		if b.element == nil {
			r.rebuildLRULocked()
		}
		elapsed := now.Sub(b.last).Seconds()
		if elapsed < 0 {
			elapsed = 0
		}
		b.maxTokens = float64(maxPerMinute)
		b.refill = refillPerSec
		b.tokens = min64(b.maxTokens, b.tokens+elapsed*b.refill)
		b.last = now
		r.lru.MoveToFront(b.element)
		if b.tokens >= 1 {
			b.tokens--
			return true
		}
		return false
	}

	if len(r.buckets) >= maxRateBuckets {
		r.evictStaleLocked(now)
		for len(r.buckets) >= maxRateBuckets {
			before := len(r.buckets)
			r.evictLRULocked()
			if len(r.buckets) == before { // defensif: jangan pernah melampaui cap
				return false
			}
		}
	}
	b := &bucket{
		key: key, tokens: float64(maxPerMinute) - 1, last: now,
		maxTokens: float64(maxPerMinute), refill: refillPerSec,
	}
	b.element = r.lru.PushFront(key)
	r.buckets[key] = b
	return true
}

// rebuildLRULocked juga mendukung bucket yang diisi langsung oleh test lama
// atau kode package-internal sebelum field LRU diperkenalkan.
func (r *RateLimiter) rebuildLRULocked() {
	if r.lru == nil {
		r.lru = list.New()
	}
	linked := 0
	for _, b := range r.buckets {
		if b.element != nil {
			linked++
		}
	}
	if linked == len(r.buckets) {
		return
	}
	type entry struct {
		key string
		b   *bucket
	}
	entries := make([]entry, 0, len(r.buckets))
	for key, b := range r.buckets {
		entries = append(entries, entry{key: key, b: b})
	}
	// Urut dari paling lama ke paling baru. PushFront membaliknya sehingga
	// belakang list benar-benar LRU. Tie-break deterministik membantu test dan
	// menghindari eviksi acak bila banyak bucket dibuat pada timestamp sama.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].b.last.Equal(entries[j].b.last) {
			return entries[i].key > entries[j].key
		}
		return entries[i].b.last.Before(entries[j].b.last)
	})
	r.lru.Init()
	for _, e := range entries {
		e.b.key = e.key
		e.b.element = r.lru.PushFront(e.key)
	}
}

func (r *RateLimiter) removeBucketLocked(key string, b *bucket) {
	if b != nil && b.element != nil {
		r.lru.Remove(b.element)
		b.element = nil
	}
	delete(r.buckets, key)
}

func (r *RateLimiter) evictLRULocked() {
	r.rebuildLRULocked()
	if r.lru == nil {
		return
	}
	for element := r.lru.Back(); element != nil; element = r.lru.Back() {
		key, ok := element.Value.(string)
		if !ok {
			r.lru.Remove(element)
			continue
		}
		if b, exists := r.buckets[key]; exists {
			r.removeBucketLocked(key, b)
			return
		}
		r.lru.Remove(element)
	}
}

// evictStaleLocked menghapus bucket usang (> rateBucketTTL).
func (r *RateLimiter) evictStaleLocked(now time.Time) {
	for key, b := range r.buckets {
		if now.Sub(b.last) > rateBucketTTL {
			r.removeBucketLocked(key, b)
		}
	}
}

func min64(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
