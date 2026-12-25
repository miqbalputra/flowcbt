package httpmw

// Pemeriksaan status CURRENT untuk JWT yang sudah valid.
//
// Batas revokasi yang disengaja:
//   - Record status/session di-cache maksimal 2 detik dan 4096 entri. Perubahan
//     status user/student/tenant pada instance lain terlihat paling lama setelah
//     TTL tersebut. Error DB tidak pernah di-cache dan selalu fail-closed.
//   - Issue/revoke session menginvalidasi cache lokal setelah commit. Flight yang
//     sudah berjalan ketika invalidasi terjadi tidak boleh mengisi cache lagi;
//     request yang sudah telanjur joins flight lama tetap memiliki batas saat
//     pemeriksaannya dimulai.
//   - Session generation adalah refresh_tokens.id yang ditulis sebagai JWT jti.
//     Access token baru hanya valid untuk row aktif dengan id yang sama; waktu
//     IssuedAt/created_at tidak dipakai sehingga rotasi tidak bergantung pada skew.
//     Token legacy tanpa jti tidak di-grandfather: bila masih ada sesi aktif ia
//     mendapat SESSION_LEGACY_REAUTH dan dapat ditukar melalui endpoint refresh
//     publik; bila tidak ada sesi aktif ia mendapat SESSION_REVOKED.
//   - Cache dibagi per subjek+session id. Generasi yang belum pernah dipakai
//     selalu miss sehingga token hasil login/refresh tidak tertahan oleh cache
//     generasi sebelumnya.
//     Instance lain dapat masih menerima token lama maksimal sampai TTL cache.
//   - Tiket SSE dibuat di route ber-RequireAuth dan berlaku 30 detik. Tiket yang
//     sudah diterbitkan serta koneksi SSE yang sudah terbuka tidak diputus oleh
//     middleware ini; tiket baru dan request HTTP biasa tetap diperiksa.
//
// Tidak ada goroutine latar belakang. Singleflight dibatasi oleh timeout dan
// maksimal 256 key; cache maksimal 4096 entri. Subjek baru saat flight penuh
// menerima 503 STATUS_CHECK_BUSY, sehingga VPS kecil tidak menerima query atau
// penggunaan memori yang tumbuh tak terkendali.

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

const (
	DefaultStatusDBTimeout    = time.Second
	DefaultStatusCacheTTL     = 2 * time.Second
	DefaultStatusCacheEntries = 4096
	DefaultStatusMaxFlights   = 256
)

// StatusQuerier dipenuhi oleh *pgxpool.Pool dan mudah diganti pada test.
type StatusQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type CurrentStatusOptions struct {
	DBTimeout       time.Duration
	CacheTTL        time.Duration
	CacheMaxEntries int
	MaxFlights      int
	DisableCache    bool
	Now             func() time.Time // khusus test deterministik
}

type statusRecord struct {
	missing          bool
	subjectStatus    string
	subjectRole      string
	tenantID         string
	tenantStatus     string
	merged           bool
	hasActiveSession bool
	latestSessionID  string
}

type statusCacheEntry struct {
	record  statusRecord
	stored  time.Time
	expires time.Time
}

type statusFlight struct {
	done       chan struct{}
	generation uint64
	waiters    int
	record     statusRecord
	err        *httpx.APIError
}

// CurrentStatusChecker memeriksa status dan generasi session dari DB Admin.
type CurrentStatusChecker struct {
	querier      StatusQuerier
	timeout      time.Duration
	cacheTTL     time.Duration
	maxEntries   int
	maxFlights   int
	disableCache bool
	now          func() time.Time

	mu         sync.Mutex
	cache      map[string]statusCacheEntry
	flights    map[string]*statusFlight
	generation uint64
}

func NewCurrentStatusChecker(querier StatusQuerier, opts CurrentStatusOptions) *CurrentStatusChecker {
	if opts.DBTimeout <= 0 {
		opts.DBTimeout = DefaultStatusDBTimeout
	}
	if opts.CacheTTL <= 0 {
		opts.CacheTTL = DefaultStatusCacheTTL
	}
	if opts.CacheMaxEntries <= 0 {
		opts.CacheMaxEntries = DefaultStatusCacheEntries
	}
	if opts.MaxFlights <= 0 {
		opts.MaxFlights = DefaultStatusMaxFlights
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &CurrentStatusChecker{
		querier: querier, timeout: opts.DBTimeout, cacheTTL: opts.CacheTTL,
		maxEntries: opts.CacheMaxEntries, maxFlights: opts.MaxFlights, disableCache: opts.DisableCache, now: opts.Now,
		cache: map[string]statusCacheEntry{}, flights: map[string]*statusFlight{},
	}
}

type currentStatusContextKey struct{}

type currentStatusContextValue struct {
	checker *CurrentStatusChecker
}

// WithCurrentStatusChecker WAJIB dipasang pada root router produksi sebelum
// modul didaftarkan. NewRouter selalu memasangnya, termasuk checker unavailable
// saat DB nil, sehingga produksi tidak diam-diam kembali menjadi stateless.
// Router modul standalone lama tanpa middleware ini mempertahankan perilaku
// RequireAuth lama untuk kompatibilitas test; jangan memakainya untuk deployment.
func WithCurrentStatusChecker(checker *CurrentStatusChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), currentStatusContextKey{}, currentStatusContextValue{checker: checker})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func checkerFromContext(ctx context.Context) (*CurrentStatusChecker, bool) {
	v, ok := ctx.Value(currentStatusContextKey{}).(currentStatusContextValue)
	return v.checker, ok
}

