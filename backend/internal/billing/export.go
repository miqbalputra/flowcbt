package billing

// export.go — export data tenant milik owner (PRD 3.2: Export Semua Data).
// ZIP berisi tiga berkas: siswa.xlsx, hasil-ujian.xlsx, soal.xlsx.

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"
)

// sheetXLSX dipertahankan untuk helper compat. Jalur produksi tidak lagi
// mengisi Baris untuk seluruh tenant; data di-stream langsung dari pgx.Rows.
type sheetXLSX struct {
	Nama   string
	Header []string
	Baris  [][]string
}

type billingSheetQuery struct {
	meta  sheetXLSX
	query string
	scan  func(pgx.Rows) ([]string, error)
}

func billingStreamRow(row []string) []interface{} {
	out := make([]interface{}, len(row))
	for i, value := range row {
		out[i] = httpx.SpreadsheetSafe(value)
	}
	return out
}

func newBillingStreamWorkbook(sheet sheetXLSX) (*excelize.File, *excelize.StreamWriter, error) {
	workbook := excelize.NewFile()
	if err := workbook.SetSheetName("Sheet1", sheet.Nama); err != nil {
		workbook.Close()
		return nil, nil, err
	}
	stream, err := workbook.NewStreamWriter(sheet.Nama)
	if err != nil {
		workbook.Close()
		return nil, nil, err
	}
	if err := stream.SetRow("A1", billingStreamRow(sheet.Header)); err != nil {
		workbook.Close()
		return nil, nil, err
	}
	return workbook, stream, nil
}

// buildXLSXFile membuat workbook dari definisi lama; sudah formula-safe dan
// memakai StreamWriter. ExportAll produksi memakai appendBillingSheet langsung.
func buildXLSXFile(s sheetXLSX) (*excelize.File, error) {
	workbook, stream, err := newBillingStreamWorkbook(s)
	if err != nil {
		return nil, err
	}
	for i, row := range s.Baris {
		cell, err := excelize.CoordinatesToCellName(1, i+2)
		if err != nil {
			workbook.Close()
			return nil, err
		}
		if err := stream.SetRow(cell, billingStreamRow(row)); err != nil {
			workbook.Close()
			return nil, err
		}
	}
	if err := stream.Flush(); err != nil {
		workbook.Close()
		return nil, err
	}
	return workbook, nil
}

// formatFloat — tampilan angka desimal ringkas utk export.
func formatFloat(v float64) string { return fmt.Sprintf("%.2f", v) }

