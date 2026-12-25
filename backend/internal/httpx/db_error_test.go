package httpx

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestErrorMapsDatabaseConstraintViolationsToClientErrors(t *testing.T) {
	cases := []struct {
		name       string
		code       string
		wantStatus int
		wantCode   string
	}{
		{name: "unique", code: "23505", wantStatus: http.StatusConflict, wantCode: "CONFLICT"},
		{name: "check", code: "23514", wantStatus: http.StatusBadRequest, wantCode: "VALIDATION"},
		{name: "invalid input", code: "22P02", wantStatus: http.StatusBadRequest, wantCode: "VALIDATION"},
		{name: "not null", code: "23502", wantStatus: http.StatusBadRequest, wantCode: "VALIDATION"},
		{name: "foreign key", code: "23503", wantStatus: http.StatusBadRequest, wantCode: "VALIDATION"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			err := fmt.Errorf("query gagal: %w", &pgconn.PgError{Code: tc.code, Message: "detail internal"})
			Error(rr, err)

			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, ingin %d; body=%s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			body := rr.Body.String()
			if !strings.Contains(body, `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("kode error tidak sesuai: %s", body)
			}
			if strings.Contains(body, "detail internal") || strings.Contains(body, "query gagal") {
				t.Fatalf("detail database bocor ke klien: %s", body)
			}
		})
	}
}

func TestErrorUnknownDatabaseFailureRemainsInternal(t *testing.T) {
	rr := httptest.NewRecorder()
	Error(rr, &pgconn.PgError{Code: "08006", Message: "connection failure"})
	if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), `"code":"INTERNAL"`) {
		t.Fatalf("error non-constraint harus tetap 500 INTERNAL: %d %s", rr.Code, rr.Body.String())
	}
}

func TestErrorPreservesExplicitAppError(t *testing.T) {
	rr := httptest.NewRecorder()
	want := NewErr(http.StatusForbidden, "TENANT_READ_ONLY", "Tenant dalam mode baca-saja")
	Error(rr, errors.Join(want, &pgconn.PgError{Code: "23505"}))
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "TENANT_READ_ONLY") {
		t.Fatalf("AppError eksplisit harus diutamakan: %d %s", rr.Code, rr.Body.String())
	}
}
