package exams

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func requireSyncReplayRejected(t *testing.T, resp syncResp) {
	t.Helper()
	if len(resp.Acked) != 0 || len(resp.Rejected) != 1 || resp.Rejected[0].Reason != "EVENT_ID_REUSED" {
		t.Fatalf("replay berbeda harus EVENT_ID_REUSED tanpa ACK: %+v", resp)
	}
}

func requireSyncReplayACK(t *testing.T, resp syncResp) {
	t.Helper()
	if len(resp.Acked) != 1 || len(resp.Rejected) != 0 {
		t.Fatalf("retry identik harus ACK: %+v", resp)
	}
}

func processExistingSyncEventForTest(t *testing.T, existing *syncEventRecord, ev syncEventReq) syncResp {
	t.Helper()
	tx := &followupFakeTx{queryRow: func(sql string, args ...any) pgx.Row {
		if len(args) != 2 || args[0] != followupAttemptID || args[1] != ev.ClientEventID {
			t.Errorf("lookup replay tidak di-scope attempt+event: %#v", args)
		}
		return finalSyncEventRow(existing)
	}}
	a := &attemptRecord{ID: followupAttemptID, Status: "submitted"}
	e := &examRecord{ID: followupExamID}
	now := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	resp := newSyncResp(now)
	if err := (&Module{}).processSyncEvent(context.Background(), tx, followupTenantID,
		a, e, defaultAntiCheat(), ev, now, &resp); err != nil {
		t.Fatalf("processSyncEvent replay gagal: %v", err)
	}
	if len(tx.execs) != 0 {
		t.Fatalf("replay existing tidak boleh menulis ulang: %#v", tx.execs)
	}
	return resp
}

func TestSyncBatchTransportRetryPreservesSubmitPayloadFingerprint(t *testing.T) {
	for _, tc := range []struct {
		name         string
		finalElapsed int64
	}{
		{name: "payload final nol tidak diisi transport", finalElapsed: 0},
		{name: "payload final persist tetap ketat", finalElapsed: 1234},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := syncEventReq{
				ClientEventID:   "transport-submit",
				Type:            "submit",
				ClientTS:        1700000000000,
				ClientElapsedMS: 75,
				Seq:             7,
				Payload:         syncPayloadReq{ClientElapsedMS: tc.finalElapsed},
			}
			firstReq := syncReq{Events: []syncEventReq{original}, ClientElapsedMS: 100}
			retryReq := syncReq{Events: []syncEventReq{original}, ClientElapsedMS: 999999}
			first := syncEventFromBatch(firstReq, 0)
			retry := syncEventFromBatch(retryReq, 0)
			if !reflect.DeepEqual(first, retry) || retry.Payload.ClientElapsedMS != tc.finalElapsed {
				t.Fatalf("transport batch mengubah envelope final: first=%+v retry=%+v", first, retry)
			}
			firstHash, err := syncEventClientHash(first)
			if err != nil {
				t.Fatal(err)
			}
			retryHash, err := syncEventClientHash(retry)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(firstHash, retryHash) {
				t.Fatal("metadata transport batch mengubah client_hash")
			}

			clientTS := time.UnixMilli(original.ClientTS)
			storedPayload, err := json.Marshal(map[string]any{
				"envelope": "sync", "from_queue": true,
				"client_elapsed_ms":         original.ClientElapsedMS,
				"payload_client_elapsed_ms": tc.finalElapsed,
			})
			if err != nil {
				t.Fatal(err)
			}
			existing := &syncEventRecord{
				Type: "submit", Payload: storedPayload, Seq: original.Seq,
				ClientTS: &clientTS, ClientHash: firstHash,
			}
			for _, ev := range []syncEventReq{first, retry} {
				resp := processExistingSyncEventForTest(t, existing, ev)
				requireSyncReplayACK(t, resp)
				if resp.Status != "submitted" {
					t.Fatalf("replay submit final kehilangan status tersimpan: %+v", resp)
				}
			}

			changedPayload := retry
			changedPayload.Payload.ClientElapsedMS++
			resp := processExistingSyncEventForTest(t, existing, changedPayload)
			requireSyncReplayRejected(t, resp)
			changedSeq := retry
			changedSeq.Seq++
			resp = processExistingSyncEventForTest(t, existing, changedSeq)
			requireSyncReplayRejected(t, resp)
		})
	}
}

