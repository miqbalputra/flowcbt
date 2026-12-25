// webserve — server statis untuk build frontend (Vite dist) + proxy /api ke backend.
//
// Dipakai untuk akses publik tanpa mengekspos Vite dev server (dev server punya
// endpoint transform/HMR yang bisa dieksploitasi bila terbuka ke internet, dan
// overlay error-nya ikut tampil ke semua pengguna saat ada permintaan aneh).
//
// Contoh:
//
//	go run ./cmd/webserve -addr 127.0.0.1:5173 -dist ../frontend/dist -api http://127.0.0.1:8080
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"flowcbt/backend/cmd/internal/httpruntime"
	"flowcbt/backend/cmd/internal/runtimeconfig"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpx"
)

const (
	defaultWebShutdownTimeout              = 45 * time.Second
	defaultWebUploadDrainTimeout           = 30 * time.Second
	defaultWebRequestTimeout               = 30 * time.Second
	defaultWebBodyTimeout                  = 15 * time.Second
	defaultWebUploadRequestTimeout         = 5 * time.Minute
	defaultWebUploadBodyTimeout            = 5 * time.Minute
	defaultWebExtendedRequestTimeout       = 5 * time.Minute
	defaultWebExtendedBodyTimeout          = 30 * time.Second
	defaultWebBodyLimit              int64 = 5 << 20
	maxWebUploadBodyLimit            int64 = 65 << 20
)

func main() {
	if err := run(); err != nil {
		log.Printf("webserve berhenti: %v", err)
		os.Exit(1)
	}
}

func run() error {
	addr := flag.String("addr", ":5173", "alamat listen (mis. 127.0.0.1:5173; systemd memakai loopback)")
	dist := flag.String("dist", "../frontend/dist", "folder hasil build frontend")
	api := flag.String("api", "http://127.0.0.1:8080", "base URL API backend")
	flag.Parse()

	cfg := config.Load()
	if err := runtimeconfig.FailFast(cfg); err != nil {
		return fmt.Errorf("tolak start: %w", err)
	}

	root, err := filepath.Abs(*dist)
	if err != nil {
		return fmt.Errorf("dist tidak valid: %w", err)
	}
	if evaluated, evalErr := filepath.EvalSymlinks(root); evalErr == nil {
		root = evaluated
	}
	if st, err := os.Stat(filepath.Join(root, "index.html")); err != nil || st.IsDir() {
		return fmt.Errorf("index.html tidak ditemukan di %s — jalankan `npm run build` dulu", root)
	}
	target, err := url.Parse(*api)
	if err != nil || target.Scheme == "" || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return fmt.Errorf("api tidak valid: %q (harus URL http/https absolut)", *api)
	}

	proxy := newAPIProxy(target)
	mux := http.NewServeMux()
	mux.Handle("/api/", proxy)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("/", spaHandler(root))

	handler, requestTracker := httpruntime.New(securityHeaders(mux), webHTTPOptions(cfg))
	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: durationEnv("HTTP_READ_HEADER_TIMEOUT", 10*time.Second),
		// Jangan memakai ReadTimeout global: upload proxy dan SSE memiliki
		// budget berbeda dan ditangani per request oleh httpruntime.
		ReadTimeout:    0,
		WriteTimeout:   0,
		IdleTimeout:    durationEnv("HTTP_IDLE_TIMEOUT", 120*time.Second),
		MaxHeaderBytes: 1 << 20,
	}

	serverErr := make(chan error, 1)
	go func() {
		log.Printf("webserve jalan di %s — dist=%s api=%s", srv.Addr, root, target)
		serverErr <- srv.ListenAndServe()
	}()
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-signalCtx.Done():
		log.Printf("sinyal berhenti diterima; graceful shutdown")
	}

	if err := httpruntime.Shutdown(srv, requestTracker,
		durationEnv("SHUTDOWN_TIMEOUT", defaultWebShutdownTimeout),
		shutdownUploadDrainTimeout()); err != nil {
		_ = srv.Close()
		return err
	}
	if err := <-serverErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func webHTTPOptions(cfg *config.Config) httpruntime.Options {
	uploadLimit := maxWebUploadBodyLimit
	if cfg != nil && cfg.UploadMaxBytes > 0 {
		if cfg.UploadMaxBytes >= maxWebUploadBodyLimit-httpx.MultipartOverheadBytes {
			uploadLimit = maxWebUploadBodyLimit
		} else {
			uploadLimit = cfg.UploadMaxBytes + httpx.MultipartOverheadBytes
		}
	}
	return httpruntime.Options{
		RequestTimeout:         durationEnv("HTTP_REQUEST_TIMEOUT", defaultWebRequestTimeout),
		BodyTimeout:            durationEnv("HTTP_BODY_TIMEOUT", defaultWebBodyTimeout),
		UploadRequestTimeout:   durationEnv("HTTP_UPLOAD_TIMEOUT", defaultWebUploadRequestTimeout),
		UploadBodyTimeout:      durationEnv("HTTP_UPLOAD_BODY_TIMEOUT", defaultWebUploadBodyTimeout),
		ExtendedRequestTimeout: durationEnv("HTTP_EXTENDED_TIMEOUT", defaultWebExtendedRequestTimeout),
		ExtendedBodyTimeout:    durationEnv("HTTP_EXTENDED_BODY_TIMEOUT", defaultWebExtendedBodyTimeout),
		BodyLimit:              positiveInt64Env("HTTP_MAX_BODY_BYTES", defaultWebBodyLimit),
		UploadBodyLimit:        positiveInt64Env("HTTP_MAX_UPLOAD_BYTES", uploadLimit),
	}
}

