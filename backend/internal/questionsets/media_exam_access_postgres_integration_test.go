//go:build postgresql_integration

package questionsets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"flowcbt/backend/internal/examaccess"
	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
)

const (
	pgMediaTenantID    = "55555555-5555-4555-8555-555555555555"
	pgMediaStudentID   = "22222222-2222-4222-8222-222222222222"
	pgMediaOtherSID    = "33333333-3333-4333-8333-333333333333"
	pgMediaClassID     = "88888888-8888-4888-8888-888888888888"
	pgMediaOtherClass  = "99999999-9999-4999-8999-999999999999"
	pgMediaExamID      = "77777777-7777-4777-8777-777777777777"
	pgMediaOtherExamID = "66666666-6666-4666-8666-666666666666"
	pgMediaSetID       = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	pgMediaVersionID   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	pgMediaOtherSetID  = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	pgMediaOtherVerID  = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

func pgMediaMustExec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("SQL setup gagal: %v\nSQL: %s", err, sql)
	}
}

func pgMediaCreateSchema(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	schema := fmt.Sprintf("flowcbt_media_access_%d", time.Now().UnixNano())
	pgMediaMustExec(t, conn, `CREATE SCHEMA `+schema)
	pgMediaMustExec(t, conn, `SET search_path TO `+schema)
	for _, sql := range []string{
		`CREATE TABLE students (
			id UUID PRIMARY KEY, is_guest BOOLEAN NOT NULL, class_id UUID, status TEXT NOT NULL)`,
		`CREATE TABLE exams (
			id UUID PRIMARY KEY, tenant_id UUID NOT NULL, status TEXT NOT NULL,
			login_mode TEXT NOT NULL, open_at TIMESTAMPTZ NOT NULL, close_at TIMESTAMPTZ NOT NULL,
			question_set_id UUID, question_set_version_id UUID)`,
		`CREATE TABLE exam_participants (exam_id UUID NOT NULL, student_id UUID NOT NULL)`,
		`CREATE TABLE exam_assignments (
			exam_id UUID NOT NULL, target_type TEXT NOT NULL, class_id UUID, student_id UUID)`,
		`CREATE TABLE attempts (exam_id UUID NOT NULL, student_id UUID NOT NULL)`,
		`CREATE TABLE questions (
			tenant_id UUID NOT NULL, question_set_id UUID, set_version_id UUID,
			body TEXT NOT NULL, options JSONB NOT NULL DEFAULT '[]'::jsonb)`,
		`CREATE TABLE stimuli (
			tenant_id UUID NOT NULL, question_set_id UUID,
			content TEXT NOT NULL, media JSONB NOT NULL DEFAULT '[]'::jsonb)`,
		`CREATE TABLE media (
			tenant_id UUID NOT NULL, path TEXT NOT NULL, content_type TEXT NOT NULL, size BIGINT NOT NULL)`,
	} {
		pgMediaMustExec(t, conn, sql)
	}
	return schema
}

func pgMediaAPIError(t *testing.T, err error) *httpx.APIError {
	t.Helper()
	if err == nil {
		t.Fatal("expected API error, got nil")
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %T: %v", err, err)
	}
	return apiErr
}

