package api

import (
	"crypto/subtle"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/reports"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// httpMetrics mengumpulkan metrik HTTP inti dalam format Prometheus tanpa
// dependensi tambahan. Label route memakai pola router (bukan path mentah)
// agar jumlah deret waktu tetap terbatas dan tidak membocorkan ID pengguna.
type httpMetrics struct {
	mu        sync.Mutex
	requests  map[requestKey]uint64
	durations map[requestKey]*durationHistogram
	inFlight  int64
}

type requestKey struct {
	method string
	route  string
	status string
}

type durationHistogram struct {
	buckets []uint64
	count   uint64
	sum     float64
}

var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

func newHTTPMetrics() *httpMetrics {
	return &httpMetrics{
		requests:  map[requestKey]uint64{},
		durations: map[requestKey]*durationHistogram{},
	}
}

func (m *httpMetrics) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		m.mu.Lock()
		m.inFlight++
		m.mu.Unlock()

		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		defer func() {
			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			m.observe(r, status, time.Since(start))
		}()
		next.ServeHTTP(ww, r)
	})
}

func (m *httpMetrics) observe(r *http.Request, status int, elapsed time.Duration) {
	key := requestKey{method: r.Method, route: metricRoute(r), status: strconv.Itoa(status)}
	seconds := elapsed.Seconds()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inFlight > 0 {
		m.inFlight--
	}
	m.requests[key]++
	h := m.durations[key]
	if h == nil {
		h = &durationHistogram{buckets: make([]uint64, len(durationBuckets))}
		m.durations[key] = h
	}
	h.count++
	h.sum += seconds
	for i, upper := range durationBuckets {
		if seconds <= upper {
			h.buckets[i]++
		}
	}
}

// metricRoute memakai pola route Chi bila tersedia. Path tak dikenal tidak
// dijadikan label agar pemindaian URL acak tidak meledakkan memori metrik.
func metricRoute(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil {
		if pattern := strings.TrimSpace(rc.RoutePattern()); pattern != "" {
			return pattern
		}
	}
	for _, fixed := range []string{"/healthz", "/livez", "/readyz", "/metrics"} {
		if r.URL.Path == fixed {
			return fixed
		}
	}
	return "unmatched"
}

func (m *httpMetrics) render() string {
	m.mu.Lock()
	requests := make(map[requestKey]uint64, len(m.requests))
	for k, v := range m.requests {
		requests[k] = v
	}
	durations := make(map[requestKey]durationHistogram, len(m.durations))
	for k, v := range m.durations {
		cp := durationHistogram{buckets: append([]uint64(nil), v.buckets...), count: v.count, sum: v.sum}
		durations[k] = cp
	}
	inFlight := m.inFlight
	m.mu.Unlock()

	keys := make([]requestKey, 0, len(requests))
	for k := range requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.route != b.route {
			return a.route < b.route
		}
		if a.method != b.method {
			return a.method < b.method
		}
		return a.status < b.status
	})

	var b strings.Builder
	b.WriteString("# HELP flowcbt_http_requests_total Total permintaan HTTP berdasarkan route dan status.\n")
	b.WriteString("# TYPE flowcbt_http_requests_total counter\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "flowcbt_http_requests_total{method=%q,route=%q,status=%q} %d\n",
			escapeLabel(k.method), escapeLabel(k.route), escapeLabel(k.status), requests[k])
	}

	b.WriteString("# HELP flowcbt_http_request_duration_seconds Durasi permintaan HTTP.\n")
	b.WriteString("# TYPE flowcbt_http_request_duration_seconds histogram\n")
	for _, k := range keys {
		h, ok := durations[k]
		if !ok {
			continue
		}
		prefix := fmt.Sprintf("method=%q,route=%q,status=%q", escapeLabel(k.method), escapeLabel(k.route), escapeLabel(k.status))
		for i, upper := range durationBuckets {
			fmt.Fprintf(&b, "flowcbt_http_request_duration_seconds_bucket{%s,le=%q} %d\n",
				prefix, strconv.FormatFloat(upper, 'g', -1, 64), h.buckets[i])
		}
		fmt.Fprintf(&b, "flowcbt_http_request_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", prefix, h.count)
		fmt.Fprintf(&b, "flowcbt_http_request_duration_seconds_sum{%s} %s\n",
			prefix, strconv.FormatFloat(math.Round(h.sum*1e9)/1e9, 'g', -1, 64))
		fmt.Fprintf(&b, "flowcbt_http_request_duration_seconds_count{%s} %d\n", prefix, h.count)
	}

	b.WriteString("# HELP flowcbt_http_requests_in_flight Permintaan HTTP yang sedang diproses.\n")
	b.WriteString("# TYPE flowcbt_http_requests_in_flight gauge\n")
	fmt.Fprintf(&b, "flowcbt_http_requests_in_flight %d\n", inFlight)
	return b.String()
}

