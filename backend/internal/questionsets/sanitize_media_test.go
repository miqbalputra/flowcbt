package questionsets

import (
	"strings"
	"testing"
)

func TestSanitizeHTMLMedia(t *testing.T) {
	in := `<p>` +
		`<video src="/api/v1/media/t/abc.mp4" controls onerror="alert(1)"></video>` +
		`<audio src="/api/v1/media/t/a.mp3"></audio>` +
		`<img src="/api/v1/media/t/x.png">` +
		`<video src="https://evil.example/x.mp4"></video>` +
		`<img src="javascript:alert(1)">` +
		`<video src="data:video/mp4;base64,AAAA"></video>` +
		`</p>`
	out := sanitizeHTML(in)
	if !strings.Contains(out, `<video src="/api/v1/media/t/abc.mp4" controls preload="metadata"></video>`) {
		t.Fatalf("video internal harus dipertahankan: %s", out)
	}
	if !strings.Contains(out, `<audio src="/api/v1/media/t/a.mp3" controls></audio>`) {
		t.Fatalf("audio internal harus dipertahankan: %s", out)
	}
	if !strings.Contains(out, `<img src="/api/v1/media/t/x.png">`) {
		t.Fatalf("img internal harus dipertahankan: %s", out)
	}
	if strings.Contains(out, "evil.example") || strings.Contains(out, "javascript:") || strings.Contains(out, "data:video") {
		t.Fatalf("src eksternal/berbahaya harus dibuang: %s", out)
	}
	if strings.Contains(out, "onerror") {
		t.Fatalf("atribut event harus dibuang: %s", out)
	}
}

func TestSanitizeHTMLScriptStillDropped(t *testing.T) {
	out := sanitizeHTML(`<p>halo<script>alert(1)</script><b>tebal</b></p>`)
	if strings.Contains(out, "script") || strings.Contains(out, "alert") {
		t.Fatalf("script harus dibuang beserta isinya: %s", out)
	}
	if !strings.Contains(out, "<b>tebal</b>") {
		t.Fatalf("tag aman harus tetap: %s", out)
	}
}
