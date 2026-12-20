package cards

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWANormalizePhone(t *testing.T) {
	cases := map[string]string{
		"0812-3456-789":    "628123456789",
		"0812 3456 789":    "628123456789",
		"+62 812 3456 789": "628123456789",
		"628123456789":     "628123456789",
		"812345678":        "62812345678",
		"021-555":          "6221555",
	}
	for in, want := range cases {
		if got := waNormalizePhone(in); got != want {
			t.Errorf("waNormalizePhone(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWASendText(t *testing.T) {
	var gotAuth, gotTo, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/PHONEID/messages") {
			t.Errorf("path salah: %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		gotTo, _ = p["to"].(string)
		text, _ := p["text"].(map[string]any)
		gotBody, _ = text["body"].(string)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.1"}]}`))
	}))
	defer srv.Close()

	err := waSendText(context.Background(), srv.URL, "TOKEN123", "PHONEID", "628123456789", "Halo kartu ujian")
	if err != nil {
		t.Fatalf("kirim gagal: %v", err)
	}
	if gotAuth != "Bearer TOKEN123" {
		t.Errorf("auth salah: %q", gotAuth)
	}
	if gotTo != "628123456789" {
		t.Errorf("to salah: %q", gotTo)
	}
	if gotBody != "Halo kartu ujian" {
		t.Errorf("body salah: %q", gotBody)
	}
}

func TestWASendTextError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad token"}}`))
	}))
	defer srv.Close()
	err := waSendText(context.Background(), srv.URL, "X", "P", "628123456789", "halo")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("harus error 401, dapat: %v", err)
	}
}
