package students

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

const (
	studentBatchChunkSize = 50
	studentBatchMaxIDs    = 500
)

type studentBatchReq struct {
	IDs     []string `json:"ids"`
	ClassID string   `json:"class_id,omitempty"`
}

type studentBatchItemResult struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	OK     bool   `json:"ok"`
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

func dedupeStudentIDs(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, value := range raw {
		id := strings.ToLower(strings.TrimSpace(value))
		if id == "" {
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func batchAPIError(err error) (string, string) {
	var apiErr *httpx.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code, apiErr.Message
	}
	return "INTERNAL", "Siswa gagal diproses"
}

type studentBatchAction string

const (
	batchMoveClass  studentBatchAction = "move_class"
	batchDeactivate studentBatchAction = "deactivate"
)

func (m *Module) decodeStudentBatch(w http.ResponseWriter, r *http.Request) (studentBatchReq, []string, bool) {
	var req studentBatchReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return req, nil, false
	}
	ids := dedupeStudentIDs(req.IDs)
	if len(ids) == 0 {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "Pilih minimal satu siswa"))
		return req, nil, false
	}
	if len(ids) > studentBatchMaxIDs {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", fmt.Sprintf("Maksimal %d siswa per permintaan", studentBatchMaxIDs)))
		return req, nil, false
	}
	req.ClassID = strings.TrimSpace(req.ClassID)
	return req, ids, true
}

func (m *Module) processStudentBatch(
	ctx context.Context,
	tenantID, actorID string,
	action studentBatchAction,
	ids []string,
	classID string,
	idempotencyKey string,
) ([]studentBatchItemResult, error) {
	results := make([]studentBatchItemResult, 0, len(ids))
	for start := 0; start < len(ids); start += studentBatchChunkSize {
		end := start + studentBatchChunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		chunkResults := make([]studentBatchItemResult, len(chunk))
		err := m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			// Guard final: tenant aktif (bukan read_only), aktor aktif, kelas terbatas.
			authorization, err := lockStudentWriteAuthorization(ctx, tx, tenantID, actorID)
			if err != nil {
				return err
			}
			for index, id := range chunk {
				item := studentBatchItemResult{ID: id, Status: "failed"}
				if !isUUID(id) {
					item.Code = "VALIDATION"
					item.Error = "ID siswa tidak valid"
					chunkResults[index] = item
					continue
				}
				savepoint := fmt.Sprintf("student_batch_%d", index)
				if _, err := tx.Exec(ctx, "SAVEPOINT "+savepoint); err != nil {
					return err
				}
				var itemErr error
				switch action {
				case batchMoveClass:
					itemErr = m.batchMoveOne(ctx, tx, tenantID, actorID, id, classID, authorization, idempotencyKey, &item)
				case batchDeactivate:
					itemErr = m.batchDeactivateOne(ctx, tx, tenantID, actorID, id, authorization, idempotencyKey, &item)
				default:
					itemErr = httpx.NewErr(400, "VALIDATION", "Aksi batch tidak dikenal")
				}
				if itemErr != nil {
					_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+savepoint)
					_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT "+savepoint)
					code, message := batchAPIError(itemErr)
					item.OK = false
					item.Status = "failed"
					item.Code = code
					item.Error = message
				} else {
					_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT "+savepoint)
				}
				chunkResults[index] = item
			}
			return nil
		})
		if err != nil {
			// Chunk gagal atomik (mis. tenant read_only atau gangguan DB): chunk ini
			// tidak tersimpan; chunk sebelumnya yang sudah commit tetap utuh.
			var apiErr *httpx.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
				return nil, err
			}
			code, message := batchAPIError(err)
			for index, id := range chunk {
				chunkResults[index] = studentBatchItemResult{
					ID: id, OK: false, Status: "failed", Code: code, Error: message,
				}
			}
		}
		results = append(results, chunkResults...)
	}
	return results, nil
}

