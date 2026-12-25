package exams

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/db"

	"github.com/jackc/pgx/v5"
)

func TestFinalSyncEventHashCoversPayloadAndSeq(t *testing.T) {
	flag := false
	base := syncEventReq{
		ClientEventID:   "event-hash",
		Type:            "answer",
		QuestionID:      "question-top",
		ClientTS:        1234,
		ClientElapsedMS: 50,
		Seq:             7,
		Payload: syncPayloadReq{
			Answer:          json.RawMessage(`{"b":2,"a":1}`),
			Flag:            &flag,
			QuestionID:      "question-payload",
			ClientElapsedMS: 60,
		},
	}
	baseHash, err := syncEventClientHash(base)
	if err != nil {
		t.Fatal(err)
	}
	reordered := base
	reordered.Payload.Answer = json.RawMessage(`{"a":1,"b":2}`)
	reorderedHash, err := syncEventClientHash(reordered)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(baseHash, reorderedHash) {
		t.Fatal("key order JSON yang setara secara semantik mengubah hash")
	}

	for _, tc := range []struct {
		name   string
		mutate func(*syncEventReq)
	}{
		{name: "answer", mutate: func(ev *syncEventReq) { ev.Payload.Answer = json.RawMessage(`{"a":1,"b":3}`) }},
		{name: "answer absent vs null", mutate: func(ev *syncEventReq) { ev.Payload.Answer = json.RawMessage(`null`) }},
		{name: "seq", mutate: func(ev *syncEventReq) { ev.Seq++ }},
		{name: "client ts", mutate: func(ev *syncEventReq) { ev.ClientTS++ }},
		{name: "top elapsed", mutate: func(ev *syncEventReq) { ev.ClientElapsedMS++ }},
		{name: "payload elapsed", mutate: func(ev *syncEventReq) { ev.Payload.ClientElapsedMS++ }},
		{name: "top question", mutate: func(ev *syncEventReq) { ev.QuestionID = "other-top" }},
		{name: "payload question", mutate: func(ev *syncEventReq) { ev.Payload.QuestionID = "other-payload" }},
		{name: "flag", mutate: func(ev *syncEventReq) { value := true; ev.Payload.Flag = &value }},
		{name: "type", mutate: func(ev *syncEventReq) { ev.Type = "flag" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.mutate(&changed)
			hash, err := syncEventClientHash(changed)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(baseHash, hash) {
				t.Fatal("perubahan input klien tidak mengubah fingerprint")
			}
		})
	}
}

func TestFinalSyncReplayRejectsChangedPayloadOrSeq(t *testing.T) {
	base := syncEventReq{
		ClientEventID: "event-replay",
		Type:          "answer",
		Seq:           4,
		Payload:       syncPayloadReq{Answer: json.RawMessage(`"A"`)},
	}
	hash, err := syncEventClientHash(base)
	if err != nil {
		t.Fatal(err)
	}
	existing := &syncEventRecord{
		Type:       "answer",
		Payload:    json.RawMessage(`{"answer":"A"}`),
		Seq:        base.Seq,
		ClientHash: hash,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*syncEventReq)
	}{
		{name: "payload", mutate: func(ev *syncEventReq) { ev.Payload.Answer = json.RawMessage(`"B"`) }},
		{name: "seq", mutate: func(ev *syncEventReq) { ev.Seq++ }},
		{name: "type", mutate: func(ev *syncEventReq) { ev.Type = "flag" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := base
			tc.mutate(&ev)
			resp := newSyncResp(time.Now())
			appendSyncReplay(&resp, ev, existing)
			if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != "EVENT_ID_REUSED" {
				t.Fatalf("replay berubah harus EVENT_ID_REUSED tanpa ACK: %+v", resp)
			}
		})
	}

	resp := newSyncResp(time.Now())
	appendSyncReplay(&resp, base, existing)
	if len(resp.Acked) != 1 || len(resp.Rejected) != 0 {
		t.Fatalf("retry identik harus ACK: %+v", resp)
	}

	// Legacy tanpa hash tetap dibandingkan berdasarkan payload+seq yang tersimpan.
	legacy := &syncEventRecord{Type: "answer", Payload: json.RawMessage(`{"answer":"A"}`), Seq: base.Seq}
	resp = newSyncResp(time.Now())
	appendSyncReplay(&resp, base, legacy)
	if len(resp.Acked) != 1 {
		t.Fatalf("retry legacy identik harus tetap kompatibel: %+v", resp)
	}
	changed := base
	changed.Seq++
	resp = newSyncResp(time.Now())
	appendSyncReplay(&resp, changed, legacy)
	if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != "EVENT_ID_REUSED" {
		t.Fatalf("seq legacy berbeda harus ditolak: %+v", resp)
	}
}