func positiveInt64Env(key string, fallback int64) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err == nil && value > 0 {
		return value
	}
	log.Printf("batas body tidak valid untuk %s=%q; memakai %d", key, raw, fallback)
	return fallback
}

func shutdownUploadDrainTimeout() time.Duration {
	if strings.TrimSpace(os.Getenv("UPLOAD_DRAIN_TIMEOUT")) != "" {
		return durationEnv("UPLOAD_DRAIN_TIMEOUT", defaultWebUploadDrainTimeout)
	}
	return durationEnv("SHUTDOWN_UPLOAD_DRAIN_TIMEOUT", defaultWebUploadDrainTimeout)
}

// newAPIProxy membuat reverse proxy dengan trust boundary eksplisit. Peer
// biasa selalu ditimpa dari RemoteAddr. Chain lama hanya diteruskan bila peer
// tercantum di TRUSTED_PROXIES; API tetap memvalidasi chain dari kanan.
func newAPIProxy(target *url.URL) *httputil.ReverseProxy {
	trusted := trustedProxyPrefixes()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			peer := remoteIP(pr.In.RemoteAddr)
			chain, client := forwardingAddresses(peer, pr.In.Header.Get("X-Forwarded-For"), trusted)
			pr.Out.Header.Set("X-Forwarded-For", chain)
			pr.Out.Header.Set("X-Real-IP", client)
			directScheme := "http"
			if pr.In.TLS != nil {
				directScheme = "https"
			}
			pr.Out.Header.Set("X-Forwarded-Proto", forwardedProto(peer, pr.In.Header.Values("X-Forwarded-Proto"), directScheme, trusted))
			pr.Out.Header.Del("Forwarded")
		},
		FlushInterval: -1, // SSE (/reports/live/stream) langsung diteruskan
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("proxy %s %s: %v", r.Method, r.URL.Path, err)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("{\"code\":\"BAD_GATEWAY\",\"message\":\"Backend tidak merespons\"}\n"))
	}
	return proxy
}

// forwardedProto hanya menerima scheme dari trusted direct peer. Bila ada
// beberapa elemen, elemen paling kanan adalah yang ditambahkan proxy terdekat;
// nilai invalid/kosong fallback ke scheme koneksi langsung, bukan menebak dari
// elemen kiri yang dapat dikontrol client.
func forwardedProto(peer string, values []string, directScheme string, prefixes []netip.Prefix) string {
	if directScheme != "https" {
		directScheme = "http"
	}
	if !isTrustedProxy(peer, prefixes) || len(values) == 0 {
		return directScheme
	}
	parts := strings.Split(strings.Join(values, ","), ",")
	candidate := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	if candidate == "http" || candidate == "https" {
		return candidate
	}
	return directScheme
}