// InvalidateCurrentStatus dipanggil SETELAH commit issue/revoke session. Tanpa
// checker pada context ia menjadi no-op, sehingga test/modul standalone lama
// tetap kompatibel. Invalidasi hanya lokal; TTL membatasi instance lain.
func InvalidateCurrentStatus(ctx context.Context, userID, typ string) {
	checker, ok := checkerFromContext(ctx)
	if !ok || checker == nil {
		return
	}
	checker.Invalidate(userID, typ)
}

func statusSubjectPrefix(typ, userID string) string { return typ + ":" + userID + ":" }

func statusCacheKey(claims *auth.Claims) string {
	prefix := statusSubjectPrefix(claims.Typ, claims.UserID)
	if claims.ID != "" {
		// ID sesi baru tidak boleh memakai cache generasi sebelumnya. Ini
		// mencegah token hasil refresh ditolak hanya karena instance memiliki
		// record lama yang masih dalam TTL.
		return prefix + "session:" + claims.ID
	}
	return prefix + "legacy"
}

func (c *CurrentStatusChecker) Invalidate(userID, typ string) {
	if c == nil || strings.TrimSpace(userID) == "" || (typ != "staff" && typ != "student") {
		return
	}
	prefix := statusSubjectPrefix(typ, userID)
	c.mu.Lock()
	c.generation++
	for key := range c.cache {
		if strings.HasPrefix(key, prefix) {
			delete(c.cache, key)
		}
	}
	// Flight lama tetap diselesaikan untuk waiter lama, tetapi terlepas dari
	// map agar request baru tidak joins hasil yang mungkin sudah stale.
	for key := range c.flights {
		if strings.HasPrefix(key, prefix) {
			delete(c.flights, key)
		}
	}
	c.mu.Unlock()
}

func checkCurrentStatus(ctx context.Context, claims *auth.Claims, method string) *httpx.APIError {
	checker, configured := checkerFromContext(ctx)
	if !configured {
		// Kompatibilitas router modul standalone; root produksi selalu configured.
		return nil
	}
	if checker == nil {
		return statusUnavailableError()
	}
	return checker.Check(ctx, claims, method)
}

func statusUnavailableError() *httpx.APIError {
	return httpx.NewErr(http.StatusServiceUnavailable, "STATUS_CHECK_UNAVAILABLE", "Validasi status sesi tidak tersedia; request ditolak")
}

func statusTimeoutError() *httpx.APIError {
	return httpx.NewErr(http.StatusServiceUnavailable, "STATUS_CHECK_TIMEOUT", "Validasi status sesi melampaui batas waktu; request ditolak")
}

func statusBusyError() *httpx.APIError {
	return httpx.NewErr(http.StatusServiceUnavailable, "STATUS_CHECK_BUSY", "Validasi status sesi sedang penuh; coba lagi beberapa saat lagi")
}

func validateStatusClaims(c *auth.Claims, now time.Time) *httpx.APIError {
	if c == nil || strings.TrimSpace(c.UserID) == "" {
		return httpx.NewErr(http.StatusUnauthorized, "SESSION_INVALID", "Subjek sesi tidak valid")
	}
	if c.Typ == "pre2fa" {
		return httpx.NewErr(http.StatusUnauthorized, "UNAUTHORIZED", "Token pra-2FA tidak dapat mengakses resource")
	}
	if c.ExpiresAt != nil && !c.ExpiresAt.After(now) {
		return httpx.NewErr(http.StatusUnauthorized, "UNAUTHORIZED", "Sesi kedaluwarsa")
	}
	switch c.Typ {
	case "staff":
		switch c.Role {
		case "owner", "teacher", "superadmin":
			return nil
		}
	case "student":
		if c.Role == "student" && c.SID != "" && c.SID == c.UserID {
			return nil
		}
	}
	return httpx.NewErr(http.StatusUnauthorized, "INVALID_TOKEN_TYPE", "Tipe atau role klaim sesi tidak valid")
}