func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return value
}

// metricsHandler hanya dipasang bila METRICS_TOKEN dikonfigurasi. Tanpa token,
// endpoint tidak ada (404) sehingga metrik operasional tidak pernah terbuka
// otomatis di deployment yang belum menyiapkan scrape token.
func metricsHandler(metrics *httpMetrics, token string, a *app.App) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		presented := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if presented == "" {
			presented = strings.TrimSpace(r.Header.Get("X-Metrics-Token"))
		}
		if len(token) == 0 || subtle.ConstantTimeCompare([]byte(presented), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			http.Error(w, "metrik memerlukan token", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(metrics.render()))
		_, _ = w.Write([]byte(reports.RenderMetrics()))
		if a != nil && a.DB != nil {
			_, _ = w.Write([]byte(renderPoolMetrics(a)))
		}
	}
}

// renderPoolMetrics mengekspos kondisi pool PostgreSQL (koneksi terpakai,
// antrean acquire, dan waktu tunggu) agar alert kapasitas bisa dibuat tanpa
// membuka endpoint admin bisnis.
func renderPoolMetrics(a *app.App) string {
	var b strings.Builder
	b.WriteString("# HELP flowcbt_db_pool_max_conns Kapasitas maksimum koneksi pool database.\n")
	b.WriteString("# TYPE flowcbt_db_pool_max_conns gauge\n")
	first := true
	for _, item := range []struct {
		name string
		pool *db.PoolMetrics
	}{
		{name: "admin", pool: db.SnapshotPoolMetrics(a.DB.Admin)},
		{name: "app", pool: db.SnapshotPoolMetrics(a.DB.App)},
	} {
		if item.pool != nil {
			fmt.Fprintf(&b, "flowcbt_db_pool_max_conns{pool=%q} %d\n", item.name, item.pool.MaxConns)
			first = false
		}
	}
	if first {
		return b.String()
	}
	b.WriteString("# HELP flowcbt_db_pool_acquired_conns Koneksi pool database yang sedang dipakai.\n")
	b.WriteString("# TYPE flowcbt_db_pool_acquired_conns gauge\n")
	for _, item := range []struct {
		name string
		pool *db.PoolMetrics
	}{
		{name: "admin", pool: db.SnapshotPoolMetrics(a.DB.Admin)},
		{name: "app", pool: db.SnapshotPoolMetrics(a.DB.App)},
	} {
		if item.pool != nil {
			fmt.Fprintf(&b, "flowcbt_db_pool_acquired_conns{pool=%q} %d\n", item.name, item.pool.AcquiredConns)
		}
	}
	b.WriteString("# HELP flowcbt_db_pool_empty_acquire_total Jumlah acquire yang harus menunggu koneksi kosong.\n")
	b.WriteString("# TYPE flowcbt_db_pool_empty_acquire_total counter\n")
	for _, item := range []struct {
		name string
		pool *db.PoolMetrics
	}{
		{name: "admin", pool: db.SnapshotPoolMetrics(a.DB.Admin)},
		{name: "app", pool: db.SnapshotPoolMetrics(a.DB.App)},
	} {
		if item.pool != nil {
			fmt.Fprintf(&b, "flowcbt_db_pool_empty_acquire_total{pool=%q} %d\n", item.name, item.pool.EmptyAcquireCountTotal)
		}
	}
	return b.String()
}
