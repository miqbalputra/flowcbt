package exams

import (
	"context"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFinalSubmissionTimingRejectsNullDeadlineForBothTimeStyles(t *testing.T) {
	started := time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC)
	deadline := started.Add(time.Hour)
	for _, style := range []string{"grace", "hard_close"} {
		t.Run(style, func(t *testing.T) {
			a := integrityRemediationAttempt("in_progress", started, deadline)
			a.DeadlineAt = nil
			e := integrityRemediationExam(style)
			late, err := submissionTiming(a, e, defaultAntiCheat(), started)
			if late || followupAPIError(t, err).Code != "ATTEMPT_DEADLINE_REQUIRED" {
				t.Fatalf("deadline NULL harus fail closed untuk %s: late=%v err=%v", style, late, err)
			}
		})
	}
}

func TestFinalSyncNullDeadlineFailsClosedBeforeReplayOrClaim(t *testing.T) {
	started := time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC)
	deadline := started.Add(time.Hour)
	a := integrityRemediationAttempt("in_progress", started, deadline)
	a.DeadlineAt = nil
	e := integrityRemediationExam("hard_close")
	answer := syncEventReq{ClientEventID: "null-answer", Type: "answer", QuestionID: followupExamID}
	if got := syncEventGate(a, e, defaultAntiCheat(), answer, started); got != "attempt_deadline_required" {
		t.Fatalf("gate answer=%q", got)
	}
	if got := syncAnswerDeadlineReason(a, e, defaultAntiCheat(), answer, started); got != "attempt_deadline_required" {
		t.Fatalf("answer deadline reason=%q", got)
	}
	a.Status = "pending_sync"
	if pendingSyncGraceOpen(a, e, defaultAntiCheat(), started) {
		t.Fatal("pending_sync tanpa deadline tidak boleh fail open")
	}
	if got := syncEventGate(a, e, defaultAntiCheat(), syncEventReq{Type: "submit"}, started); got != "attempt_deadline_required" {
		t.Fatalf("gate submit=%q", got)
	}

	t.Run("answer replay cannot ACK", func(t *testing.T) {
		a.Status = "in_progress"
		tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
			t.Errorf("deadline NULL mencapai lookup: %s", sql)
			return followupFakeRow{}
		}}
		resp := newSyncResp(started)
		if err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID, a, e, defaultAntiCheat(), answer, started, &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != "attempt_deadline_required" || len(tx.execs) != 0 {
			t.Fatalf("answer NULL deadline harus rejection tanpa claim: %+v %#v", resp, tx.execs)
		}
	})

	t.Run("submit returns error", func(t *testing.T) {
		a.Status = "in_progress"
		tx := &followupFakeTx{}
		resp := newSyncResp(started)
		err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID, a, e, defaultAntiCheat(), syncEventReq{ClientEventID: "null-submit", Type: "submit"}, started, &resp)
		if followupAPIError(t, err).Code != "ATTEMPT_DEADLINE_REQUIRED" || len(tx.execs) != 0 {
			t.Fatalf("submit NULL deadline harus error tanpa claim: %v %#v", err, tx.execs)
		}
	})
}

func TestFinalFinalizeAttemptRejectsNullDeadlineBeforeUpdate(t *testing.T) {
	started := time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC)
	deadline := started.Add(time.Hour)
	a := integrityRemediationAttempt("in_progress", started, deadline)
	a.DeadlineAt = nil
	tx := &followupFakeTx{}
	_, err := finalizeAttempt(context.Background(), tx, followupTenantID, a, integrityRemediationExam("hard_close"), started)
	if followupAPIError(t, err).Code != "ATTEMPT_DEADLINE_REQUIRED" || len(tx.execs) != 0 {
		t.Fatalf("finalisasi NULL deadline harus sebelum UPDATE: %v %#v", err, tx.execs)
	}
}

type deadlineFinalizeFakeTx struct {
	followupFakeTx
}

func (tx *deadlineFinalizeFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.execs = append(tx.execs, followupExecCall{sql: sql, args: append([]any(nil), args...)})
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func TestFinalFinalizeRaceKeepsStoredFinalResultWithLegacyNullDeadline(t *testing.T) {
	now := time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC)
	started := now.Add(-time.Hour)
	initialDeadline := now.Add(time.Hour)
	a := integrityRemediationAttempt("in_progress", started, initialDeadline)
	a.ID = followupAttemptID
	tx := &deadlineFinalizeFakeTx{}
	tx.queryRow = func(sql string, args ...any) pgx.Row {
		if strings.Contains(sql, "FOR UPDATE") {
			// Baris pemenang race sudah final; deadline NULL legacy tidak boleh
			// menghapus stored result idempoten maupun memicu regrade.
			return finalStatusAttemptRow(&started, nil)
		}
		return followupFakeRow{scan: func(dest ...any) error {
			*(dest[0].(*int)) = 0
			return nil
		}}
	}
	res, err := finalizeAttempt(context.Background(), tx, followupTenantID, a, &examRecord{ScoreReleased: false}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "submitted" || res.Score != nil || res.FinalScore != nil {
		t.Fatalf("stored final result berubah: %+v", res)
	}
	if len(tx.execs) != 1 || !strings.Contains(tx.execs[0].sql, "deadline_at IS NOT NULL") {
		t.Fatalf("UPDATE finalisasi harus punya predicate deadline: %#v", tx.execs)
	}
}

func TestFinalMigration0014PreflightManualNoBackfill(t *testing.T) {
	migration, ok := db.EmbeddedMigrations()["0014_active_attempt_deadline_guard.up.sql"]
	if !ok {
		t.Fatal("migrasi 0014 tidak ter-embed")
	}
	upper := strings.ToUpper(finalMigrationSQLOnly(migration))
	for _, wanted := range []string{
		"LOCK TABLE ATTEMPTS IN SHARE ROW EXCLUSIVE MODE",
		"RAISE EXCEPTION",
		"REMEDIATION MANUAL",
		"ATTEMPTS_ACTIVE_DEADLINE_REQUIRED",
		"DEADLINE_AT IS NOT NULL",
	} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migrasi 0014 tidak memuat %q", wanted)
		}
	}
	for _, forbidden := range []string{"UPDATE ATTEMPTS SET DEADLINE_AT", "COALESCE(DEADLINE_AT", "DROP TABLE", "DELETE FROM ATTEMPTS"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migrasi Deadline tidak boleh backfill/menghapus data: %s", forbidden)
		}
	}
	lockAt := strings.Index(upper, "LOCK TABLE ATTEMPTS")
	raiseAt := strings.Index(upper, "RAISE EXCEPTION")
	constraintAt := strings.Index(upper, "ADD CONSTRAINT ATTEMPTS_ACTIVE_DEADLINE_REQUIRED")
	if lockAt < 0 || raiseAt < 0 || constraintAt < 0 || !(lockAt < raiseAt && raiseAt < constraintAt) {
		t.Fatalf("urutan harus lock -> exception -> constraint: %d %d %d", lockAt, raiseAt, constraintAt)
	}
}
