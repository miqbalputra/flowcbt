package reports

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestRekapStreamWorkbookIsValidAndFormulaSafe(t *testing.T) {
	workbook, stream, err := newRekapStreamWorkbook()
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetRow("A2", reportStreamRow([]string{"1", "=1+1"})); err != nil {
		t.Fatal(err)
	}
	if err := stream.Flush(); err != nil {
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
		t.Fatalf("workbook hasil streaming tidak valid: %v", err)
	}
	defer opened.Close()
	value, err := opened.GetCellValue("Rekap", "B2")
	if err != nil || value != "'=1+1" {
		t.Fatalf("formula cell = %q, err=%v", value, err)
	}
}

func TestReportCSVAndDispositionAreSafe(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeCSV(recorder, "rekap\"\r\n.csv", exportHeaders, [][]string{{"1", "@cmd"}})
	if strings.ContainsAny(recorder.Header().Get("Content-Disposition"), "\r\n") {
		t.Fatal("header disposition mengandung CRLF")
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "'@cmd") {
		t.Fatalf("formula CSV tidak dinetralkan: %q", body)
	}
}
