package httpx

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIPIgnoresForwardedHeaderFromUntrustedPeer(t *testing.T) {
	if err := ConfigureTrustedProxies(nil); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.10:4321"
	r.Header.Set("X-Forwarded-For", "198.51.100.99")
	if got := ClientIP(r); got != "203.0.113.10" {
		t.Fatalf("ClientIP = %q, header spoof tidak boleh dipercaya", got)
	}
}

func TestClientIPWalksTrustedProxyChainFromRight(t *testing.T) {
	if err := ConfigureTrustedProxies([]string{"10.0.0.0/8", "192.168.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ConfigureTrustedProxies(nil) })
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.8:1234"
	// Nilai kiri sengaja palsu; proxy terdekat menambahkan client sebenarnya
	// di kanan. Algoritma harus berhenti pada IP untrusted paling kanan.
	r.Header.Set("X-Forwarded-For", "198.51.100.200, 203.0.113.45, 192.168.0.1")
	if got := ClientIP(r); got != "203.0.113.45" {
		t.Fatalf("ClientIP = %q, want 203.0.113.45", got)
	}
}

func TestDecodeRejectsTrailingJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"ok":true} {"extra":true}`))
	var dst map[string]any
	if err := Decode(r, &dst); err == nil {
		t.Fatal("trailing JSON harus ditolak")
	}
}
