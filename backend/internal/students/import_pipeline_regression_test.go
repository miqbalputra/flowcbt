package students

import (
	"context"
	"errors"
	"strings"
	"testing"

	"flowcbt/backend/internal/auth"

	"github.com/xuri/excelize/v2"
)

func TestReadCSVRowsRejectsExtraRowWithoutTruncation(t *testing.T) {
	input := "Nama;Kelas\nA;X\nB;X\nC;X\n"
	if _, err := readCSVRows(strings.NewReader(input), 2); err == nil {
		t.Fatal("baris melebihi batas harus ditolak")
	}
	rows, err := readCSVRows(strings.NewReader("Nama;Kelas\nA;X\nB;X\n"), 2)
	if err != nil || len(rows) != 3 {
		t.Fatalf("batas exact harus diterima: rows=%d err=%v", len(rows), err)
	}
}

func TestParseXLSXRowsRejectsExtraRowWithoutTruncation(t *testing.T) {
	workbook := excelize.NewFile()
	defer workbook.Close()
	sheet := workbook.GetSheetName(0)
	for row, value := range []string{"Nama", "A", "B", "C"} {
		cell, _ := excelize.CoordinatesToCellName(1, row+1)
		if err := workbook.SetCellValue(sheet, cell, value); err != nil {
			t.Fatal(err)
		}
	}
	buf, err := workbook.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseXLSXRows(buf.Bytes(), 2); err == nil {
		t.Fatal("XLSX dengan data melebihi batas harus ditolak")
	}
	rows, err := parseXLSXRows(buf.Bytes(), 3)
	if err != nil || len(rows) != 4 {
		t.Fatalf("XLSX exact limit harus diterima: rows=%d err=%v", len(rows), err)
	}
}

func TestPrepareImportHashesVerifiesAndHonorsCancellation(t *testing.T) {
	rows := []importCommitRow{{Name: "A"}, {Name: "B"}}
	credentials, err := prepareImportHashes(context.Background(), rows, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(credentials) != 2 || credentials[0].tempPassword == credentials[1].tempPassword {
		t.Fatalf("credential tidak lengkap/unik: %+v", credentials)
	}
	if !auth.VerifyPassword(credentials[0].tempPassword, credentials[0].passwordHash) {
		t.Fatal("hash hasil worker tidak dapat diverifikasi")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := prepareImportHashes(ctx, rows[:1], 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}
