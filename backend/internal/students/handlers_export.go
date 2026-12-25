package students

import (
	"bytes"
	"encoding/csv"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"
)

// ---------- Export siswa (FR-3.4) ----------

var exportHeaders = []string{"Nama", "Jenis Kelamin", "Kelas", "NIS", "Username", "Email", "HP Wali", "Status"}

// GET /students/export?class_id=&q=&guest=&format=xlsx|csv
func (m *Module) exportStudents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	q := r.URL.Query()
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}

	classID := strings.TrimSpace(q.Get("class_id"))
	if classID != "" && !isUUID(classID) {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "class_id tidak valid"))
		return
	}
	if classID != "" && !access.allows(classID) {
		httpx.Error(w, httpx.NewErr(403, "CLASS_RESTRICTED", "Kelas di luar batasan akun guru"))
		return
	}
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "" {
		format = "xlsx"
	}
	if format != "xlsx" && format != "csv" {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "format harus xlsx atau csv"))
		return
	}

	where := " WHERE s.merged_into_id IS NULL"
	args := []any{}
	switch guestParam := strings.TrimSpace(q.Get("guest")); guestParam {
	case "true", "1":
		args = append(args, true)
		where += " AND s.is_guest = $" + itoa(len(args))
	case "all":
		// tanpa filter tamu
	default:
		args = append(args, false)
		where += " AND s.is_guest = $" + itoa(len(args))
	}
	if classID != "" {
		args = append(args, classID)
		where += " AND s.class_id = $" + itoa(len(args))
	}
	if search := strings.TrimSpace(q.Get("q")); search != "" {
		args = append(args, "%"+search+"%")
		n := len(args)
		where += " AND (s.name ILIKE $" + itoa(n) + " OR s.nis ILIKE $" + itoa(n) +
			" OR s.student_code ILIKE $" + itoa(n) + " OR s.username ILIKE $" + itoa(n) + ")"
	}
	if access.restricted {
		args = append(args, access.idList())
		where += " AND s.class_id::text = ANY($" + itoa(len(args)) + "::text[])"
	}

	// Spool hasil ke disk agar query/error selesai sebelum header HTTP dikirim,
	// tanpa menahan seluruh baris atau workbook di memori selama network write.
	tmp, err := os.CreateTemp("", "flowcbt-students-export-*")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	defer httpx.CleanupTempFile(tmp)
	stamp := time.Now().Format("20060102")
	filename := "siswa_" + stamp + "." + format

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
		csvWriter.Comma = ';'
		if err := writeStudentCSVRecord(csvWriter, exportHeaders); err != nil {
			httpx.Error(w, err)
			return
		}
	} else {
		workbook = excelize.NewFile()
		defer func() {
			if !workbookClosed {
				_ = workbook.Close()
			}
		}()
		const sheet = "Siswa"
		if err := workbook.SetSheetName("Sheet1", sheet); err != nil {
			httpx.Error(w, err)
			return
		}
		stream, err = workbook.NewStreamWriter(sheet)
		if err != nil {
			httpx.Error(w, err)
			return
		}
		_ = stream.SetColWidth(1, len(exportHeaders), 22)
		if err := stream.SetRow("A1", studentStreamRow(exportHeaders)); err != nil {
			httpx.Error(w, err)
			return
		}
	}

	rowNumber := 1
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT s.name, s.gender, COALESCE(c.name,''), COALESCE(s.nis,''), COALESCE(s.username,''),
			  COALESCE(s.email,''), COALESCE(s.parent_phone,''), s.status
			FROM students s LEFT JOIN classes c ON c.id = s.class_id`+where+`
			ORDER BY c.name NULLS LAST, s.name, s.id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name, gender, className, nis, username, email, phone, status string
			if err := rows.Scan(&name, &gender, &className, &nis, &username, &email, &phone, &status); err != nil {
				return err
			}
			rowNumber++
			values := []string{name, gender, className, nis, username, email, phone, status}
			if format == "csv" {
				if err := writeStudentCSVRecord(csvWriter, values); err != nil {
					return err
				}
				continue
			}
			cell, err := excelize.CoordinatesToCellName(1, rowNumber)
			if err != nil {
				return err
			}
			if err := stream.SetRow(cell, studentStreamRow(values)); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}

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
	if stat, err := tmp.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	}
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, tmp)
}

func safeStudentExportRow(row []string) []string {
	out := make([]string, len(row))
	for i, value := range row {
		out[i] = httpx.SpreadsheetSafe(value)
	}
	return out
}

func studentStreamRow(row []string) []interface{} {
	safe := safeStudentExportRow(row)
	out := make([]interface{}, len(safe))
	for i, value := range safe {
		out[i] = value
	}
	return out
}

func writeStudentCSVRecord(writer *csv.Writer, row []string) error {
	return writer.Write(safeStudentExportRow(row))
}

// csvBytes dipertahankan untuk pemanggil/test lama. Handler produksi tidak
// memakainya karena melakukan streaming ke temporary file.
func csvBytes(header []string, rows [][]string) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("\xEF\xBB\xBF")
	writer := csv.NewWriter(&buf)
	writer.Comma = ';'
	if err := writeStudentCSVRecord(writer, header); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if err := writeStudentCSVRecord(writer, row); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
