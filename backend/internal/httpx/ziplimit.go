package httpx

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
)

const (
	DefaultMaxOfficeUncompressedBytes int64 = 64 << 20
	DefaultMaxOfficeZipEntries              = 2048
)

// ZipLimits membatasi compressed size, total uncompressed aktual, dan jumlah
// entry. Pembatasan hanya pada metadata zip tidak cukup karena header dapat
// dipalsukan; ValidateZip karena itu juga membaca setiap entry sampai EOF.
type ZipLimits struct {
	MaxCompressedBytes   int64
	MaxUncompressedBytes int64
	MaxEntries           int
}

func (l ZipLimits) withDefaults() ZipLimits {
	if l.MaxUncompressedBytes <= 0 {
		l.MaxUncompressedBytes = DefaultMaxOfficeUncompressedBytes
	}
	if l.MaxEntries <= 0 {
		l.MaxEntries = DefaultMaxOfficeZipEntries
	}
	return l
}

// ValidateZip memvalidasi seluruh entry secara streaming dan mengembalikan zip
// reader yang dapat dipakai untuk membaca entry tertentu sekali lagi. Semua
// error validasi/limit berupa *APIError agar handler tidak berubah menjadi 500.
func ValidateZip(reader io.ReaderAt, size int64, limits ZipLimits) (*zip.Reader, error) {
	limits = limits.withDefaults()
	if reader == nil || size < 0 {
		return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Arsip Office tidak dapat dibaca")
	}
	if limits.MaxCompressedBytes > 0 && size > limits.MaxCompressedBytes {
		return nil, NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Ukuran compressed archive melebihi batas")
	}
	zr, err := zip.NewReader(reader, size)
	if err != nil {
		return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Arsip Office/ZIP tidak valid")
	}
	if len(zr.File) > limits.MaxEntries {
		return nil, NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Jumlah entry archive melebihi batas")
	}
	var declaredTotal uint64
	for _, entry := range zr.File {
		if entry.UncompressedSize64 > uint64(limits.MaxUncompressedBytes) ||
			declaredTotal > uint64(limits.MaxUncompressedBytes)-entry.UncompressedSize64 {
			return nil, NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Total uncompressed archive melebihi batas")
		}
		declaredTotal += entry.UncompressedSize64
	}

	var actualTotal int64
	for _, entry := range zr.File {
		rc, err := entry.Open()
		if err != nil {
			return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Entry archive tidak dapat dibaca")
		}
		remaining := limits.MaxUncompressedBytes - actualTotal
		n, copyErr := io.Copy(io.Discard, io.LimitReader(rc, remaining+1))
		closeErr := rc.Close()
		if n > remaining {
			return nil, NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Total uncompressed archive melebihi batas")
		}
		if copyErr != nil || closeErr != nil {
			return nil, NewErr(http.StatusBadRequest, "VALIDATION", fmt.Sprintf("Entry archive rusak: %s", entry.Name))
		}
		if n < 0 || uint64(n) != entry.UncompressedSize64 {
			return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Ukuran entry archive tidak konsisten")
		}
		actualTotal += n
	}
	return zr, nil
}