func TestSyncBatchTransportRetryKeepsAnswerPayloadAndSeqStrict(t *testing.T) {
	original := syncEventReq{
		ClientEventID: "transport-answer",
		Type:          "answer",
		QuestionID:    followupExamID,
		ClientTS:      1700000000000,
		Seq:           4,
		Payload:       syncPayloadReq{Answer: json.RawMessage(`"A"`)},
	}
	first := syncEventFromBatch(syncReq{Events: []syncEventReq{original}, ClientElapsedMS: 100}, 0)
	retry := syncEventFromBatch(syncReq{Events: []syncEventReq{original}, ClientElapsedMS: 800}, 0)
	if !reflect.DeepEqual(first, retry) {
		t.Fatalf("transport answer mengubah envelope: %+v %+v", first, retry)
	}
	hash, err := syncEventClientHash(original)
	if err != nil {
		t.Fatal(err)
	}
	clientTS := time.UnixMilli(original.ClientTS)
	existing := &syncEventRecord{
		Type: "answer", Payload: json.RawMessage(`{"envelope":"sync","answer":"A"}`),
		Seq: original.Seq, ClientTS: &clientTS, ClientHash: hash,
	}
	for _, ev := range []syncEventReq{first, retry} {
		resp := processExistingSyncEventForTest(t, existing, ev)
		requireSyncReplayACK(t, resp)
	}
	changedAnswer := retry
	changedAnswer.Payload.Answer = json.RawMessage(`"B"`)
	resp := processExistingSyncEventForTest(t, existing, changedAnswer)
	requireSyncReplayRejected(t, resp)
	changedSeq := retry
	changedSeq.Seq++
	resp = processExistingSyncEventForTest(t, existing, changedSeq)
	requireSyncReplayRejected(t, resp)
}

