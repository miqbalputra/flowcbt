package integration

// Tes penegakan teacher_class_assignments (authz): guru hanya bisa mengakses
// kelas/siswa/ujian yang di-assign kepadanya; owner tidak dibatasi.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/authz"
	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/platform"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

const scopeTestSecret = "test-secret teacher-scope-0123456789abcdef"

// issueAccess menerbitkan access token uji untuk sub/role/tenant tertentu.
func issueAccess(t *testing.T, sub, role, tid string) string {
	t.Helper()
	iss := &auth.Issuer{Secret: []byte(scopeTestSecret), AccessTTL: 3600e9, RefreshTTL: 86400e9, Clock: platform.NewClock()}
	tok, err := iss.IssueAccess(sub, role, tid, "")
	if err != nil {
		t.Fatalf("issue access: %v", err)
	}
	return tok
}

// probeScope menjalankan authz.Middleware + probe handler, mengembalikan Scope hasil.
func probeScope(t *testing.T, db *platform.DB, token string) authz.Scope {
	t.Helper()
	httpx.SetJWTSecret(scopeTestSecret)
	r := chi.NewRouter()
	r.Use(httpx.AuthN())
	r.Use(authz.Middleware(db))
	r.Get("/probe", func(w http.ResponseWriter, r *http.Request) {
		sc := authz.From(r.Context())
		c := httpx.ClaimsFrom(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"restricted": sc.Restricted, "class_ids": sc.ClassIDs, "claims_tid": c.TenantID, "claims_role": c.Role, "claims_sub": c.Sub})
	})
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("probe status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Restricted bool     `json:"restricted"`
		ClassIDs   []string `json:"class_ids"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return authz.Scope{Restricted: out.Restricted, ClassIDs: out.ClassIDs}
}

func TestTeacherClassScope(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	tid := newTenant(t, db, uniq("TSC"))

	var ownerID, teacherID, classA, classB, stuA, stuB, examB string
	sysExec(t, db, `INSERT INTO users (tenant_id, role, name, email, password_hash, email_verified_at) VALUES ($1,'owner','Owner',('owner' || $2 || '@d.test'),'x',now())`, tid, tid)
	sysQueryRow(t, db, `SELECT id FROM users WHERE tenant_id=$1 AND role='owner'`, []any{tid}, &ownerID)
	sysExec(t, db, `INSERT INTO users (tenant_id, role, name, email, password_hash, email_verified_at) VALUES ($1,'teacher','Guru',('guru' || $2 || '@d.test'),'x',now())`, tid, tid)
	sysQueryRow(t, db, `SELECT id FROM users WHERE tenant_id=$1 AND role='teacher'`, []any{tid}, &teacherID)
	setupErr := db.WithTenantTx(ctx, tid, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO classes (tenant_id,name,academic_year) VALUES ($1,'Kelas A','2026/2027') RETURNING id`, tid).Scan(&classA); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO classes (tenant_id,name,academic_year) VALUES ($1,'Kelas B','2026/2027') RETURNING id`, tid).Scan(&classB); err != nil {
			return err
		}
		// guru hanya di-assign ke Kelas A
		if _, err := tx.Exec(ctx, `INSERT INTO teacher_class_assignments (tenant_id, user_id, class_id) VALUES ($1,$2,$3)`, tid, teacherID, classA); err != nil {
			return err
		}
		ph, _ := auth.HashPassword("password123")
		if err := tx.QueryRow(ctx, `INSERT INTO students (tenant_id, student_code, name, name_normalized, gender, class_id, username, password_hash) VALUES ($1,'S1','Siswa A','siswa a','L',$2,'sa','x') RETURNING id`, tid, classA).Scan(&stuA); err != nil {
			return err
		}
		_ = ph
		if err := tx.QueryRow(ctx, `INSERT INTO students (tenant_id, student_code, name, name_normalized, gender, class_id, username, password_hash) VALUES ($1,'S2','Siswa B','siswa b','P',$2,'sb','x') RETURNING id`, tid, classB).Scan(&stuB); err != nil {
			return err
		}
		// ujian milik Kelas B
		var qsID string
		if err := tx.QueryRow(ctx, `INSERT INTO question_sets (tenant_id, subject_name, title, exam_code, status, created_by) VALUES ($1,'MTK','Paket','KODE1','published',$2) RETURNING id`, tid, ownerID).Scan(&qsID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO exams (tenant_id, question_set_id, created_by, name, status) VALUES ($1,$2,$3,'Ujian B','draft') RETURNING id`, tid, qsID, ownerID).Scan(&examB); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO exam_assignments (tenant_id, exam_id, target_type, class_id) VALUES ($1,$2,'class',$3)`, tid, examB, classB)
		return err
	})
	if setupErr != nil {
		t.Fatalf("setup tx gagal: %v", setupErr)
	}

	// 1. Middleware: scope guru = restricted dengan hanya classA
	teacherTok := issueAccess(t, teacherID, "teacher", tid)
	sc := probeScope(t, db, teacherTok)
	if !sc.Restricted || len(sc.ClassIDs) != 1 || sc.ClassIDs[0] != classA {
		t.Fatalf("scope guru salah: %+v", sc)
	}
	// owner tidak dibatasi
	ownerTok := issueAccess(t, ownerID, "owner", tid)
	scOwner := probeScope(t, db, ownerTok)
	if scOwner.Restricted {
		t.Fatalf("scope owner harus tidak dibatasi: %+v", scOwner)
	}

	// 2. CanAccess* sebagai guru
	err := db.WithTenantTx(ctx, tid, func(tx pgx.Tx) error {
		if err := sc.CanAccessClass(ctx, classA); err != nil {
			t.Fatalf("guru harus bisa akses classA: %v", err)
		}
		if err := sc.CanAccessClass(ctx, classB); err == nil {
			t.Fatalf("guru TIDAK boleh akses classB")
		}
		if err := sc.CanAccessStudent(ctx, tx, stuA); err != nil {
			t.Fatalf("guru harus bisa akses siswa A: %v", err)
		}
		if err := sc.CanAccessStudent(ctx, tx, stuB); err == nil {
			t.Fatalf("guru TIDAK boleh akses siswa B (kelas B)")
		}
		if err := sc.CanAccessExam(ctx, tx, examB, teacherID); err == nil {
			t.Fatalf("guru TIDAK boleh akses ujian B")
		}
		if err := sc.RequireClassIDs([]string{classB}); err == nil {
			t.Fatalf("guru TIDAK boleh men-assign classB")
		}
		if err := sc.RequireClassIDs([]string{classA}); err != nil {
			t.Fatalf("guru boleh men-assign classA: %v", err)
		}
		// owner: semua diizinkan
		if err := scOwner.CanAccessStudent(ctx, tx, stuB); err != nil {
			t.Fatalf("owner harus bisa akses siswa B: %v", err)
		}
		if err := scOwner.CanAccessExam(ctx, tx, examB, ownerID); err != nil {
			t.Fatalf("owner harus bisa akses ujian B: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scope checks: %v", err)
	}
	t.Log("PASS: teacher scope — guru hanya bisa akses kelas/siswa/ujian yang di-assign; owner penuh")
}
