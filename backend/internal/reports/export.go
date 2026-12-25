package reports

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"
)

// exportHeaders sesuai PRD FR-3.6: nilai asli (sementara), penalti, dan nilai
// akhir ditampilkan terpisah (AC-8).
var exportHeaders = []string{"No", "Nama", "Kelas", "Percobaan ke-", "Mulai", "Selesai",
	"Durasi (m:ss)", "Nilai (Sementara)", "Penalti", "Nilai Akhir", "Status", "Kecurangan"}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}
func fmtNum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func durStr(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	return fmt.Sprintf("%d:%02d", sec/60, sec%60)
}

func fmtTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Format("02/01/2006 15:04")
}

func contentDisposition(w http.ResponseWriter, filename string) {
	filename = strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, filename)
	if filename == "" {
		filename = "export"
	}
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, filename, url.QueryEscape(filename)))
}

// exportRekap — GET /reports/exams/{id}/export?format=xlsx|csv|pdf.
func (m *Module) exportRekap(w http.ResponseWriter, r *http.Request) {
	examID, err := urlUUID(r, "examId")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "xlsx"
	}
	if format != "xlsx" && format != "csv" && format != "pdf" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Parameter format tidak valid (xlsx|csv|pdf)"))
		return
	}
	tenantID, err := tenantOf(r)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if format == "pdf" {
		m.exportRekapPDF(w, r, tenantID, examID)
		return
	}
	m.exportRekapSpreadsheet(w, r, tenantID, examID, format)
}

func rekapFilename(code, title, format string) string {
	return fmt.Sprintf("rekap-%s-%s.%s", slug(code), slug(title), format)
}

func rekapRow(a attemptRow, number int) []string {
	cheat := "-"
	if a.CheatingStatus != "" && a.CheatingStatus != "none" {
		cheat = strings.ReplaceAll(a.CheatingStatus, "_", " ")
	}
	return []string{
		strconv.Itoa(number), a.Name, a.Class, strconv.Itoa(a.AttemptNo),
		fmtTime(a.StartedAt), fmtTime(a.SubmittedAt), durStr(a.DurationSeconds),
		numVal(a.Score), numVal(a.PenaltyPoints), numVal(a.FinalScore), a.Status, cheat,
	}
}

// PDF memerlukan seluruh baris untuk layout; jalur ini dibatasi hanya untuk PDF.
func (m *Module) exportRekapPDF(w http.ResponseWriter, r *http.Request, tenantID, examID string) {
	code, title, rows, err := m.loadRekapRows(r, tenantID, examID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	m.pdfRekap(w, rekapFilename(code, title, "pdf"), code, title, rows)
}

func (m *Module) loadRekapRows(r *http.Request, tenantID, examID string) (string, string, [][]string, error) {
	var code, title string
	rows := [][]string{}
	err := m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `SELECT exam_code, name FROM exams WHERE id=$1`, examID).
			Scan(&code, &title); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Ujian tidak ditemukan")
			}
			return err
		}
		rs, err := tx.Query(r.Context(), examStudentsSQL, examID, nil)
		if err != nil {
			return err
		}
		number := 0
		return scanAttemptRows(rs, func(a attemptRow) {
			number++
			rows = append(rows, rekapRow(a, number))
		})
	})
	return code, title, rows, err
}

