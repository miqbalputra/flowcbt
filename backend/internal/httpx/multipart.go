package httpx

import (
	"errors"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"os"
)

// MultipartOverheadBytes membatasi seluruh field/form di luar berkas utama.
// Batas ini mencegah request dengan file kecil tetapi field multipart raksasa.
const MultipartOverheadBytes int64 = 1 << 20
const MaxUploadFileBytes int64 = 64 << 20

// ParseMultipartForm memasang MaxBytesReader sebelum parsing dan memakai
// maxMemory hanya sebagai ambang buffer multipart (sisanya dapat berupa temporary
// file). fileMax membatasi berkas utama; total request dibatasi fileMax+overhead.
func ParseMultipartForm(w http.ResponseWriter, r *http.Request, fileMax, maxMemory int64) error {
	if fileMax <= 0 || fileMax > MaxUploadFileBytes || fileMax > math.MaxInt64-MultipartOverheadBytes {
		return NewErr(http.StatusInternalServerError, "INVALID_UPLOAD_LIMIT", "Konfigurasi batas unggahan tidak valid")
	}
	if maxMemory <= 0 {
		maxMemory = 32 << 10
	}
	if maxMemory > fileMax {
		maxMemory = fileMax
	}
	r.Body = http.MaxBytesReader(w, r.Body, fileMax+MultipartOverheadBytes)
	if err := r.ParseMultipartForm(maxMemory); err != nil {
		return MultipartError(err)
	}
	return nil
}

func MultipartError(err error) error {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Form-data melebihi batas ukuran yang diizinkan")
	}
	return NewErr(http.StatusBadRequest, "VALIDATION", "Form-data unggahan tidak valid")
}

// CleanupMultipart menghapus temporary file yang dibuat ParseMultipartForm.
// Aman dipanggil lebih dari satu kali dan ketika parsing gagal.
func CleanupMultipart(r *http.Request) {
	if r != nil && r.MultipartForm != nil {
		_ = r.MultipartForm.RemoveAll()
	}
}

// SpoolUpload menyalin upload ke temporary file mode 0600 dengan buffer tetap.
// File dikembalikan pada posisi awal; pemanggil wajib men-defer CleanupTempFile.
func SpoolUpload(src io.Reader, maxBytes int64, pattern string) (*os.File, error) {
	if src == nil || maxBytes <= 0 || maxBytes > MaxUploadFileBytes || maxBytes == math.MaxInt64 {
		return nil, NewErr(http.StatusInternalServerError, "INVALID_UPLOAD_LIMIT", "Konfigurasi batas unggahan tidak valid")
	}
	tmp, err := os.CreateTemp("", pattern)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}
	written, err := io.CopyBuffer(tmp, io.LimitReader(src, maxBytes+1), make([]byte, 32<<10))
	if err != nil {
		cleanup()
		return nil, err
	}
	if written > maxBytes {
		cleanup()
		return nil, NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Ukuran berkas melebihi batas")
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, err
	}
	return tmp, nil
}

func CleanupTempFile(file *os.File) {
	if file == nil {
		return
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
}
