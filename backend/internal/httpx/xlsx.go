package httpx

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/xuri/excelize/v2"
)

const (
	DefaultMaxImportRows   = 1000
	MaxImportRowsHardLimit = 10000
	MaxImportColumns       = 64
	MaxImportCellBytes     = 1 << 20
	xlsxXMLMemoryLimit     = 4 << 20
)

// ReadXLSXRows membaca sheet pertama dari temporary file dengan memory bounded.
// ValidateZip memeriksa seluruh entry terlebih dahulu; excelize kemudian diberi
// limit unzip sendiri dan iterator Rows mencegah GetRows membaca seluruh sheet.
func ReadXLSXRows(filename string, maxCompressed, maxUncompressed int64, maxRows int) ([][]string, error) {
	if maxRows <= 0 {
		maxRows = DefaultMaxImportRows
	}
	if maxRows > MaxImportRowsHardLimit {
		maxRows = MaxImportRowsHardLimit
	}
	if maxUncompressed <= 0 {
		maxUncompressed = DefaultMaxOfficeUncompressedBytes
	}
	file, err := os.Open(filepath.Clean(filename))
	if err != nil {
		return nil, err
	}
	stat, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	_, validateErr := ValidateZip(file, stat.Size(), ZipLimits{
		MaxCompressedBytes: maxCompressed, MaxUncompressedBytes: maxUncompressed,
	})
	closeErr := file.Close()
	if validateErr != nil {
		return nil, validateErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	xmlMemoryLimit := int64(xlsxXMLMemoryLimit)
	if xmlMemoryLimit > maxUncompressed {
		xmlMemoryLimit = maxUncompressed
	}
	workbook, err := excelize.OpenFile(filepath.Clean(filename), excelize.Options{
		UnzipSizeLimit: maxUncompressed, UnzipXMLSizeLimit: xmlMemoryLimit,
		TmpDir: filepath.Dir(filename),
	})
	if err != nil {
		return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Berkas Excel tidak dapat dibaca")
	}
	defer workbook.Close()
	sheets := workbook.GetSheetList()
	if len(sheets) == 0 {
		return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Berkas Excel tidak memiliki sheet")
	}
	rows, err := workbook.Rows(sheets[0])
	if err != nil {
		return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Sheet pertama tidak bisa dibaca")
	}
	defer rows.Close()
	out := make([][]string, 0, 128)
	for rows.Next() {
		// Satu header + maxRows data. Baris tambahan ditolak, bukan dipotong.
		if len(out) >= maxRows+1 {
			return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Jumlah baris import melebihi batas "+strconv.Itoa(maxRows))
		}
		columns, err := rows.Columns()
		if err != nil {
			return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Baris Excel tidak dapat dibaca")
		}
		if len(columns) > MaxImportColumns {
			return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Jumlah kolom import melebihi batas")
		}
		for i := range columns {
			if len(columns[i]) > MaxImportCellBytes {
				return nil, NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Ukuran sel import melebihi batas")
			}
		}
		out = append(out, columns)
	}
	if err := rows.Error(); err != nil {
		return nil, NewErr(http.StatusBadRequest, "VALIDATION", "Sheet pertama tidak bisa dibaca")
	}
	return out, nil
}

// NormalizeOfficeError menjaga error API tetap utuh dan memetakan error I/O
// excelize/os yang tidak terduga ke 400 pada jalur import user-supplied file.
func NormalizeOfficeError(err error) error {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return err
	}
	return NewErr(http.StatusBadRequest, "VALIDATION", "Berkas Office tidak valid")
}