func (m *Module) appendBillingSheet(ctx context.Context, destination *zip.Writer, tenantID string, spec billingSheetQuery) error {
	queryCtx := ctx
	cancel := func() {}
	if m.a.Cfg != nil && m.a.Cfg.DBPool.QueryTimeout > 0 {
		queryCtx, cancel = context.WithTimeout(ctx, m.a.Cfg.DBPool.QueryTimeout)
	} else {
		queryCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
	}
	defer cancel()
	rows, err := m.a.DB.Admin.Query(queryCtx, spec.query, tenantID)
	if err != nil {
		return err
	}
	defer rows.Close()

	tmp, err := os.CreateTemp("", "flowcbt-billing-sheet-*.xlsx")
	if err != nil {
		return err
	}
	defer httpx.CleanupTempFile(tmp)
	workbook, stream, err := newBillingStreamWorkbook(spec.meta)
	if err != nil {
		return err
	}
	workbookClosed := false
	defer func() {
		if !workbookClosed {
			_ = workbook.Close()
		}
	}()
	rowNumber := 1
	for rows.Next() {
		values, err := spec.scan(rows)
		if err != nil {
			return err
		}
		rowNumber++
		cell, err := excelize.CoordinatesToCellName(1, rowNumber)
		if err != nil {
			return err
		}
		if err := stream.SetRow(cell, billingStreamRow(values)); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	cancel()
	if err := stream.Flush(); err != nil {
		return err
	}
	if err := workbook.Write(tmp); err != nil {
		return err
	}
	if err := workbook.Close(); err != nil {
		return err
	}
	workbookClosed = true
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	entry, err := destination.Create(spec.meta.Nama + ".xlsx")
	if err != nil {
		return err
	}
	_, err = io.Copy(entry, tmp)
	return err
}

// exportAll — GET /billing/export-all (owner): ZIP berisi tiga berkas.
func (m *Module) exportAll(w http.ResponseWriter, r *http.Request) {
	claims := ctxinfo.Claims(r.Context())
	if claims == nil || claims.TenantID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "UNAUTHORIZED", "Tidak terautentikasi"))
		return
	}
	sheets := []billingSheetQuery{
		{
			meta: sheetXLSX{Nama: "Siswa", Header: []string{"ID", "Nama", "NIS", "Username", "Jenis Kelamin", "Kelas", "Status"}},
			query: `SELECT s.id::text, s.name, COALESCE(s.nis, ''), COALESCE(s.username, ''),
			       s.gender, COALESCE(cl.name, ''), s.status
			FROM students s LEFT JOIN classes cl ON cl.id = s.class_id
			WHERE s.tenant_id = $1 AND s.merged_into_id IS NULL ORDER BY s.created_at`,
			scan: func(rows pgx.Rows) ([]string, error) {
				var id, nama, nis, username, gender, kelas, status string
				if err := rows.Scan(&id, &nama, &nis, &username, &gender, &kelas, &status); err != nil {
					return nil, err
				}
				return []string{id, nama, nis, username, gender, kelas, status}, nil
			},
		},
		{
			meta: sheetXLSX{Nama: "HasilUjian", Header: []string{"Ujian", "Peserta", "Percobaan", "Status", "Nilai", "NilaiAkhir"}},
			query: `SELECT e.name, a.name_snapshot, a.attempt_no, a.status,
			       COALESCE(a.score, 0), COALESCE(a.final_score, 0)
			FROM attempts a JOIN exams e ON e.id = a.exam_id
			WHERE a.tenant_id = $1 ORDER BY a.created_at DESC`,
			scan: func(rows pgx.Rows) ([]string, error) {
				var exam, peserta, status string
				var attemptNo int
				var score, final float64
				if err := rows.Scan(&exam, &peserta, &attemptNo, &status, &score, &final); err != nil {
					return nil, err
				}
				return []string{exam, peserta, strconv.Itoa(attemptNo), status, formatFloat(score), formatFloat(final)}, nil
			},
		},
		{
			meta: sheetXLSX{Nama: "Soal", Header: []string{"Kode Ujian", "Mapel", "Judul", "Status", "Versi"}},
			query: `SELECT qs.exam_code, qs.subject_name, qs.title, qs.status, qs.current_version
			FROM question_sets qs WHERE qs.tenant_id = $1 ORDER BY qs.exam_code`,
			scan: func(rows pgx.Rows) ([]string, error) {
				var kode, mapel, judul, status string
				var versi int
				if err := rows.Scan(&kode, &mapel, &judul, &status, &versi); err != nil {
					return nil, err
				}
				return []string{kode, mapel, judul, status, strconv.Itoa(versi)}, nil
			},
		},
	}

	// Seluruh ZIP dibuat di disk sebelum header dikirim. Error pada sheet kedua/
	// ketiga karena itu tidak menghasilkan download parsial yang tampak sukses.
	zipTmp, err := os.CreateTemp("", "flowcbt-billing-export-*.zip")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	defer httpx.CleanupTempFile(zipTmp)
	zipWriter := zip.NewWriter(zipTmp)
	zipClosed := false
	defer func() {
		if !zipClosed {
			_ = zipWriter.Close()
		}
	}()
	for _, sheet := range sheets {
		if err := m.appendBillingSheet(r.Context(), zipWriter, claims.TenantID, sheet); err != nil {
			httpx.Error(w, err)
			return
		}
	}
	if err := zipWriter.Close(); err != nil {
		httpx.Error(w, err)
		return
	}
	zipClosed = true
	if _, err := zipTmp.Seek(0, io.SeekStart); err != nil {
		httpx.Error(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="export-flowcbt-%s.zip"`, claims.TenantID))
	if stat, err := zipTmp.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, zipTmp)
}
