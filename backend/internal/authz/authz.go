package authz

import (
	"context"
	"fmt"
	"net/http"

	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/platform"

	"github.com/jackc/pgx/v5"
)

// Scope adalah batasan kelas untuk actor pada satu request:
//   - owner (Restricted=false): akses penuh ke seluruh tenant.
//   - teacher (Restricted=true): hanya kelas pada ClassIDs (teacher_class_assignments).
//     ClassIDs kosong berarti guru belum di-assign kelas apa pun → tidak ada akses.
type Scope struct {
	Restricted bool
	ClassIDs   []string
	Err        error // error pembacaan assignment (jika ada) — untuk debugging/observability
}

type ctxKey string

const ctxScope ctxKey = "authz_scope"

// Middleware mengisi Scope ke context. Pasang SETELAH AuthN (butuh claims),
// dan efektif untuk role teacher; role lain tidak dibatasi.
func Middleware(db *platform.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sc := Scope{}
			if c := httpx.ClaimsFrom(r.Context()); c != nil && c.Role == "teacher" && c.TenantID != "" {
				var ids []string
				var qerr error
				qerr = db.WithTenantTx(r.Context(), c.TenantID, func(tx pgx.Tx) error {
					rws, err := tx.Query(r.Context(),
						`SELECT class_id::text FROM teacher_class_assignments WHERE tenant_id=$1 AND user_id=$2`,
						c.TenantID, c.Sub)
					if err != nil {
						return err
					}
					defer rws.Close()
					for rws.Next() {
						var id string
						if err := rws.Scan(&id); err != nil {
							return err
						}
						ids = append(ids, id)
					}
					return rws.Err()
				})
				sc = Scope{Restricted: true, ClassIDs: ids, Err: qerr}
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxScope, sc)))
		})
	}
}

// From membaca Scope dari context (default: tidak dibatasi — aman untuk jalur non-tenant).
func From(ctx context.Context) Scope {
	if s, ok := ctx.Value(ctxScope).(Scope); ok {
		return s
	}
	return Scope{}
}

// ClassFilter menambahkan klausa ` AND <col> = ANY($n)` pada query bila scope dibatasi.
// Dipakai untuk list: guru hanya melihat baris pada kelasnya.
func (s Scope) ClassFilter(col string, args []any) (string, []any) {
	if !s.Restricted {
		return "", args
	}
	return fmt.Sprintf(" AND %s = ANY($%d)", col, len(args)+1), append(args, s.ClassIDs)
}

// ExamFilter mengembalikan klausa WHERE agar guru hanya melihat ujian yang
// ter-assign ke salah satu kelasnya ATAU yang dibuatnya sendiri.
func (s Scope) ExamFilter(alias string, args []any, actorID string) (string, []any) {
	if !s.Restricted {
		return "", args
	}
	n := len(args) + 1
	m := len(args) + 2
	return fmt.Sprintf(
		" AND (EXISTS (SELECT 1 FROM exam_assignments ea WHERE ea.exam_id=%s.id AND ea.target_type='class' AND ea.class_id = ANY($%d)) OR %s.created_by = $%d)",
		alias, n, alias, m), append(args, s.ClassIDs, actorID)
}

// CanAccessClass: 403 bila teacher mengakses kelas di luar assignment-nya.
func (s Scope) CanAccessClass(ctx context.Context, classID string) error {
	if !s.Restricted {
		return nil
	}
	for _, id := range s.ClassIDs {
		if id == classID {
			return nil
		}
	}
	return httpx.Forbidden("kelas ini berada di luar wewenang Anda")
}

// CanAccessStudent: siswa harus terikat pada kelas yang di-assign (siswa tanpa kelas
// hanya bisa diakses owner).
func (s Scope) CanAccessStudent(ctx context.Context, q platform.Queryer, studentID string) error {
	if !s.Restricted {
		return nil
	}
	var classID *string
	if err := q.QueryRow(ctx, `SELECT class_id::text FROM students WHERE id=$1`, studentID).Scan(&classID); err != nil {
		return httpx.NotFound("siswa tidak ditemukan")
	}
	if classID == nil {
		return httpx.Forbidden("siswa tanpa kelas hanya bisa diakses owner")
	}
	return s.CanAccessClass(ctx, *classID)
}

// CanAccessExam: ujian harus ter-assign ke kelas guru ATAU dibuat oleh guru tersebut.
func (s Scope) CanAccessExam(ctx context.Context, q platform.Queryer, examID, actorID string) error {
	if !s.Restricted {
		return nil
	}
	var ok bool
	err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM exam_assignments ea WHERE ea.exam_id=$1 AND ea.target_type='class' AND ea.class_id = ANY($2))
		    OR EXISTS (SELECT 1 FROM exams e WHERE e.id=$1 AND e.created_by=$3)`,
		examID, s.ClassIDs, actorID).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Forbidden("ujian ini berada di luar wewenang Anda")
	}
	return nil
}

// CanAccessAttempt: attempt diizinkan bila ujiannya bisa diakses guru.
func (s Scope) CanAccessAttempt(ctx context.Context, q platform.Queryer, attemptID, actorID string) error {
	if !s.Restricted {
		return nil
	}
	var ok bool
	err := q.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM attempts a JOIN exams e ON e.id = a.exam_id
		   WHERE a.id=$1
		     AND (e.created_by=$2 OR EXISTS (
		        SELECT 1 FROM exam_assignments ea
		        WHERE ea.exam_id=e.id AND ea.target_type='class' AND ea.class_id = ANY($3))))`,
		attemptID, actorID, s.ClassIDs).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Forbidden("attempt ini berada di luar wewenang Anda")
	}
	return nil
}

// RequireClassIDs: semua classID yang diminta harus masuk dalam scope guru
// (dipakai mis. saat set assignments ujian).
func (s Scope) RequireClassIDs(classIDs []string) error {
	if !s.Restricted {
		return nil
	}
	allowed := map[string]bool{}
	for _, id := range s.ClassIDs {
		allowed[id] = true
	}
	for _, id := range classIDs {
		if !allowed[id] {
			return httpx.Forbidden("ada kelas pada penugasan yang berada di luar wewenang Anda")
		}
	}
	return nil
}
