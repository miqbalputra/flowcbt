package httpx

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func makeResourceZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, data := range entries {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidateZipEnforcesActualUncompressedBudget(t *testing.T) {
	data := makeResourceZip(t, map[string][]byte{
		"a.xml": bytes.Repeat([]byte("a"), 600),
		"b.xml": bytes.Repeat([]byte("b"), 600),
	})
	_, err := ValidateZip(bytes.NewReader(data), int64(len(data)), ZipLimits{MaxCompressedBytes: int64(len(data)), MaxUncompressedBytes: 1000, MaxEntries: 10})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("zip bomb harus menghasilkan 413, got %v", err)
	}
	if _, err := ValidateZip(bytes.NewReader(data), int64(len(data)), ZipLimits{MaxCompressedBytes: int64(len(data)), MaxUncompressedBytes: 1200, MaxEntries: 10}); err != nil {
		t.Fatalf("zip dalam batas harus valid: %v", err)
	}
}

func TestValidateZipEnforcesEntryCount(t *testing.T) {
	data := makeResourceZip(t, map[string][]byte{"a": []byte("a"), "b": []byte("b"), "c": []byte("c")})
	_, err := ValidateZip(bytes.NewReader(data), int64(len(data)), ZipLimits{MaxCompressedBytes: int64(len(data)), MaxUncompressedBytes: 1000, MaxEntries: 2})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("jumlah entry harus dibatasi, got %v", err)
	}
}

func TestSpoolUploadLimitAndCleanup(t *testing.T) {
	if _, err := SpoolUpload(strings.NewReader("12345678901"), 10, "flowcbt-test-*"); err == nil {
		t.Fatal("file melebihi batas harus ditolak")
	}
	file, err := SpoolUpload(strings.NewReader("1234567890"), 10, "flowcbt-test-*")
	if err != nil {
		t.Fatal(err)
	}
	name := file.Name()
	content, err := os.ReadFile(name)
	if err != nil || string(content) != "1234567890" {
		t.Fatalf("spool content = %q, err=%v", content, err)
	}
	CleanupTempFile(file)
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatalf("temporary file tidak dibersihkan: %v", err)
	}
}

func TestMultipartTotalLimitAppliedBeforeParse(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	field, err := writer.CreateFormField("padding")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := field.Write(bytes.Repeat([]byte("x"), (1<<20)+4096)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", &body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	defer CleanupMultipart(r)
	err = ParseMultipartForm(nil, r, 1024, 32<<10)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("total multipart harus 413 sebelum parse penuh, got %v", err)
	}
}

const testMultipartBoundary = "flowcbt-test-boundary-7f3a9c"

func writeRepeatedTestByte(t *testing.T, dst io.Writer, count int, value byte) {
	t.Helper()
	chunk := bytes.Repeat([]byte{value}, 32<<10)
	for count > 0 {
		n := len(chunk)
		if count < n {
			n = count
		}
		if _, err := dst.Write(chunk[:n]); err != nil {
			t.Fatal(err)
		}
		count -= n
	}
}

// makeSizedMultipart membangun body dengan ukuran total persis tanpa menahan
// salinan file/padding tambahan selain buffer body sendiri.
func makeSizedMultipart(t *testing.T, fileSize, totalSize int) []byte {
	t.Helper()
	build := func(fileBytes, paddingBytes int) []byte {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary(testMultipartBoundary); err != nil {
			t.Fatal(err)
		}
		file, err := writer.CreateFormFile("file", "upload.bin")
		if err != nil {
			t.Fatal(err)
		}
		writeRepeatedTestByte(t, file, fileBytes, 'f')
		padding, err := writer.CreateFormField("padding")
		if err != nil {
			t.Fatal(err)
		}
		writeRepeatedTestByte(t, padding, paddingBytes, 'p')
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return body.Bytes()
	}

	// Framing tidak bergantung pada panjang konten. Ukuran dasar dengan file
	// kosong + fileSize memberi overhead persis tanpa membuat salinan besar.
	baseSize := len(build(0, 0)) + fileSize
	paddingSize := totalSize - baseSize
	if paddingSize < 0 {
		t.Fatalf("total %d lebih kecil dari framing+file %d", totalSize, baseSize)
	}
	body := build(fileSize, paddingSize)
	if len(body) != totalSize {
		t.Fatalf("ukuran body=%d, want %d", len(body), totalSize)
	}
	return body
}

func newSizedMultipartRequest(body []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	r.Header.Set("Content-Type", "multipart/form-data; boundary="+testMultipartBoundary)
	return r
}

func requireMultipartAPIStatus(t *testing.T, err error, status int) {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != status {
		t.Fatalf("error=%v, want API status %d", err, status)
	}
}

func TestMultipartActualUploadBoundaries(t *testing.T) {
	const fileMax = int64(20 << 20)                    // 20971520 byte
	const totalMax = fileMax + MultipartOverheadBytes  // 22020096 byte (21 MiB)
	const outerMax = totalMax + MultipartOverheadBytes // 23068672 byte (22 MiB)

	t.Run("exact file and total accepted", func(t *testing.T) {
		r := newSizedMultipartRequest(makeSizedMultipart(t, int(fileMax), int(totalMax)))
		defer CleanupMultipart(r)
		if err := ParseMultipartForm(nil, r, fileMax, 1<<20); err != nil {
			t.Fatalf("batas file+total yang tepat harus diterima: %v", err)
		}
		files := r.MultipartForm.File["file"]
		if len(files) != 1 {
			t.Fatalf("jumlah file=%d, want 1", len(files))
		}
		src, err := files[0].Open()
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		spooled, err := SpoolUpload(src, fileMax, "flowcbt-boundary-*")
		if err != nil {
			t.Fatalf("file tepat 20MiB harus diterima SpoolUpload: %v", err)
		}
		defer CleanupTempFile(spooled)
		info, err := spooled.Stat()
		if err != nil || info.Size() != fileMax {
			t.Fatalf("ukuran spool=%v err=%v, want %d", info, err, fileMax)
		}
	})

	t.Run("total plus one rejected by parser below outer margin", func(t *testing.T) {
		r := newSizedMultipartRequest(makeSizedMultipart(t, int(fileMax), int(totalMax+1)))
		defer CleanupMultipart(r)
		// Simulasikan outer proxy 22MiB. Body 21MiB+1 lolos outer tetapi harus
		// ditolak oleh MaxBytesReader parser 21MiB.
		r.Body = http.MaxBytesReader(nil, r.Body, outerMax)
		err := ParseMultipartForm(nil, r, fileMax, 1<<20)
		requireMultipartAPIStatus(t, err, http.StatusRequestEntityTooLarge)
	})

	t.Run("file plus one rejected even when total below limit", func(t *testing.T) {
		r := newSizedMultipartRequest(makeSizedMultipart(t, int(fileMax+1), int(totalMax-1)))
		defer CleanupMultipart(r)
		if err := ParseMultipartForm(nil, r, fileMax, 1<<20); err != nil {
			t.Fatalf("total di bawah batas seharusnya lolos parser: %v", err)
		}
		src, err := r.MultipartForm.File["file"][0].Open()
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		spooled, err := SpoolUpload(src, fileMax, "flowcbt-boundary-*")
		if spooled != nil {
			CleanupTempFile(spooled)
		}
		requireMultipartAPIStatus(t, err, http.StatusRequestEntityTooLarge)
	})
}
