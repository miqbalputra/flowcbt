package questionsets

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMediaSniffShortInputDoesNotPanic(t *testing.T) {
	if mediaContentMatches([]byte{0x01}, "image/png") {
		t.Fatal("byte acak pendek tidak boleh dianggap PNG")
	}
	gif := []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, 0xff, 0xff, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b}
	if !mediaContentMatches(gif, "image/gif") {
		t.Fatal("GIF valid berukuran kecil harus dikenali tanpa slicing panic")
	}
}

func TestMediaCaptureWriterBoundsSniffBuffer(t *testing.T) {
	capture := &mediaCaptureWriter{w: io.Discard, sniff: make([]byte, 0, 512)}
	input := bytes.Repeat([]byte{0x41}, 600)
	if _, err := capture.Write(input); err != nil {
		t.Fatal(err)
	}
	if capture.written != 600 || len(capture.sniff) != 512 {
		t.Fatalf("written=%d sniff=%d, want 600/512", capture.written, len(capture.sniff))
	}
}

func TestParseMediaObjectPathRejectsSnapshotAndTraversal(t *testing.T) {
	for _, target := range []string{
		"/api/v1/media/tenant/exam-snapshots/secret.jpg",
		"/api/v1/media/tenant/../secret.jpg",
		"/api/v1/media/tenant/nested/file.png",
	} {
		r := httptest.NewRequest("GET", target, nil)
		if _, _, _, ok := parseMediaObjectPath(r); ok {
			t.Errorf("path berbahaya diterima: %s", target)
		}
	}
	r := httptest.NewRequest("GET", "/api/v1/media/tenant/file.png", nil)
	tenant, name, rel, ok := parseMediaObjectPath(r)
	if !ok || tenant != "tenant" || name != "file.png" || rel != "tenant/file.png" {
		t.Fatalf("path valid salah: %q %q %q %v", tenant, name, rel, ok)
	}
}

func TestOpenMediaFileRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "tenant"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tenant", "ok.png"), []byte("ok"), 0o640); err != nil {
		t.Fatal(err)
	}
	file, stat, err := openMediaFile(root, "tenant", "ok.png")
	if err != nil {
		t.Fatal(err)
	}
	if stat.Size() != 2 {
		t.Fatalf("size = %d", stat.Size())
	}
	file.Close()
	outside := filepath.Join(t.TempDir(), "outside.png")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "tenant", "link.png")); err != nil {
		t.Skipf("symlink tidak tersedia: %v", err)
	}
	if _, _, err := openMediaFile(root, "tenant", "link.png"); err == nil {
		t.Fatal("symlink media harus ditolak")
	}
}
