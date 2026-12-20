package httpx

import (
	"net"
	"net/http"
	"strings"
)

// ClientIP mengembalikan IP klien yang aman untuk dijadikan kunci rate-limit.
//
// Aturan: bila RemoteAddr adalah alamat privat (proxy tepercaya: loopback,
// RFC1918, ULA, link-local — mencakup jaringan Docker/Coolify tempat nginx
// melempar proxy), ambil hop TERAKHIR X-Forwarded-For (hop yang ditambahkan
// proxy kita via $proxy_add_x_forwarded_for, bukan yang dikirim klien).
// Bila koneksi datang langsung dari IP publik, X-Forwarded-For diabaikan
// sama sekali (rawan spoof) dan RemoteAddr dipakai apa adanya.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.TrimSpace(host)
	if ip := net.ParseIP(host); ip != nil && isTrustedProxyIP(ip) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			last := strings.TrimSpace(parts[len(parts)-1])
			if last != "" {
				return last
			}
		}
	}
	return host
}

// isTrustedProxyIP: loopback, privat (RFC1918+ULA), atau link-local.
func isTrustedProxyIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}