func TestFinalInsertSyncEventStoresHashWithoutElapsedOverwrite(t *testing.T) {
	ev := syncEventReq{
		ClientEventID:   "event-store",
		Type:            "submit",
		ClientElapsedMS: 111,
		ClientTS:        1234,
		Seq:             9,
		Payload:         syncPayloadReq{ClientElapsedMS: 222},
	}
	tx := &followupFakeTx{}
	inserted, err := insertSyncEvent(context.Background(), tx, followupTenantID, followupAttemptID, ev, map[string]any{"from_queue": true})
	if err != nil || !inserted {
		t.Fatalf("insert event gagal: inserted=%v err=%v", inserted, err)
	}
	if len(tx.execs) != 1 {
		t.Fatalf("exec count=%d", len(tx.execs))
	}
	call := tx.execs[0]
	if !strings.Contains(call.sql, "client_hash") || len(call.args) != 8 {
		t.Fatalf("INSERT tidak menyimpan client_hash: %s %#v", call.sql, call.args)
	}
	expectedHash, err := syncEventClientHash(ev)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(call.args[7].([]byte), expectedHash) || call.args[6] != ev.Seq {
		t.Fatalf("hash/seq tidak tersimpan dengan benar: %#v", call.args)
	}
	payload := string(call.args[4].([]byte))
	for _, wanted := range []string{`"client_elapsed_ms":111`, `"payload_client_elapsed_ms":222`, `"from_queue":true`, `"envelope":"sync"`} {
		if !strings.Contains(payload, wanted) {
			t.Errorf("payload kehilangan/menimpa %s: %s", wanted, payload)
		}
	}
}

func finalSyncEventRow(rec *syncEventRecord) followupFakeRow {
	return followupFakeRow{scan: func(dest ...any) error {
		*(dest[0].(*string)) = rec.Type
		*(dest[1].(*json.RawMessage)) = rec.Payload
		*(dest[2].(*int64)) = rec.Seq
		*(dest[3].(**time.Time)) = rec.ClientTS
		*(dest[4].(*[]byte)) = rec.ClientHash
		return nil
	}}
}

func TestFinalQueueSubmitReplayReturnsFinalStatusNotAttemptFinal(t *testing.T) {
	now := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	ev := syncEventReq{
		ClientEventID: "submit-final",
		Type:          "submit",
		ClientTS:      now.UnixMilli(),
		Seq:           3,
		Payload:       syncPayloadReq{ClientElapsedMS: 1000},
	}
	a := &attemptRecord{ID: followupAttemptID, Status: "submitted"}
	e := &examRecord{ID: followupExamID}

	t.Run("new retry after final stores evidence without regrade", func(t *testing.T) {
		tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
			return followupFakeRow{scan: func(dest ...any) error { return pgx.ErrNoRows }}
		}}
		resp := newSyncResp(now)
		if err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID, a, e, defaultAntiCheat(), ev, now, &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Acked) != 1 || len(resp.Rejected) != 0 || resp.Status != "submitted" {
			t.Fatalf("submit final harus ACK+status final: %+v", resp)
		}
		if len(tx.execs) != 1 || !strings.Contains(tx.execs[0].sql, "INSERT INTO attempt_events") || strings.Contains(strings.ToUpper(tx.execs[0].sql), "UPDATE ATTEMPTS") {
			t.Fatalf("replay final boleh append event saja, got %#v", tx.execs)
		}
		if !strings.Contains(string(tx.execs[0].args[4].([]byte)), `"replayed_final":true`) {
			t.Fatalf("bukti replay final tidak tersimpan: %s", tx.execs[0].args[4].([]byte))
		}
	})

	hash, err := syncEventClientHash(ev)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		payload    string
		mutate     func(*syncEventReq)
		wantACK    bool
		wantReason string
	}{
		{name: "identical stored result", payload: `{"from_queue":true,"replayed_final":true}`, wantACK: true},
		{name: "legacy attempt_final becomes success", payload: `{"rejected":true,"reason":"attempt_final"}`, wantACK: true},
		{name: "changed payload still rejected", payload: `{"rejected":true,"reason":"attempt_final"}`, mutate: func(ev *syncEventReq) { ev.Payload.ClientElapsedMS++ }, wantReason: "EVENT_ID_REUSED"},
		{name: "changed seq still rejected", payload: `{"from_queue":true}`, mutate: func(ev *syncEventReq) { ev.Seq++ }, wantReason: "EVENT_ID_REUSED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &syncEventRecord{Type: "submit", Payload: json.RawMessage(tc.payload), Seq: ev.Seq, ClientHash: hash}
			clientTS := time.UnixMilli(ev.ClientTS)
			rec.ClientTS = &clientTS
			tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row { return finalSyncEventRow(rec) }}
			retry := ev
			if tc.mutate != nil {
				tc.mutate(&retry)
			}
			resp := newSyncResp(now)
			if err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID, a, e, defaultAntiCheat(), retry, now, &resp); err != nil {
				t.Fatal(err)
			}
			if tc.wantACK {
				if len(resp.Acked) != 1 || len(resp.Rejected) != 0 || resp.Status != "submitted" {
					t.Fatalf("replay final tidak kembali ke stored status: %+v", resp)
				}
			} else if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != tc.wantReason {
				t.Fatalf("replay berubah tidak boleh di-ACK: %+v", resp)
			}
			if len(tx.execs) != 0 {
				t.Fatalf("replay existing tidak boleh menulis ulang: %#v", tx.execs)
			}
		})
	}
}