func (m *Module) batchMoveOne(
	ctx context.Context,
	tx pgx.Tx,
	tenantID, actorID, id, newClassID string,
	authorization studentWriteAuthorization,
	idempotencyKey string,
	item *studentBatchItemResult,
) error {
	var currentClass, name string
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(class_id::text,''), name FROM students
		WHERE id=$1 AND status='active' AND is_guest=false AND merged_into_id IS NULL
		FOR UPDATE`, id).Scan(&currentClass, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Siswa tidak ditemukan atau tidak aktif")
	}
	if err != nil {
		return err
	}
	if err := authorization.access.require(currentClass); err != nil {
		return err
	}
	item.Name = name
	if currentClass == newClassID {
		item.OK = true
		item.Status = "unchanged"
		return nil
	}
	if currentClass != "" {
		if _, err := tx.Exec(ctx,
			`UPDATE student_class_history SET to_date=now() WHERE student_id=$1 AND to_date IS NULL`, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO student_class_history(tenant_id, student_id, class_id) VALUES ($1,$2,$3)`,
		tenantID, id, newClassID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE students SET class_id=$2 WHERE id=$1`, id, newClassID); err != nil {
		return err
	}
	meta := map[string]any{
		"class_id": newClassID, "from_class_id": currentClass,
		"batch": true, "idempotency_key": idempotencyKey,
	}
	if err := auditTx(ctx, tx, tenantID, actorID, "student.batch_move_class", "student", id, meta); err != nil {
		return err
	}
	item.OK = true
	item.Status = "moved"
	return nil
}

func (m *Module) batchDeactivateOne(
	ctx context.Context,
	tx pgx.Tx,
	tenantID, actorID, id string,
	authorization studentWriteAuthorization,
	idempotencyKey string,
	item *studentBatchItemResult,
) error {
	var status, currentClass, name string
	err := tx.QueryRow(ctx, `
		SELECT status, COALESCE(class_id::text,''), name FROM students
		WHERE id=$1 AND is_guest=false AND merged_into_id IS NULL
		FOR UPDATE`, id).Scan(&status, &currentClass, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NewErr(http.StatusNotFound, "NOT_FOUND", "Siswa tidak ditemukan")
	}
	if err != nil {
		return err
	}
	if err := authorization.access.require(currentClass); err != nil {
		return err
	}
	item.Name = name
	if status == "inactive" {
		item.OK = true
		item.Status = "already_inactive"
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE students SET status='inactive' WHERE id=$1`, id); err != nil {
		return err
	}
	meta := map[string]any{"batch": true, "idempotency_key": idempotencyKey}
	if err := auditTx(ctx, tx, tenantID, actorID, "student.batch_deactivate", "student", id, meta); err != nil {
		return err
	}
	item.OK = true
	item.Status = "deactivated"
	return nil
}

func (m *Module) batchResponse(w http.ResponseWriter, action studentBatchAction, ids []string, results []studentBatchItemResult) {
	success, unchanged, failed := 0, 0, 0
	for _, item := range results {
		switch {
		case !item.OK:
			failed++
		case item.Status == "unchanged" || item.Status == "already_inactive":
			success++
			unchanged++
		default:
			success++
		}
	}
	httpx.OK(w, map[string]any{"data": map[string]any{
		"action": string(action), "total": len(ids),
		"success": success, "unchanged": unchanged, "failed": failed,
		"results": results,
	}})
}

// POST /students/batch/move-class — satu permintaan untuk banyak siswa.
func (m *Module) batchMoveClass(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	req, ids, ok := m.decodeStudentBatch(w, r)
	if !ok {
		return
	}
	if !isUUID(req.ClassID) {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "class_id tidak valid"))
		return
	}
	if err := m.requireWritable(ctx, tenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if err := access.require(req.ClassID); err != nil {
		httpx.Error(w, err)
		return
	}
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var found bool
		err := tx.QueryRow(ctx, `SELECT true FROM classes WHERE id=$1 AND archived=false`, req.ClassID).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.NewErr(400, "VALIDATION", "Kelas tujuan tidak ditemukan")
		}
		return err
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	results, err := m.processStudentBatch(ctx, tenantID, actorID, batchMoveClass, ids, req.ClassID,
		strings.TrimSpace(r.Header.Get("Idempotency-Key")))
	if err != nil {
		httpx.Error(w, err)
		return
	}
	m.batchResponse(w, batchMoveClass, ids, results)
}

// POST /students/batch/deactivate — nonaktifkan banyak siswa dalam satu permintaan.
func (m *Module) batchDeactivate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	_, ids, ok := m.decodeStudentBatch(w, r)
	if !ok {
		return
	}
	if err := m.requireWritable(ctx, tenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	results, err := m.processStudentBatch(ctx, tenantID, actorID, batchDeactivate, ids, "",
		strings.TrimSpace(r.Header.Get("Idempotency-Key")))
	if err != nil {
		httpx.Error(w, err)
		return
	}
	m.batchResponse(w, batchDeactivate, ids, results)
}