// Check memverifikasi klaim, record CURRENT, tenant, dan generasi session.
func (c *CurrentStatusChecker) Check(ctx context.Context, claims *auth.Claims, method string) *httpx.APIError {
	if c == nil {
		return statusUnavailableError()
	}
	if apiErr := validateStatusClaims(claims, c.now()); apiErr != nil {
		return apiErr
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	key := statusCacheKey(claims)
	record, apiErr := c.loadRecord(ctx, key, claims.Typ, claims.UserID)
	if apiErr != nil {
		return apiErr
	}
	return evaluateCurrentStatus(claims, record, method)
}

func (c *CurrentStatusChecker) loadRecord(ctx context.Context, key, typ, userID string) (statusRecord, *httpx.APIError) {
	now := c.now()
	c.mu.Lock()
	if !c.disableCache {
		if entry, ok := c.cache[key]; ok {
			if now.Before(entry.expires) {
				c.mu.Unlock()
				return cloneStatusRecord(entry.record), nil
			}
			delete(c.cache, key)
		}
	}
	if flight, ok := c.flights[key]; ok {
		flight.waiters++
		c.mu.Unlock()
		select {
		case <-flight.done:
			return cloneStatusRecord(flight.record), flight.err
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return statusRecord{}, statusTimeoutError()
			}
			return statusRecord{}, statusUnavailableError()
		}
	}
	if len(c.flights) >= c.maxFlights {
		c.mu.Unlock()
		return statusRecord{}, statusBusyError()
	}
	flight := &statusFlight{done: make(chan struct{}), generation: c.generation}
	c.flights[key] = flight
	c.mu.Unlock()

	record, apiErr := c.queryRecord(ctx, typ, userID)

	c.mu.Lock()
	flight.record = cloneStatusRecord(record)
	flight.err = apiErr
	if apiErr == nil && !c.disableCache && flight.generation == c.generation {
		c.storeCacheLocked(key, record, now)
	}
	if c.flights[key] == flight {
		delete(c.flights, key)
	}
	close(flight.done)
	c.mu.Unlock()
	return record, apiErr
}

func cloneStatusRecord(in statusRecord) statusRecord { return in }

func (c *CurrentStatusChecker) storeCacheLocked(key string, record statusRecord, now time.Time) {
	if len(c.cache) >= c.maxEntries {
		for k, entry := range c.cache {
			if !now.Before(entry.expires) {
				delete(c.cache, k)
			}
		}
	}
	if len(c.cache) >= c.maxEntries {
		oldestKey := ""
		var oldest time.Time
		for k, entry := range c.cache {
			if oldestKey == "" || entry.stored.Before(oldest) {
				oldestKey, oldest = k, entry.stored
			}
		}
		if oldestKey != "" {
			delete(c.cache, oldestKey)
		}
	}
	c.cache[key] = statusCacheEntry{
		record: cloneStatusRecord(record), stored: now, expires: now.Add(c.cacheTTL),
	}
}

const staffStatusQuery = `
	SELECT u.status, u.role, COALESCE(u.tenant_id::text,''), COALESCE(t.status,''),
	       (SELECT rt.id::text FROM refresh_tokens rt
	        WHERE rt.user_id=u.id AND rt.typ='staff'
	          AND rt.revoked=false AND rt.expires_at > now()
	        ORDER BY rt.id DESC LIMIT 1) AS latest_session_id
	FROM users u
	LEFT JOIN tenants t ON t.id=u.tenant_id
	WHERE u.id=$1`

const studentStatusQuery = `
	SELECT s.status, COALESCE(s.tenant_id::text,''), COALESCE(t.status,''),
	       (s.merged_into_id IS NOT NULL),
	       (SELECT rt.id::text FROM refresh_tokens rt
	        WHERE rt.user_id=s.id AND rt.typ='student'
	          AND rt.revoked=false AND rt.expires_at > now()
	        ORDER BY rt.id DESC LIMIT 1) AS latest_session_id
	FROM students s
	LEFT JOIN tenants t ON t.id=s.tenant_id
	WHERE s.id=$1`

