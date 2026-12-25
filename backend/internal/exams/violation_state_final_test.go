package exams

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestFinalCheatingStatusTransitionsArePersistentAndTerminal(t *testing.T) {
	ac := AntiCheat{FlagThreshold: 3}
	for _, tc := range []struct {
		current string
		total   int
		want    string
	}{
		{current: "none", total: 0, want: "none"},
		{current: "none", total: 1, want: "warned"},
		{current: "warned", total: 2, want: "warned"},
		{current: "warned", total: 3, want: "flagged"},
		{current: "none", total: 3, want: "flagged"},
		{current: "flagged", total: 1, want: "flagged"}, // tidak demote otomatis
		{current: "disqualified", total: 99, want: "disqualified"},
	} {
		if got := cheatingStatusForTotal(tc.current, tc.total, ac); got != tc.want {
			t.Errorf("current=%s total=%d: got %s, want %s", tc.current, tc.total, got, tc.want)
		}
	}
}

func finalViolationTx(t *testing.T, total *int, status string, deadline *time.Time) *followupFakeTx {
	t.Helper()
	tx := &followupFakeTx{}
	tx.queryRow = func(sql string, args ...any) pgx.Row {
		switch {
		case strings.Contains(sql, "SELECT status, deadline_at FROM attempts"):
			return followupFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*string)) = status
				*(dest[1].(**time.Time)) = deadline
				return nil
			}}
		case strings.Contains(sql, "COUNT(1) FROM attempt_violations"):
			return followupFakeRow{scan: func(dest ...any) error {
				*(dest[0].(*int)) = *total
				return nil
			}}
		default:
			t.Errorf("query violation tak terduga: %s", sql)
			return followupFakeRow{}
		}
	}
	return tx
}

func TestFinalViolationCorePersistsStatusAndPenaltyTogether(t *testing.T) {
	deadline := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	a := &attemptRecord{
		ID: followupAttemptID, Status: "in_progress", DeadlineAt: &deadline,
		CheatingStatus: "none", PenaltyPoints: 0,
	}
	e := &examRecord{AntiCheatJSON: `{"enabled":true,"flag_threshold":2,"penalty_points":5,"max_penalty":8,"auto_submit":false}`}
	total := 1
	tx := finalViolationTx(t, &total, a.Status, a.DeadlineAt)

	first, err := violationCore(context.Background(), tx, followupTenantID, a, e, violationReq{ClientEventID: "viol-1", Type: "tab_hidden"})
	if err != nil {
		t.Fatal(err)
	}
	if a.CheatingStatus != "warned" || a.PenaltyPoints != 5 || first.CheatingStatus != "warned" || first.TotalPenalty != 5 || first.Violations != 1 || first.WarnLeft != 1 {
		t.Fatalf("none→warned/penalti pertama tidak dipersist: attempt=%+v resp=%+v", a, first)
	}
	if len(tx.execs) != 4 || !strings.Contains(tx.execs[2].sql, "UPDATE attempts SET penalty_points") ||
		!strings.Contains(tx.execs[3].sql, "UPDATE attempts SET cheating_status") || tx.execs[3].args[1] != "warned" {
		t.Fatalf("penalti+status harus dalam tx yang sama: %#v", tx.execs)
	}

	total = 2
	second, err := violationCore(context.Background(), tx, followupTenantID, a, e, violationReq{ClientEventID: "viol-2", Type: "blur"})
	if err != nil {
		t.Fatal(err)
	}
	if a.CheatingStatus != "flagged" || a.PenaltyPoints != 8 || second.CheatingStatus != "flagged" || second.TotalPenalty != 8 || second.WarnLeft != 0 {
		t.Fatalf("warned→flagged/penalty cap tidak dipersist: attempt=%+v resp=%+v", a, second)
	}
	last := tx.execs[len(tx.execs)-1]
	if !strings.Contains(last.sql, "UPDATE attempts SET cheating_status") || last.args[1] != "flagged" {
		t.Fatalf("transisi flagged tidak di-UPDATE: %#v", last)
	}
}

func TestFinalViolationStateDoesNotMutateFinalAttempt(t *testing.T) {
	total := 5
	a := &attemptRecord{ID: followupAttemptID, Status: "submitted", CheatingStatus: "none"}
	tx := finalViolationTx(t, &total, a.Status, nil)
	resp := &violationResp{}
	if err := violationState(context.Background(), tx, a, AntiCheat{Enabled: true, FlagThreshold: 2}, resp); err != nil {
		t.Fatal(err)
	}
	if len(tx.execs) != 0 || a.CheatingStatus != "none" || resp.CheatingStatus != "none" || resp.ShouldAutoSubmit {
		t.Fatalf("attempt final harus read-only: attempt=%+v resp=%+v execs=%#v", a, resp, tx.execs)
	}
}

func TestFinalViolationCoreRejectsNullDeadlineBeforeInsert(t *testing.T) {
	a := &attemptRecord{ID: followupAttemptID, Status: "in_progress", DeadlineAt: nil, CheatingStatus: "none"}
	e := &examRecord{AntiCheatJSON: `{"enabled":true,"flag_threshold":2}`}
	total := 0
	tx := finalViolationTx(t, &total, a.Status, nil)
	_, err := violationCore(context.Background(), tx, followupTenantID, a, e, violationReq{ClientEventID: "viol-null", Type: "blur"})
	if followupAPIError(t, err).Code != "ATTEMPT_DEADLINE_REQUIRED" {
		t.Fatalf("deadline NULL harus fail closed: %v", err)
	}
	if len(tx.execs) != 0 {
		t.Fatalf("deadline NULL mencapai INSERT/UPDATE: %#v", tx.execs)
	}
}
