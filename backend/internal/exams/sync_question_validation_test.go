package exams

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestFinalSyncQuestionIDRequiredBeforeClaimOrACK(t *testing.T) {
	started := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	deadline := started.Add(time.Hour)
	flag := true
	for _, tc := range []struct {
		name   string
		ev     syncEventReq
		reason string
	}{
		{name: "answer missing", ev: syncEventReq{ClientEventID: "answer-missing", Type: "answer", Payload: syncPayloadReq{Answer: json.RawMessage(`"A"`)}}, reason: "QUESTION_ID_REQUIRED"},
		{name: "answer empty", ev: syncEventReq{ClientEventID: "answer-empty", Type: "answer", QuestionID: " ", Payload: syncPayloadReq{Answer: json.RawMessage(`"A"`), QuestionID: ""}}, reason: "QUESTION_ID_REQUIRED"},
		{name: "answer invalid", ev: syncEventReq{ClientEventID: "answer-invalid", Type: "answer", QuestionID: "not-a-uuid"}, reason: "QUESTION_ID_INVALID"},
		{name: "flag missing", ev: syncEventReq{ClientEventID: "flag-missing", Type: "flag", Payload: syncPayloadReq{Flag: &flag}}, reason: "QUESTION_ID_REQUIRED"},
		{name: "flag empty payload", ev: syncEventReq{ClientEventID: "flag-empty", Type: "flag", Payload: syncPayloadReq{Flag: &flag, QuestionID: " "}}, reason: "QUESTION_ID_REQUIRED"},
		{name: "flag value missing", ev: syncEventReq{ClientEventID: "flag-value-missing", Type: "flag", QuestionID: followupExamID}, reason: "FLAG_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &followupFakeTx{}
			queries := 0
			tx.queryRow = func(sql string, args ...any) pgx.Row {
				queries++
				t.Errorf("event invalid mencapai lookup/claim: %s", sql)
				return followupFakeRow{}
			}
			a := integrityRemediationAttempt("in_progress", started, deadline)
			e := integrityRemediationExam("grace")
			resp := newSyncResp(started)
			if err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID, a, e, defaultAntiCheat(), tc.ev, started, &resp); err != nil {
				t.Fatal(err)
			}
			if queries != 0 || len(tx.execs) != 0 {
				t.Fatalf("event invalid tidak boleh di-claim: queries=%d execs=%#v", queries, tx.execs)
			}
			if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != tc.reason {
				t.Fatalf("rejection per event=%+v, want %s", resp, tc.reason)
			}
		})
	}
}

func TestFinalSyncValidAnswerAndFlagStillClaimAndACK(t *testing.T) {
	started := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	deadline := started.Add(time.Hour)
	flag := true
	for _, tc := range []struct {
		name string
		ev   syncEventReq
	}{
		{name: "answer top-level question", ev: syncEventReq{ClientEventID: "answer-valid", Type: "answer", QuestionID: followupExamID, Seq: 1, Payload: syncPayloadReq{Answer: json.RawMessage(`"A"`)}}},
		{name: "flag payload question", ev: syncEventReq{ClientEventID: "flag-valid", Type: "flag", Seq: 2, Payload: syncPayloadReq{QuestionID: followupOtherAttempt, Flag: &flag}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &followupFakeTx{}
			a := integrityRemediationAttempt("in_progress", started, deadline)
			e := integrityRemediationExam("grace")
			resp := newSyncResp(started)
			if err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID, a, e, defaultAntiCheat(), tc.ev, started, &resp); err != nil {
				t.Fatal(err)
			}
			if len(resp.Acked) != 1 || len(resp.Rejected) != 0 {
				t.Fatalf("event valid harus ACK: %+v", resp)
			}
			if len(tx.execs) != 2 || !strings.Contains(tx.execs[0].sql, "INSERT INTO attempt_events") || !strings.Contains(tx.execs[1].sql, "INSERT INTO attempt_answers") {
				t.Fatalf("event valid harus claim lalu apply: %#v", tx.execs)
			}
		})
	}
}

func TestFinalInsertSyncEventDefenseRejectsMissingQuestionID(t *testing.T) {
	tx := &followupFakeTx{}
	inserted, err := insertSyncEvent(context.Background(), tx, followupTenantID, followupAttemptID,
		syncEventReq{ClientEventID: "invalid-direct", Type: "answer"}, nil)
	if inserted || followupAPIError(t, err).Code != "QUESTION_ID_REQUIRED" {
		t.Fatalf("insert helper harus fail closed: inserted=%v err=%v", inserted, err)
	}
	if len(tx.execs) != 0 {
		t.Fatalf("invalid event mencapai INSERT: %#v", tx.execs)
	}
}
