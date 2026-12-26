package reports

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// Metrik proses untuk laporan live (EF-05): ukuran cache, hit/miss,
// koneksi SSE aktif, dan stream yang ditolak karena batas koneksi.
var (
	liveCacheHits    atomic.Uint64
	liveCacheMisses  atomic.Uint64
	liveCacheEntries atomic.Int64
	liveCacheBytes   atomic.Int64
	liveSSEActive    atomic.Int64
	liveSSERejected  atomic.Uint64
)

// RenderMetrics mengembalikan metrik Prometheus tambahan untuk laporan live.
func RenderMetrics() string {
	var b strings.Builder
	b.WriteString("# HELP flowcbt_live_cache_hits_total Cache live yang terpakai.\n")
	b.WriteString("# TYPE flowcbt_live_cache_hits_total counter\n")
	fmt.Fprintf(&b, "flowcbt_live_cache_hits_total %d\n", liveCacheHits.Load())
	b.WriteString("# HELP flowcbt_live_cache_misses_total Cache live yang harus dimuat ulang.\n")
	b.WriteString("# TYPE flowcbt_live_cache_misses_total counter\n")
	fmt.Fprintf(&b, "flowcbt_live_cache_misses_total %d\n", liveCacheMisses.Load())
	b.WriteString("# HELP flowcbt_live_cache_entries Entri snapshot live yang tersimpan.\n")
	b.WriteString("# TYPE flowcbt_live_cache_entries gauge\n")
	fmt.Fprintf(&b, "flowcbt_live_cache_entries %d\n", liveCacheEntries.Load())
	b.WriteString("# HELP flowcbt_live_cache_bytes Ukuran byte snapshot live yang tersimpan.\n")
	b.WriteString("# TYPE flowcbt_live_cache_bytes gauge\n")
	fmt.Fprintf(&b, "flowcbt_live_cache_bytes %d\n", liveCacheBytes.Load())
	b.WriteString("# HELP flowcbt_sse_clients Koneksi SSE laporan live yang sedang aktif.\n")
	b.WriteString("# TYPE flowcbt_sse_clients gauge\n")
	fmt.Fprintf(&b, "flowcbt_sse_clients %d\n", liveSSEActive.Load())
	b.WriteString("# HELP flowcbt_sse_rejected_total Stream SSE yang ditolak karena batas koneksi.\n")
	b.WriteString("# TYPE flowcbt_sse_rejected_total counter\n")
	fmt.Fprintf(&b, "flowcbt_sse_rejected_total %d\n", liveSSERejected.Load())
	return b.String()
}