func (c *CurrentStatusChecker) queryRecord(ctx context.Context, typ, userID string) (statusRecord, *httpx.APIError) {
	if c.querier == nil {
		return statusRecord{}, statusUnavailableError()
	}
	var record statusRecord
	var latestSessionID *string
	var err error
	if typ == "staff" {
		err = c.querier.QueryRow(ctx, staffStatusQuery, userID).Scan(
			&record.subjectStatus, &record.subjectRole, &record.tenantID, &record.tenantStatus, &latestSessionID,
		)
	} else {
		err = c.querier.QueryRow(ctx, studentStatusQuery, userID).Scan(
			&record.subjectStatus, &record.tenantID, &record.tenantStatus, &record.merged, &latestSessionID,
		)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return statusRecord{}, statusTimeoutError()
	}
	if ctx.Err() != nil {
		return statusRecord{}, statusUnavailableError()
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return statusRecord{missing: true}, nil
	}
	if err != nil {
		return statusRecord{}, statusUnavailableError()
	}
	if latestSessionID != nil {
		record.hasActiveSession = true
		record.latestSessionID = *latestSessionID
	}
	return record, nil
}

func evaluateCurrentStatus(claims *auth.Claims, record statusRecord, method string) *httpx.APIError {
	if record.missing {
		return httpx.NewErr(http.StatusUnauthorized, "SESSION_INVALID", "Subjek sesi tidak lagi tersedia")
	}
	if claims.Typ == "staff" {
		switch record.subjectStatus {
		case "active":
		case "pending_verification":
			return httpx.NewErr(http.StatusForbidden, "ACCOUNT_PENDING", "Akun belum aktif")
		case "suspended":
			return httpx.NewErr(http.StatusForbidden, "ACCOUNT_SUSPENDED", "Akun ditangguhkan")
		default:
			return httpx.NewErr(http.StatusForbidden, "ACCOUNT_STATUS_INVALID", "Status akun tidak valid")
		}
		if record.subjectRole != claims.Role {
			return httpx.NewErr(http.StatusForbidden, "ROLE_CHANGED", "Role akun berubah; silakan login kembali")
		}
	} else {
		if record.subjectStatus != "active" {
			return httpx.NewErr(http.StatusForbidden, "STUDENT_INACTIVE", "Siswa tidak aktif")
		}
		if record.merged {
			return httpx.NewErr(http.StatusForbidden, "STUDENT_MERGED", "Identitas siswa telah digabung; silakan login kembali")
		}
	}

	// Superadmin platform memang tidak memiliki tenant. Superadmin yang terikat
	// tenant mengikuti pemeriksaan tenant yang sama seperti staff lain.
	if !(claims.Typ == "staff" && claims.Role == "superadmin" && record.tenantID == "") {
		if record.tenantID == "" || record.tenantStatus == "" {
			return httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant sesi tidak ditemukan")
		}
		if claims.TenantID != record.tenantID {
			return httpx.NewErr(http.StatusForbidden, "TENANT_MISMATCH", "Tenant klaim tidak sesuai data saat ini")
		}
		if apiErr := evaluateTenantStatus(record.tenantStatus, method); apiErr != nil {
			return apiErr
		}
	} else if claims.TenantID != "" {
		return httpx.NewErr(http.StatusForbidden, "TENANT_MISMATCH", "Superadmin platform tidak boleh mengklaim tenant")
	}

	if !record.hasActiveSession || record.latestSessionID == "" {
		return httpx.NewErr(http.StatusUnauthorized, "SESSION_REVOKED", "Sesi telah dicabut; silakan login kembali")
	}
	if claims.ID == "" {
		// Token sebelum session generation tidak dapat dibuktikan milik row
		// aktif mana. Jangan menebak dari timestamp: minta refresh agar issuer
		// menerbitkan jti baru. Endpoint refresh tetap publik dan menerima
		// refresh token legacy, sehingga akun sah tidak perlu password ulang.
		return httpx.NewErr(http.StatusUnauthorized, "SESSION_LEGACY_REAUTH", "Sesi lama harus di-refresh untuk mendapatkan session generation baru")
	}
	// jti adalah refresh_tokens.id. Perbandingan eksak mengikat access token
	// ke generasi aktif tanpa bergantung pada presisi/skew IssuedAt dan created_at.
	if subtle.ConstantTimeCompare([]byte(claims.ID), []byte(record.latestSessionID)) != 1 {
		return httpx.NewErr(http.StatusUnauthorized, "SESSION_REVOKED", "Sesi telah diganti atau dicabut; silakan login kembali")
	}
	return nil
}

func evaluateTenantStatus(status, method string) *httpx.APIError {
	switch status {
	case "active":
		return nil
	case "read_only":
		switch method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return nil
		default:
			return httpx.NewErr(http.StatusForbidden, "TENANT_READ_ONLY", "Tenant dalam mode baca-saja")
		}
	case "suspended":
		return httpx.NewErr(http.StatusForbidden, "TENANT_SUSPENDED", "Tenant ditangguhkan")
	default:
		return httpx.NewErr(http.StatusForbidden, "TENANT_STATUS_INVALID", "Status tenant tidak valid")
	}
}