// trustedProxyPrefixes gagal tertutup bila satu entri allowlist tidak valid.
// Daftar kosong berarti tidak ada chain XFF dari peer yang dipercaya.
func trustedProxyPrefixes() []netip.Prefix {
	raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))
	if raw == "" {
		return nil
	}
	entries := strings.Split(raw, ",")
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				log.Printf("TRUSTED_PROXIES tidak valid (%q); semua forwarded header diabaikan", entry)
				return nil
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, ok := parseProxyAddress(entry)
		if !ok {
			log.Printf("TRUSTED_PROXIES tidak valid (%q); semua forwarded header diabaikan", entry)
			return nil
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes
}

func parseProxyAddress(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isTrustedProxy(raw string, prefixes []netip.Prefix) bool {
	addr, ok := parseProxyAddress(raw)
	if !ok {
		return false
	}
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// forwardingAddresses mengembalikan chain untuk API dan IP klien untuk
// X-Real-IP. Penelusuran dari kanan mencegah elemen paling kiri yang dapat
// dipalsukan otomatis dipercaya. Chain malformasi fallback ke peer langsung.
func forwardingAddresses(peer, prior string, prefixes []netip.Prefix) (string, string) {
	peer = strings.TrimSpace(peer)
	prior = strings.TrimSpace(prior)
	if prior == "" || !isTrustedProxy(peer, prefixes) {
		return peer, peer
	}
	chain := prior + ", " + peer
	parts := strings.Split(chain, ",")
	for index := len(parts) - 1; index >= 0; index-- {
		addr, ok := parseProxyAddress(parts[index])
		if !ok {
			return peer, peer
		}
		if !isTrustedProxy(addr.String(), prefixes) {
			return chain, addr.String()
		}
	}
	// Seluruh elemen adalah proxy tepercaya; jangan pilih elemen kiri yang
	// dapat dikontrol klien sebagai identitas klien.
	return peer, peer
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		return host
	}
	return strings.TrimSpace(remoteAddr)
}

// spaHandler menyajikan berkas statis; path tanpa ekstensi → index.html (SPA).
func spaHandler(root string) http.Handler {
	if absolute, err := filepath.Abs(root); err == nil {
		root = absolute
	}
	if evaluated, err := filepath.EvalSymlinks(root); err == nil {
		root = evaluated
	}
	files := http.FileServer(http.Dir(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
		if clean == "/" {
			serveIndex(w, r, root)
			return
		}
		full, ok := containedPath(root, clean)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if st, err := os.Stat(full); err == nil && !st.IsDir() {
			if strings.HasPrefix(clean, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}
		// Jangan fallback untuk berkas ber-ekstensi (404 apa adanya).
		if path.Ext(clean) != "" {
			http.NotFound(w, r)
			return
		}
		serveIndex(w, r, root)
	})
}

// containedPath mencegah traversal dan symlink di dalam dist yang menunjuk ke
// luar root. Path yang belum ada tetap diperiksa secara leksikal sebelum SPA
// fallback dipilih.
func containedPath(root, clean string) (string, bool) {
	full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	if !pathWithinRoot(root, full) {
		return "", false
	}
	if evaluated, err := filepath.EvalSymlinks(full); err == nil {
		if !pathWithinRoot(root, evaluated) {
			return "", false
		}
		full = evaluated
	}
	return full, true
}

func pathWithinRoot(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func serveIndex(w http.ResponseWriter, r *http.Request, root string) {
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(root, "index.html"))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
		// Semua skrip berasal dari bundel sendiri. 'unsafe-inline' hanya untuk
		// atribut style React (lebar progress, warna dinamis), bukan skrip.
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data: blob: https:; media-src 'self' blob: https:; font-src 'self'; "+
				"connect-src 'self' https:; worker-src 'self' blob:; frame-ancestors 'none'; "+
				"base-uri 'self'; form-action 'self'")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if value, err := time.ParseDuration(raw); err == nil && value > 0 {
		return value
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	log.Printf("durasi tidak valid untuk %s=%q; memakai %s", key, raw, fallback)
	return fallback
}