// exportRekapSpreadsheet streaming ke temporary file; error query/tulis ditangani
// sebelum header HTTP, dan network backpressure tidak menahan transaksi DB.
func (m *Module) exportRekapSpreadsheet(w http.ResponseWriter, r *http.Request, tenantID, examID, format string) {
	tmp, err := os.CreateTemp("", "flowcbt-rekap-export-*")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	defer httpx.CleanupTempFile(tmp)
	var csvWriter *csv.Writer
	var workbook *excelize.File
	var stream *excelize.StreamWriter
	workbookClosed := false
	if format == "csv" {
		if _, err := tmp.Write([]byte("\xEF\xBB\xBF")); err != nil {
			httpx.Error(w, err)
			return
		}
		csvWriter = csv.NewWriter(tmp)
		if err := writeReportCSVRecord(csvWriter, exportHeaders); err != nil {
			httpx.Error(w, err)
			return
		}
	} else {
		workbook, stream, err = newRekapStreamWorkbook()
		if err != nil {
			httpx.Error(w, err)
			return
		}
		defer func() {
			if !workbookClosed {
				_ = workbook.Close()
			}
		}()
	}

	var code, title string
	rowNumber := 0
	err = m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `SELECT exam_code, name FROM exams WHERE id=$1`, examID).
			Scan(&code, &title); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Ujian tidak ditemukan")
			}
			return err
		}
		rs, err := tx.Query(r.Context(), examStudentsSQL, examID, nil)
		if err != nil {
			return err
		}
		var writeErr error
		scanErr := scanAttemptRows(rs, func(a attemptRow) {
			if writeErr != nil {
				return
			}
			rowNumber++
			values := rekapRow(a, rowNumber)
			if format == "csv" {
				writeErr = writeReportCSVRecord(csvWriter, values)
				return
			}
			cell, err := excelize.CoordinatesToCellName(1, rowNumber+1)
			if err != nil {
				writeErr = err
				return
			}
			writeErr = stream.SetRow(cell, reportStreamRow(values))
		})
		if scanErr != nil {
			return scanErr
		}
		return writeErr
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}

	filename := rekapFilename(code, title, format)
	if format == "csv" {
		csvWriter.Flush()
		if err := csvWriter.Error(); err != nil {
			httpx.Error(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	} else {
		if err := stream.Flush(); err != nil {
			httpx.Error(w, err)
			return
		}
		if err := workbook.Write(tmp); err != nil {
			httpx.Error(w, err)
			return
		}
		if err := workbook.Close(); err != nil {
			httpx.Error(w, err)
			return
		}
		workbookClosed = true
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		httpx.Error(w, err)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	contentDisposition(w, filename)
	if stat, err := tmp.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, tmp)
}

// numVal: nilai numerik → teks; NULL (belum dinilai) → "-".
func numVal(p *float64) string {
	if p == nil {
		return "-"
	}
	return fmtNum(*p)
}

func safeReportRow(row []string) []string {
	out := make([]string, len(row))
	for i, value := range row {
		out[i] = httpx.SpreadsheetSafe(value)
	}
	return out
}

func reportStreamRow(row []string, headerStyle ...int) []interface{} {
	safe := safeReportRow(row)
	styleID := 0
	if len(headerStyle) > 0 {
		styleID = headerStyle[0]
	}
	out := make([]interface{}, len(safe))
	for i, value := range safe {
		out[i] = excelize.Cell{StyleID: styleID, Value: value}
	}
	return out
}

func writeReportCSVRecord(writer *csv.Writer, row []string) error {
	return writer.Write(safeReportRow(row))
}

func newRekapStreamWorkbook() (*excelize.File, *excelize.StreamWriter, error) {
	workbook := excelize.NewFile()
	const sheet = "Rekap"
	if err := workbook.SetSheetName("Sheet1", sheet); err != nil {
		workbook.Close()
		return nil, nil, err
	}
	stream, err := workbook.NewStreamWriter(sheet)
	if err != nil {
		workbook.Close()
		return nil, nil, err
	}
	styleID, err := workbook.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true},
		Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{"#EAF0F8"}},
	})
	if err != nil {
		workbook.Close()
		return nil, nil, err
	}
	for i, width := range []float64{5, 30, 16, 14, 18, 18, 12, 16, 10, 12, 14, 12} {
		if err := stream.SetColWidth(i+1, i+1, width); err != nil {
			workbook.Close()
			return nil, nil, err
		}
	}
	if err := stream.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
		workbook.Close()
		return nil, nil, err
	}
	if err := stream.SetRow("A1", reportStreamRow(exportHeaders, styleID)); err != nil {
		workbook.Close()
		return nil, nil, err
	}
	return workbook, stream, nil
}

// ---- Helper compat untuk pemanggil/test lama ----

func writeXLSX(w http.ResponseWriter, filename string, header []string, data [][]string) {
	workbook := excelize.NewFile()
	closed := false
	defer func() {
		if !closed {
			_ = workbook.Close()
		}
	}()
	const sheet = "Rekap"
	if err := workbook.SetSheetName("Sheet1", sheet); err != nil {
		httpx.Error(w, err)
		return
	}
	stream, err := workbook.NewStreamWriter(sheet)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if err := stream.SetRow("A1", reportStreamRow(header)); err != nil {
		httpx.Error(w, err)
		return
	}
	for i, row := range data {
		cell, err := excelize.CoordinatesToCellName(1, i+2)
		if err != nil {
			httpx.Error(w, err)
			return
		}
		if err := stream.SetRow(cell, reportStreamRow(row)); err != nil {
			httpx.Error(w, err)
			return
		}
	}
	tmp, err := os.CreateTemp("", "flowcbt-rekap-*.xlsx")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	defer httpx.CleanupTempFile(tmp)
	if err := stream.Flush(); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := workbook.Write(tmp); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := workbook.Close(); err != nil {
		httpx.Error(w, err)
		return
	}
	closed = true
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		httpx.Error(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	contentDisposition(w, filename)
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, tmp)
}

func writeCSV(w http.ResponseWriter, filename string, header []string, data [][]string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	contentDisposition(w, filename)
	_, _ = w.Write([]byte("\xEF\xBB\xBF"))
	writer := csv.NewWriter(w)
	if err := writeReportCSVRecord(writer, header); err != nil {
		return
	}
	for _, row := range data {
		if err := writeReportCSVRecord(writer, row); err != nil {
			return
		}
	}
	writer.Flush()
}
