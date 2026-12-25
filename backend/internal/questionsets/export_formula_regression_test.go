package questionsets

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestQuestionExportFormulaSafeAndWorkbookValid(t *testing.T) {
	workbook := excelize.NewFile()
	sheet := workbook.GetSheetName(0)
	question := exportQuestion{typ: "essay", body: "=1+1", key: `{"rubric":"@cmd"}`, explanation: "-2+3"}
	writeQuestionRow(workbook, sheet, 2, question, nil)
	for cell, want := range map[string]string{"B2": "'=1+1", "I2": "'@cmd", "L2": "'-2+3"} {
		got, err := workbook.GetCellValue(sheet, cell)
		if err != nil || got != want {
			t.Errorf("cell %s = %q, want %q (err=%v)", cell, got, want, err)
		}
	}
	recorder := httptest.NewRecorder()
	writeXLSX(recorder, workbook, "bad\"\r\n.xlsx")
	if recorder.Code != 200 {
		t.Fatalf("status = %d", recorder.Code)
	}
	if strings.ContainsAny(recorder.Header().Get("Content-Disposition"), "\r\n") {
		t.Fatal("filename mengandung CRLF")
	}
	opened, err := excelize.OpenReader(bytes.NewReader(recorder.Body.Bytes()))
	if err != nil {
		t.Fatalf("workbook hasil temporary file tidak valid: %v", err)
	}
	opened.Close()
}