func TestFinalDirectSubmitReplayValidatesPayloadAndUsesStoredResult(t *testing.T) {
	now := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	req := submitReq{ClientEventID: "direct-submit", ClientElapsedMS: 1234}
	hash, err := syncEventClientHash(directSubmitSyncEvent(req))
	if err != nil {
		t.Fatal(err)
	}
	a := &attemptRecord{ID: followupAttemptID, Status: "graded", Score: 17, FinalScore: 85, SubmittedAt: &now}
	e := &examRecord{ScoreReleased: false}
	event := &syncEventRecord{
		Type:       "submit",
		Payload:    json.RawMessage(`{"client_elapsed_ms":1234,"late":false}`),
		ClientHash: hash,
	}
	res, err := replayedSubmitResult(context.Background(), &integrityRemediationTx{}, a, e, now, req, event)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "graded" || res.AttemptID != followupAttemptID || res.Score != nil || res.FinalScore != nil || !res.SubmittedAt.Equal(now) {
		t.Fatalf("retry direct harus stored result tanpa bocor skor: %+v", res)
	}

	changed := req
	changed.ClientElapsedMS++
	if _, err := replayedSubmitResult(context.Background(), &integrityRemediationTx{}, a, e, now, changed, event); followupAPIError(t, err).Code != "EVENT_ID_REUSED" {
		t.Fatalf("payload direct berbeda harus EVENT_ID_REUSED: %v", err)
	}

	// Direct legacy yang tidak ambigu tetap kompatibel walaupun belum mempunyai hash.
	legacyDirect := &syncEventRecord{
		Type:    "submit",
		Payload: json.RawMessage(`{"client_elapsed_ms":1234,"late":false}`),
		Seq:     99, // generated server pada direct legacy; bukan input klien
	}
	res, err = replayedSubmitResult(context.Background(), &integrityRemediationTx{}, a, e, now, req, legacyDirect)
	if err != nil || res.Status != "graded" {
		t.Fatalf("direct legacy terbukti harus stored result: %+v, %v", res, err)
	}

	// attempt_final tanpa late/marker tidak membuktikan route direct. Jangan
	// menebaknya sebagai direct; replay queue-nya diuji pada route sync di atas.
	ambiguousLegacyFinal := &syncEventRecord{
		Type:    "submit",
		Payload: json.RawMessage(`{"client_elapsed_ms":1234,"rejected":true,"reason":"attempt_final"}`),
		Seq:     99,
	}
	if _, err := replayedSubmitResult(context.Background(), &integrityRemediationTx{}, a, e, now, req, ambiguousLegacyFinal); followupAPIError(t, err).Code != "EVENT_ID_REUSED" {
		t.Fatalf("legacy ambigu harus fail-closed pada direct: %v", err)
	}
	ambiguousLegacyFinal.Payload = json.RawMessage(`{"client_elapsed_ms":1234,"from_queue":true}`)
	if _, err := replayedSubmitResult(context.Background(), &integrityRemediationTx{}, a, e, now, req, ambiguousLegacyFinal); followupAPIError(t, err).Code != "EVENT_ID_REUSED" {
		t.Fatalf("event queue tidak boleh dianggap retry direct identik: %v", err)
	}
}

func TestFinalMigration0013AdditiveClientHash(t *testing.T) {
	migration, ok := db.EmbeddedMigrations()["0013_attempt_event_client_hash.up.sql"]
	if !ok {
		t.Fatal("migrasi 0013 tidak ter-embed")
	}
	upper := strings.ToUpper(migration)
	for _, wanted := range []string{
		"ADD COLUMN IF NOT EXISTS CLIENT_HASH BYTEA",
		"CLIENT_HASH IS NULL OR OCTET_LENGTH(CLIENT_HASH) = 32",
		"NOT VALID",
		"NULL = LEGACY",
	} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migrasi 0013 tidak memuat %q", wanted)
		}
	}
	for _, forbidden := range []string{"DELETE FROM ATTEMPT_EVENTS", "UPDATE ATTEMPT_EVENTS", "DROP TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migrasi aditif tidak boleh rewrite/menghapus data: %s", forbidden)
		}
	}
}
