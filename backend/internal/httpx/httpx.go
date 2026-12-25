package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"

	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5/pgconn"
)

// Error API standar sesuai PRD §9: {code, message, details}
type APIError struct {
	Status  int         `json:"-"`
	Code    string      `json:"code"`
	Message string      `json:"message"`
	Details interface{} `json:"details,omitempty"`
}

func (e *APIError) Error() string { return e.Message }

func NewErr(status int, code, msg string) *APIError {
	return &APIError{Status: status, Code: code, Message: msg}
}

var (
	ErrUnauthorized   = NewErr(http.StatusUnauthorized, "UNAUTHORIZED", "Tidak terautentikasi")
	ErrForbidden      = NewErr(http.StatusForbidden, "FORBIDDEN", "Akses ditolak")
	ErrNotFound       = NewErr(http.StatusNotFound, "NOT_FOUND", "Data tidak ditemukan")
	ErrBadRequest     = NewErr(http.StatusBadRequest, "BAD_REQUEST", "Permintaan tidak valid")
	ErrConflict       = NewErr(http.StatusConflict, "CONFLICT", "Konflik data")
	ErrQuotaExceeded  = NewErr(http.StatusPaymentRequired, "QUOTA_EXCEEDED", "Kuota habis, silakan upgrade paket")
	ErrRateLimited    = NewErr(http.StatusTooManyRequests, "RATE_LIMITED", "Terlalu banyak permintaan, coba lagi nanti")
	ErrTokenInvalid   = NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Token tidak valid")
	ErrAttemptExpired = NewErr(http.StatusGone, "ATTEMPT_EXPIRED", "Waktu pengerjaan sudah habis")
)

func JSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if data != nil {
		_ = json.NewEncoder(w).Encode(data)
	}
}

func OK(w http.ResponseWriter, data any)      { JSON(w, http.StatusOK, data) }
func Created(w http.ResponseWriter, data any) { JSON(w, http.StatusCreated, data) }

func Error(w http.ResponseWriter, err error) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		JSON(w, apiErr.Status, apiErr)
		return
	}
	if mapped := mapDatabaseError(err); mapped != nil {
		// Detail constraint tetap di log internal; klien hanya menerima kode
		// dan pesan yang dapat ditampilkan. Jangan bocorkan nama kolom/nilai.
		slog.Warn("permintaan ditolak aturan database", "code", mapped.Code, "err", err)
		JSON(w, mapped.Status, mapped)
		return
	}
	slog.Error("request gagal", "err", err)
	JSON(w, http.StatusInternalServerError, &APIError{Status: 500, Code: "INTERNAL", Message: "Terjadi kesalahan internal"})
}

// mapDatabaseError menerjemahkan pelanggaran constraint PostgreSQL yang umum
// menjadi respons 4xx. Sebelumnya error ini jatuh ke 500 INTERNAL sehingga
// pengguna mengira server rusak padahal isian/perintahnya yang tidak valid.
func mapDatabaseError(err error) *APIError {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return nil
	}
	switch pgErr.Code {
	case "23505": // unique_violation
		return NewErr(http.StatusConflict, "CONFLICT", "Data dengan nilai yang sama sudah ada")
	case "23514", "22P02", "23502": // check / invalid text representation / not null
		return NewErr(http.StatusBadRequest, "VALIDATION", "Nilai yang dikirim tidak valid")
	case "23503": // foreign_key_violation
		return NewErr(http.StatusBadRequest, "VALIDATION", "Data terkait tidak ditemukan atau masih dipakai")
	default:
		return nil
	}
}

// maxJSONBody batas ukuran body JSON per-request (sync batch kelas besar
// tetap aman; upload media pakai jalur multipart tersendiri).
const maxJSONBody = 5 << 20 // 5 MB

func Decode(r *http.Request, dst any) error {
	defer r.Body.Close()
	// Terapkan batas sebelum decoder membaca/parse body.
	r.Body = http.MaxBytesReader(nil, r.Body, maxJSONBody)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Data terlalu besar (maks 5 MB)")
		}
		return NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON tidak valid")
	}
	// Satu request hanya boleh memuat satu nilai JSON; data tambahan tidak
	// boleh diabaikan secara diam-diam.
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Data terlalu besar (maks 5 MB)")
	}
	if err == nil {
		return NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON harus satu objek")
	}
	return NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON tidak valid")
}

// trustedProxyConfig fail-closed: daftar kosong atau konfigurasi invalid berarti
// tidak ada header forwarding yang dipercaya.
var trustedProxyConfig = struct {
	sync.RWMutex
	prefixes []netip.Prefix
}{}

func init() {
	// Entrypoint lama otomatis membaca TRUSTED_PROXIES. ConfigureTrustedProxies
	// juga tersedia untuk entrypoint yang ingin mengisinya dari Config eksplisit.
	_ = ConfigureTrustedProxies(config.TrustedProxiesFromEnv())
}

// ConfigureTrustedProxies menerima daftar IP atau CIDR. Seluruh daftar divalidasi
// sebelum diganti; konfigurasi invalid tidak melemahkan daftar yang sedang aktif.
func ConfigureTrustedProxies(entries []string) error {
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return err
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, ok := parseIP(entry)
		if !ok {
			return &net.ParseError{Type: "IP address", Text: entry}
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	trustedProxyConfig.Lock()
	trustedProxyConfig.prefixes = prefixes
	trustedProxyConfig.Unlock()
	return nil
}

func parseIP(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

func isTrustedProxy(addr netip.Addr) bool {
	trustedProxyConfig.RLock()
	defer trustedProxyConfig.RUnlock()
	for _, prefix := range trustedProxyConfig.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientIP mengembalikan IP peer langsung kecuali peer tersebut proxy tepercaya.
// Pada chain X-Forwarded-For, penelusuran dilakukan dari kanan (yang ditambahkan
// proxy terdekat) ke kiri sehingga nilai paling kiri yang mudah dipalsukan tidak
// otomatis dipercaya.
func ClientIP(r *http.Request) string {
	peer, ok := parseIP(r.RemoteAddr)
	if !ok {
		return ""
	}
	peer = peer.Unmap()
	if !isTrustedProxy(peer) {
		return peer.String()
	}

	forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if strings.TrimSpace(forwarded) != "" {
		parts := strings.Split(forwarded, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			addr, valid := parseIP(parts[i])
			if !valid {
				// Chain dari proxy tepercaya tetapi rusak: fallback ke peer,
				// jangan menebak IP dari bagian header yang tersisa.
				return peer.String()
			}
			if !isTrustedProxy(addr) {
				return addr.String()
			}
		}
		// Seluruh elemen adalah proxy tepercaya; jangan menganggap elemen
		// terkiri sebagai client karena dapat diisi oleh client.
		return peer.String()
	}
	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		if addr, valid := parseIP(realIP); valid {
			return addr.String()
		}
	}
	return peer.String()
}
