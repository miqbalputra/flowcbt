package billing

import (
	"bytes"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestBillingWorkbookStreamsFormulaSafeCells(t *testing.T) {
	workbook, err := buildXLSXFile(sheetXLSX{
		Nama: "Siswa", Header: []string{"Nama", "Kelas", "Status"},
		Baris: [][]string{{"=1+1", "X IPA 1", "active"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := workbook.Write(&buf); err != nil {
		t.Fatal(err)
	}
	if err := workbook.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := excelize.OpenReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("workbook billing tidak valid: %v", err)
	}
	defer opened.Close()
	value, err := opened.GetCellValue("Siswa", "A2")
	if err != nil || value != "'=1+1" {
		t.Fatalf("formula billing = %q, err=%v", value, err)
	}
}