func TestPostgreSQLMediaStudentAccessSharedGate(t *testing.T) {
	dsn := os.Getenv("FLOWCBT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("FLOWCBT_TEST_POSTGRES_DSN tidak diset")
	}
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	defer conn.Close(context.Background())
	schema := pgMediaCreateSchema(t, conn)
	defer func() {
		_, _ = conn.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
	}()

	for _, tc := range []struct {
		name                 string
		isGuest              bool
		loginMode            string
		participant          bool
		otherExamParticipant bool
		assignment           string
		ownAttempt           bool
		closed               bool
		nilClass             bool
		unlinked             bool
		wantGateCode         string
		wantMediaAllowed     bool
	}{
		{
			name: "guest enrolled A tidak membaca open unrestricted B", isGuest: true,
			otherExamParticipant: true, wantGateCode: "NOT_ASSIGNED",
		},
		{
			name: "guest unrestricted dengan participant dan class NULL", isGuest: true,
			participant: true, nilClass: true, wantMediaAllowed: true,
		},
		{
			name: "guest own attempt tanpa participant tetap ditolak", isGuest: true,
			ownAttempt: true, closed: true, wantGateCode: "NOT_ASSIGNED",
		},
		{
			name: "guest own attempt dengan participant tetap bekerja", isGuest: true,
			participant: true, ownAttempt: true, closed: true, wantMediaAllowed: true,
		},
		{
			name: "guest restricted class bukan direct assignment", isGuest: true,
			participant: true, assignment: "class", wantGateCode: "ACCOUNT_LOGIN_REQUIRED",
		},
		{
			name: "guest restricted direct assignment", isGuest: true,
			participant: true, assignment: "direct", wantMediaAllowed: true,
		},
		{
			name: "guest direct tanpa participant tetap ditolak", isGuest: true,
			assignment: "direct", wantGateCode: "NOT_ASSIGNED",
		},
		{
			name: "guest direct own attempt tanpa participant tetap ditolak", isGuest: true,
			assignment: "direct", ownAttempt: true, closed: true, wantGateCode: "NOT_ASSIGNED",
		},
		{
			name: "account unrestricted tanpa participant dan class NULL", nilClass: true, wantMediaAllowed: true,
		},
		{
			name: "account restricted class", assignment: "class", wantMediaAllowed: true,
		},
		{
			name: "account restricted direct", assignment: "direct", wantMediaAllowed: true,
		},
		{
			name: "account restricted tanpa assignment cocok", assignment: "other", wantGateCode: "NOT_ASSIGNED",
		},
		{
			name: "account own attempt unrestricted tanpa participant", ownAttempt: true, closed: true, wantMediaAllowed: true,
		},
		{
			name: "path media tidak terkait tetap ditolak meski gate exam lolos", isGuest: true,
			participant: true, unlinked: true,
		},
		{
			name: "jadwal tertutup tanpa own attempt tetap ditolak", isGuest: true,
			participant: true, closed: true,
		},
		{
			name: "mode account menolak guest sebelum grant", isGuest: true, loginMode: "account",
			participant: true, wantGateCode: "FORBIDDEN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pgMediaMustExec(t, conn, `TRUNCATE media, questions, stimuli, attempts, exam_assignments, exam_participants, exams, students`)
			loginMode := tc.loginMode
			if loginMode == "" {
				loginMode = "both"
			}
			classID := pgMediaClassID
			var studentClassID *string
			var classValue any = classID
			if tc.nilClass {
				classValue = nil
			} else {
				studentClassID = &classID
			}
			pgMediaMustExec(t, conn, `
				INSERT INTO students(id,is_guest,class_id,status) VALUES ($1,$2,$3,'active')`,
				pgMediaStudentID, tc.isGuest, classValue)
			openAt := time.Now().Add(-time.Hour)
			closeAt := time.Now().Add(time.Hour)
			if tc.closed {
				openAt = time.Now().Add(-2 * time.Hour)
				closeAt = time.Now().Add(-time.Hour)
			}
			pgMediaMustExec(t, conn, `
				INSERT INTO exams(id,tenant_id,status,login_mode,open_at,close_at,question_set_id,question_set_version_id)
				VALUES ($1,$2,'published',$3,$4,$5,$6,$7)`,
				pgMediaExamID, pgMediaTenantID, loginMode, openAt, closeAt, pgMediaSetID, pgMediaVersionID)
			if tc.otherExamParticipant {
				pgMediaMustExec(t, conn, `
					INSERT INTO exams(id,tenant_id,status,login_mode,open_at,close_at,question_set_id,question_set_version_id)
					VALUES ($1,$2,'published','both',now()-interval '1 hour',now()+interval '1 hour',$3,$4)`,
					pgMediaOtherExamID, pgMediaTenantID, pgMediaOtherSetID, pgMediaOtherVerID)
				pgMediaMustExec(t, conn, `
					INSERT INTO exam_participants(exam_id,student_id) VALUES ($1,$2)`,
					pgMediaOtherExamID, pgMediaStudentID)
			}
			if tc.participant {
				pgMediaMustExec(t, conn, `
					INSERT INTO exam_participants(exam_id,student_id) VALUES ($1,$2)`,
					pgMediaExamID, pgMediaStudentID)
			}
			switch tc.assignment {
			case "class":
				pgMediaMustExec(t, conn, `
					INSERT INTO exam_assignments(exam_id,target_type,class_id) VALUES ($1,'class',$2)`,
					pgMediaExamID, classID)
			case "direct":
				pgMediaMustExec(t, conn, `
					INSERT INTO exam_assignments(exam_id,target_type,student_id) VALUES ($1,'student',$2)`,
					pgMediaExamID, pgMediaStudentID)
			case "other":
				pgMediaMustExec(t, conn, `
					INSERT INTO exam_assignments(exam_id,target_type,class_id) VALUES ($1,'class',$2)`,
					pgMediaExamID, pgMediaOtherClass)
			}
			if tc.ownAttempt {
				pgMediaMustExec(t, conn, `
					INSERT INTO attempts(exam_id,student_id) VALUES ($1,$2)`, pgMediaExamID, pgMediaStudentID)
			}

			rel := pgMediaTenantID + "/object.png"
			mediaURL := "/api/v1/media/" + rel
			pgMediaMustExec(t, conn, `
				INSERT INTO media(tenant_id,path,content_type,size) VALUES ($1,$2,'image/png',12)`,
				pgMediaTenantID, rel)
			body := "tanpa media terkait"
			if !tc.unlinked {
				body = `<img src="` + mediaURL + `">`
			}
			pgMediaMustExec(t, conn, `
				INSERT INTO questions(tenant_id,question_set_id,set_version_id,body)
				VALUES ($1,$2,$3,$4)`, pgMediaTenantID, pgMediaSetID, pgMediaVersionID, body)

			tx, err := conn.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			student := examaccess.Student{ID: pgMediaStudentID, ClassID: studentClassID, IsGuest: tc.isGuest}
			gateErr := examaccess.EnsureStudentExam(context.Background(), tx,
				examaccess.Exam{ID: pgMediaExamID, LoginMode: loginMode}, student)
			if tc.wantGateCode == "" {
				if gateErr != nil {
					t.Fatalf("shared gate menolak kasus sah: %v", gateErr)
				}
			} else if apiErr := pgMediaAPIError(t, gateErr); apiErr.Code != tc.wantGateCode {
				t.Fatalf("shared gate error=%+v, want %s", apiErr, tc.wantGateCode)
			}

			_, _, mediaErr := authorizeStudentMedia(context.Background(), tx, pgMediaTenantID, rel, pgMediaStudentID)
			if tc.wantMediaAllowed {
				if mediaErr != nil {
					t.Fatalf("media sah ditolak: %v (gate=%v)", mediaErr, gateErr)
				}
			} else if apiErr := pgMediaAPIError(t, mediaErr); apiErr.Status != http.StatusForbidden {
				t.Fatalf("media error=%+v, want 403 (gate=%v)", apiErr, gateErr)
			}
		})
	}
}
