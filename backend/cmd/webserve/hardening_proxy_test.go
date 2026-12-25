package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
)

func TestAPIProxyOverwritesClientForwardingHeaders(t *testing.T) {
	t.Setenv("TRUSTED_PROXIES", "")
	type capturedHeaders struct {
		forwardedFor string
		realIP       string
		forwarded    string
		proto        string
	}
	received := make(chan capturedHeaders, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- capturedHeaders{
			forwardedFor: r.Header.Get("X-Forwarded-For"),
			realIP:       r.Header.Get("X-Real-IP"),
			forwarded:    r.Header.Get("Forwarded"),
			proto:        r.Header.Get("X-Forwarded-Proto"),
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewServer(newAPIProxy(target))
	defer frontend.Close()

	req, err := http.NewRequest(http.MethodGet, frontend.URL+"/api/v1/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.200")
	req.Header.Set("X-Real-IP", "203.0.113.200")
	req.Header.Set("Forwarded", "for=203.0.113.200")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status proxy = %d", resp.StatusCode)
	}

	select {
	case got := <-received:
		if got.forwardedFor == "203.0.113.200" || strings.Contains(got.forwardedFor, "203.0.113.200") {
			t.Fatalf("XFF klien diteruskan: %q", got.forwardedFor)
		}
		if got.forwardedFor == "" || got.realIP == "" {
			t.Fatalf("header peer tidak diisi: %+v", got)
		}
		if got.forwardedFor != got.realIP {
			t.Fatalf("XFF dan X-Real-IP tidak konsisten: %+v", got)
		}
		if got.forwarded != "" {
			t.Fatalf("header Forwarded klien tidak dihapus: %q", got.forwarded)
		}
		if got.proto != "http" {
			t.Fatalf("X-Forwarded-Proto = %q", got.proto)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("backend tidak menerima request proxy")
	}
}

func TestForwardedProtoTrustsOnlyTrustedDirectPeer(t *testing.T) {
	t.Setenv("TRUSTED_PROXIES", "127.0.0.0/8")
	prefixes := trustedProxyPrefixes()
	for _, tc := range []struct {
		name, peer, direct string
		values             []string
		want               string
	}{
		{name: "trusted https", peer: "127.0.0.1", direct: "http", values: []string{"https"}, want: "https"},
		{name: "untrusted spoof", peer: "192.0.2.10", direct: "http", values: []string{"https"}, want: "http"},
		{name: "untrusted direct tls", peer: "192.0.2.10", direct: "https", values: []string{"http"}, want: "https"},
		{name: "rightmost proxy wins", peer: "127.0.0.1", direct: "http", values: []string{"https, http"}, want: "http"},
		{name: "invalid fallback", peer: "127.0.0.1", direct: "http", values: []string{"javascript"}, want: "http"},
		{name: "missing fallback", peer: "127.0.0.1", direct: "https", want: "https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := forwardedProto(tc.peer, tc.values, tc.direct, prefixes); got != tc.want {
				t.Fatalf("forwardedProto() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHTTPSClientTrustedProxyHTTPWebservePreservesScheme(t *testing.T) {
	t.Setenv("TRUSTED_PROXIES", "127.0.0.0/8")
	received := make(chan string, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("X-Forwarded-Proto")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	backendURL, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	webserve := httptest.NewServer(newAPIProxy(backendURL))
	defer webserve.Close()
	webserveURL, err := url.Parse(webserve.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Proxy terdepan menerima HTTPS dari client, tetapi meneruskan HTTP ke
	// webserve. SetXForwarded di proxy ini menulis X-Forwarded-Proto=https.
	outerProxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(webserveURL)
		pr.SetXForwarded()
	}}
	frontend := httptest.NewTLSServer(outerProxy)
	defer frontend.Close()
	resp, err := frontend.Client().Get(frontend.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status chain = %d", resp.StatusCode)
	}
	select {
	case got := <-received:
		if got != "https" {
			t.Fatalf("scheme di API = %q, want https pada chain HTTPS->proxy->HTTP", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("API tidak menerima request chain proxy")
	}
}

func TestForwardingAddressesHonorsTrustedProxyBoundary(t *testing.T) {
	t.Setenv("TRUSTED_PROXIES", "127.0.0.0/8")
	prefixes := trustedProxyPrefixes()
	chain, client := forwardingAddresses("127.0.0.1", "203.0.113.10", prefixes)
	if chain != "203.0.113.10, 127.0.0.1" || client != "203.0.113.10" {
		t.Fatalf("trusted chain = %q, client = %q", chain, client)
	}
	chain, client = forwardingAddresses("192.0.2.20", "203.0.113.10", prefixes)
	if chain != "192.0.2.20" || client != "192.0.2.20" {
		t.Fatalf("untrusted peer meneruskan chain: %q, %q", chain, client)
	}
	chain, client = forwardingAddresses("127.0.0.1", "bukan-ip", prefixes)
	if chain != "127.0.0.1" || client != "127.0.0.1" {
		t.Fatalf("chain malformasi harus fallback: %q, %q", chain, client)
	}
}

func TestWebHTTPOptionsUploadDefaultsAndLegacyOverride(t *testing.T) {
	t.Setenv("HTTP_MAX_UPLOAD_BYTES", "")
	opts := webHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.UploadBodyLimit != 22020096 {
		t.Fatalf("default transport Go = %d, want 22020096 (21MiB)", opts.UploadBodyLimit)
	}
	t.Setenv("HTTP_MAX_UPLOAD_BYTES", "23068672")
	opts = webHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.UploadBodyLimit != 23068672 {
		t.Fatalf("legacy override = %d, want 23068672", opts.UploadBodyLimit)
	}
	t.Setenv("HTTP_MAX_UPLOAD_BYTES", " ")
	opts = webHTTPOptions(&config.Config{UploadMaxBytes: 20 << 20})
	if opts.UploadBodyLimit != 22020096 {
		t.Fatalf("override kosong harus kembali ke default Go, got %d", opts.UploadBodyLimit)
	}
}
