package cards

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/httpx"

	"github.com/go-pdf/fpdf"
)

func newResourceTestCardModule(t *testing.T) (*Module, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "tenant"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{UploadDir: root, CardsMaxImageBytes: 5 << 20, CardsMaxPDFRows: 10}
	return &Module{a: &app.App{Cfg: cfg}}, root
}

func writeResourcePNG(t *testing.T, filename string, width, height int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 80, B: 120, A: 255})
		}
	}
	file, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, img); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPhotoBytesCreatesBoundedThumbnailAndChecksTenant(t *testing.T) {
	module, root := newResourceTestCardModule(t)
	filename := filepath.Join(root, "tenant", "photo.png")
	writeResourcePNG(t, filename, 1000, 800)
	data, kind, ok := module.photoBytes("/api/v1/media/tenant/photo.png", "tenant")
	if !ok || kind != "PNG" {
		t.Fatalf("photo tidak dapat dibaca: kind=%q ok=%v", kind, ok)
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if config.Width > cardThumbnailWidth || config.Height > cardThumbnailHeight || config.Width == 1000 {
		t.Fatalf("thumbnail tidak dibatasi: %dx%d", config.Width, config.Height)
	}
	if _, _, ok := module.photoBytes("/api/v1/media/tenant/photo.png", "other-tenant"); ok {
		t.Fatal("photo lintas tenant harus ditolak")
	}
	module.a.Cfg.CardsMaxImageBytes = 16
	if _, _, ok := module.photoBytes("/api/v1/media/tenant/photo.png", "tenant"); ok {
		t.Fatal("photo melebihi byte limit harus ditolak")
	}
}

func TestDrawPhotoReusesRegisteredImageAfterSourceRemoved(t *testing.T) {
	module, root := newResourceTestCardModule(t)
	filename := filepath.Join(root, "tenant", "photo.png")
	writeResourcePNG(t, filename, 32, 48)
	url := "/api/v1/media/tenant/photo.png"
	name := cardImageName("foto-", url)
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.AddPage()
	module.drawPhoto(pdf, 0, 0, 20, 26, name, url, "tenant")
	if pdf.GetImageInfo(name) == nil || pdf.Error() != nil {
		t.Fatalf("image pertama tidak teregistrasi: %v", pdf.Error())
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	module.drawPhoto(pdf, 30, 0, 20, 26, name, url, "tenant")
	if pdf.Error() != nil {
		t.Fatalf("reuse membaca ulang file yang sudah dihapus: %v", pdf.Error())
	}
}

func TestCardsPDFStreamingAndRowLimit(t *testing.T) {
	module, root := newResourceTestCardModule(t)
	writeResourcePNG(t, filepath.Join(root, "tenant", "photo.png"), 32, 48)
	meta := &examMeta{Name: "Ujian", ExamCode: "EX", Token: "T", OpenAt: time.Now()}
	profile := &schoolProfile{Name: "Sekolah", Timezone: "Asia/Jakarta"}
	rows := []cardRow{{Name: "A", Number: "1", StudentCode: "S1", PhotoURL: "/api/v1/media/tenant/photo.png"}}
	var output bytes.Buffer
	if err := module.renderCardsPDFTo(&output, meta, profile, rows, "", "tenant"); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(output.Bytes(), []byte("%PDF")) {
		t.Fatal("output bukan PDF valid")
	}
	module.a.Cfg.CardsMaxPDFRows = 1
	err := module.renderCardsPDFTo(&bytes.Buffer{}, meta, profile, append(rows, rows[0]), "", "tenant")
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("row limit harus 413, got %v", err)
	}
	recorder := httptest.NewRecorder()
	module.a.Cfg.CardsMaxPDFRows = 10
	module.serveCardsPDF(recorder, "kartu.pdf", meta, profile, rows, "", "tenant")
	if recorder.Code != http.StatusOK || !bytes.HasPrefix(recorder.Body.Bytes(), []byte("%PDF")) {
		t.Fatalf("serve PDF gagal: status=%d", recorder.Code)
	}
}

func TestPhotoBytesRejectsSymlinkAndExcessDimensions(t *testing.T) {
	module, root := newResourceTestCardModule(t)
	outside := filepath.Join(t.TempDir(), "outside.png")
	writeResourcePNG(t, outside, 10, 10)
	if err := os.Symlink(outside, filepath.Join(root, "tenant", "link.png")); err != nil {
		t.Skipf("symlink tidak tersedia: %v", err)
	}
	if _, _, ok := module.photoBytes("/api/v1/media/tenant/link.png", "tenant"); ok {
		t.Fatal("symlink foto harus ditolak")
	}
	writeResourcePNG(t, filepath.Join(root, "tenant", "wide.png"), maxCardPhotoSourceDimension+1, 1)
	if _, _, ok := module.photoBytes("/api/v1/media/tenant/wide.png", "tenant"); ok {
		t.Fatal("dimensi foto berlebih harus ditolak sebelum decode penuh")
	}
}