func TestDirectAndQueueSubmitEnvelopesAreNotInterchangeable(t *testing.T) {
	req := submitReq{ClientEventID: "shared-submit", ClientElapsedMS: 1234}
	projection := directSubmitSyncEvent(req)
	directHash, err := directSubmitClientHash(req)
	if err != nil {
		t.Fatal(err)
	}
	legacyDirectHash, err := syncEventClientHash(projection)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(directHash, legacyDirectHash) {
		t.Fatal("domain direct dan queue harus berbeda")
	}

	directPayload, err := json.Marshal(directSubmitPayload(req, false))
	if err != nil {
		t.Fatal(err)
	}
	directRecord := &syncEventRecord{Type: "submit", Payload: directPayload, ClientHash: directHash}
	if err := validateDirectSubmitReplay(req, directRecord); err != nil {
		t.Fatalf("direct baru yang identik ditolak: %v", err)
	}
	if err := validateSyncEventReplay(projection, directRecord); !errors.Is(err, errSyncEventIDReused) {
		t.Fatalf("direct baru tidak boleh di-replay melalui sync: %v", err)
	}
	resp := processExistingSyncEventForTest(t, directRecord, projection)
	requireSyncReplayRejected(t, resp)
	wrongDomain := *directRecord
	wrongDomain.ClientHash = legacyDirectHash
	if err := validateDirectSubmitReplay(req, &wrongDomain); !errors.Is(err, errSyncEventIDReused) {
		t.Fatalf("marker direct tidak boleh menerima hash domain queue: %v", err)
	}
	changedReq := req
	changedReq.ClientElapsedMS++
	if err := validateDirectSubmitReplay(changedReq, directRecord); !errors.Is(err, errSyncEventIDReused) {
		t.Fatalf("payload final direct berbeda harus ditolak: %v", err)
	}

	// Direct legacy dengan bukti late tetap kompatibel pada route direct, tetapi
	// tidak berpindah ke route sync walau hash lamanya dapat dihitung sama.
	legacyDirect := &syncEventRecord{
		Type:       "submit",
		Payload:    json.RawMessage(`{"client_elapsed_ms":1234,"late":false}`),
		ClientHash: legacyDirectHash,
	}
	if err := validateDirectSubmitReplay(req, legacyDirect); err != nil {
		t.Fatalf("direct legacy terbukti harus tetap kompatibel: %v", err)
	}
	if err := validateSyncEventReplay(projection, legacyDirect); !errors.Is(err, errSyncEventIDReused) {
		t.Fatalf("direct legacy tidak boleh di-ACK melalui sync: %v", err)
	}

	queueEvent := projection
	queueEvent.Seq = 9
	queueEvent.Payload.ClientElapsedMS = req.ClientElapsedMS
	queueHash, err := syncEventClientHash(queueEvent)
	if err != nil {
		t.Fatal(err)
	}
	queuePayload, err := json.Marshal(map[string]any{
		"envelope": "sync", "from_queue": true,
		"client_elapsed_ms":         req.ClientElapsedMS,
		"payload_client_elapsed_ms": req.ClientElapsedMS,
	})
	if err != nil {
		t.Fatal(err)
	}
	queueRecord := &syncEventRecord{
		Type: "submit", Payload: queuePayload, Seq: queueEvent.Seq, ClientHash: queueHash,
	}
	if err := validateSyncEventReplay(queueEvent, queueRecord); err != nil {
		t.Fatalf("queue asli harus replay melalui sync: %v", err)
	}
	if err := validateDirectSubmitReplay(req, queueRecord); !errors.Is(err, errSyncEventIDReused) {
		t.Fatalf("queue tidak boleh di-replay melalui direct: %v", err)
	}

	// Bahkan bila hash legacy kebetulan sama, marker sync tetap memenangkan
	// klasifikasi route; backend tidak menebak envelope dari type/elapsed saja.
	disguisedQueue := &syncEventRecord{
		Type:       "submit",
		Payload:    json.RawMessage(`{"envelope":"sync","client_elapsed_ms":1234,"late":false}`),
		ClientHash: legacyDirectHash,
	}
	if err := validateDirectSubmitReplay(req, disguisedQueue); !errors.Is(err, errSyncEventIDReused) {
		t.Fatalf("marker sync harus menolak direct meski hash cocok: %v", err)
	}
}

func TestAttemptFinalizedStatusDistinguishesAcceptedFromTerminal(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   bool
	}{
		{status: "submitted", want: true},
		{status: "graded", want: true},
		{status: "expired", want: false},
		{status: "disqualified", want: false},
		{status: "in_progress", want: false},
		{status: "pending_sync", want: false},
		{status: "", want: false},
	} {
		if got := attemptFinalizedStatus(tc.status); got != tc.want {
			t.Errorf("attemptFinalizedStatus(%q)=%v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestBuildSubmitResultDoesNotTreatTerminalStatusAsAccepted(t *testing.T) {
	now := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	for _, tc := range []struct {
		status    string
		wantScore bool
	}{
		{status: "submitted", wantScore: true},
		{status: "graded", wantScore: true},
		{status: "expired", wantScore: false},
		{status: "disqualified", wantScore: false},
	} {
		a := &attemptRecord{
			ID: followupAttemptID, Status: tc.status,
			Score: 10, FinalScore: 20, SubmittedAt: &now,
		}
		res := buildSubmitResult(a, &examRecord{ScoreReleased: true}, now, false)
		if res.Status != tc.status || (res.Score != nil) != tc.wantScore || (res.FinalScore != nil) != tc.wantScore {
			t.Errorf("status %s diperlakukan sebagai accepted salah: %+v", tc.status, res)
		}
	}
}
