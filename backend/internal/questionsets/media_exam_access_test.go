package questionsets

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"flowcbt/backend/internal/examaccess"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

const (
	mediaTestTenantID  = "55555555-5555-4555-8555-555555555555"
	mediaTestStudentID = "22222222-2222-4222-8222-222222222222"
	mediaTestRel       = mediaTestTenantID + "/object.png"
)

type mediaAccessFakeTx struct {
	pgx.Tx
	queryRow func(sql string, args ...any) pgx.Row
}

func (tx *mediaAccessFakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if tx.queryRow != nil {
		return tx.queryRow(sql, args...)
	}
	return mediaAccessFakeRow{}
}

type mediaAccessFakeRow struct {
	scan func(dest ...any) error
}

func (r mediaAccessFakeRow) Scan(dest ...any) error {
	if r.scan != nil {
		return r.scan(dest...)
	}
	return pgx.ErrNoRows
}

func mediaAccessAPIError(t *testing.T, err error) *httpx.APIError {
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

func TestMediaStudentAccessUsesSharedGrantBeforeOpenOrOwnAttempt(t *testing.T) {
	normalizedQuery := strings.Join(strings.Fields(strings.ToUpper(mediaStudentAccessSQL)), " ")
	normalizedGrant := strings.Join(strings.Fields(strings.ToUpper(examaccess.StudentExamGrantSQL)), " ")
	grantAt := strings.Index(normalizedQuery, normalizedGrant)
	if grantAt < 0 {
		t.Fatal("media tidak memakai examaccess.StudentExamGrantSQL")
	}
	openAt := strings.Index(normalizedQuery, "NOW() >= E.OPEN_AT")
	ownAttemptAt := strings.Index(normalizedQuery, "OR EXISTS (SELECT 1 FROM ATTEMPTS A WHERE A.EXAM_ID=E.ID AND A.STUDENT_ID=$1)")
	if openAt < 0 || ownAttemptAt < 0 || !(grantAt < openAt && grantAt < ownAttemptAt) {
		t.Fatalf("grant harus mendahului cabang open/own-attempt: grant=%d open=%d own=%d", grantAt, openAt, ownAttemptAt)
	}
	for _, wanted := range []string{
		"E.TENANT_ID=$4", "MD.TENANT_ID=$4 AND MD.PATH=$5", "STRPOS(Q.BODY, $6)",
		"ME.ID=$1 AND ME.STATUS='ACTIVE' AND ME.IS_GUEST=$3",
	} {
		if !strings.Contains(normalizedQuery, wanted) {
			t.Errorf("scope parameter media berubah: %q", wanted)
		}
	}
}

func TestAuthorizeStudentMediaLoadsActiveSIDAndScopesObject(t *testing.T) {
	queries := 0
	tx := &mediaAccessFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
		queries++
		switch queries {
		case 1:
			if !strings.Contains(strings.ToUpper(sql), "FROM STUDENTS") || !strings.Contains(strings.ToUpper(sql), "STATUS='ACTIVE'") ||
				len(args) != 1 || args[0] != mediaTestStudentID {
				t.Errorf("student media tidak di-scope SID aktif: %s %#v", sql, args)
			}
			return mediaAccessFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*bool)) = true
				*(dest[1].(**string)) = nil
				return nil
			}}
		case 2:
			if sql != mediaStudentAccessSQL || len(args) != 6 ||
				args[0] != mediaTestStudentID || args[1] != nil || args[2] != true ||
				args[3] != mediaTestTenantID || args[4] != mediaTestRel || args[5] != "/api/v1/media/"+mediaTestRel {
				t.Errorf("argumen object/grant salah: %#v", args)
			}
			return mediaAccessFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = "image/png"
				*(dest[1].(*int64)) = 12
				*(dest[2].(*bool)) = true
				return nil
			}}
		default:
			t.Errorf("query tambahan: %s", sql)
			return mediaAccessFakeRow{}
		}
	}}
	contentType, size, err := authorizeStudentMedia(context.Background(), tx, mediaTestTenantID, mediaTestRel, mediaTestStudentID)
	if err != nil || contentType != "image/png" || size != 12 || queries != 2 {
		t.Fatalf("authorize=%q/%d/%v queries=%d", contentType, size, err, queries)
	}
}

func TestAuthorizeStudentMediaRejectsInactiveUnrelatedAndMissingObject(t *testing.T) {
	t.Run("student tidak aktif", func(t *testing.T) {
		queries := 0
		tx := &mediaAccessFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
			queries++
			return mediaAccessFakeRow{scan: func(dest ...any) error { return pgx.ErrNoRows }}
		}}
		_, _, err := authorizeStudentMedia(context.Background(), tx, mediaTestTenantID, mediaTestRel, mediaTestStudentID)
		if apiErr := mediaAccessAPIError(t, err); apiErr.Status != http.StatusForbidden || queries != 1 {
			t.Fatalf("inactive error=%+v queries=%d", apiErr, queries)
		}
	})

	for _, tc := range []struct {
		name       string
		allowed    bool
		noMediaRow bool
		wantStatus int
	}{
		{name: "path media tidak terkait exam", allowed: false, wantStatus: http.StatusForbidden},
		{name: "object tidak ada", noMediaRow: true, wantStatus: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queries := 0
			tx := &mediaAccessFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
				queries++
				if queries == 1 {
					return mediaAccessFakeRow{scan: func(dest ...any) error {
						*(dest[0].(*bool)) = false
						*(dest[1].(**string)) = nil
						return nil
					}}
				}
				if tc.noMediaRow {
					return mediaAccessFakeRow{scan: func(dest ...any) error { return pgx.ErrNoRows }}
				}
				return mediaAccessFakeRow{scan: func(dest ...any) error {
					*(dest[0].(*string)) = "image/png"
					*(dest[1].(*int64)) = 12
					*(dest[2].(*bool)) = tc.allowed
					return nil
				}}
			}}
			_, _, err := authorizeStudentMedia(context.Background(), tx, mediaTestTenantID, mediaTestRel, mediaTestStudentID)
			if apiErr := mediaAccessAPIError(t, err); apiErr.Status != tc.wantStatus {
				t.Fatalf("error=%+v, want status %d", apiErr, tc.wantStatus)
			}
		})
	}
}
