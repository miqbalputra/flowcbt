package students

import (
	"errors"
	"net/http"
	"testing"
)

func TestGuestReplayDirectAssignmentBypassesOnlyNewIdentityBlanketGate(t *testing.T) {
	store := newGuestIdempotencyStore()
	req := guestIdempotencyTestRequest()
	first, err := store.run(guestIdempotencyTestSecret(), req)
	if err != nil {
		t.Fatal(err)
	}

	// Assignment ditambahkan setelah enrollment awal. Replay existing dengan
	// direct assignment harus memakai examaccess, bukan blanket gate identitas baru.
	store.restricted = true
	store.directAssignments[guestParticipantMapKey(first.ExamID, first.StudentID)] = true
	replay, err := store.run(guestIdempotencyTestSecret(), req)
	if err != nil || !replay.Replayed || replay.StudentID != first.StudentID || replay.ExamID != first.ExamID {
		t.Fatalf("direct-assigned guest tidak dapat replay: first=%+v replay=%+v err=%v", first, replay, err)
	}
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("replay direct assignment menduplikasi enrollment: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}

	// Key baru tetap identitas baru dan harus ditolak pada exam restricted.
	newReq := req
	newReq.Key = "33333333-3333-4333-8333-333333333333"
	_, err = store.run(guestIdempotencyTestSecret(), newReq)
	if !errors.Is(err, errGuestAssignmentRequired) {
		t.Fatalf("identitas baru pada restricted exam harus blanket-denied: %v", err)
	}
	requireGuestIdempotencyError(t, guestCreationHTTPError(err), "ACCOUNT_LOGIN_REQUIRED", http.StatusForbidden)
	if store.studentInserts != 1 || store.participantInserts != 1 {
		t.Fatalf("identitas baru restricted menulis data: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}
}

func TestGuestReplayUsesSharedParticipantGateAndReadOnlyRules(t *testing.T) {
	t.Run("participant hilang", func(t *testing.T) {
		store := newGuestIdempotencyStore()
		req := guestIdempotencyTestRequest()
		first, err := store.run(guestIdempotencyTestSecret(), req)
		if err != nil {
			t.Fatal(err)
		}
		delete(store.participants, guestParticipantMapKey(first.ExamID, first.StudentID))
		_, err = store.run(guestIdempotencyTestSecret(), req)
		requireGuestIdempotencyError(t, err, "NOT_ASSIGNED", http.StatusForbidden)
	})

	t.Run("restricted tanpa direct", func(t *testing.T) {
		store := newGuestIdempotencyStore()
		req := guestIdempotencyTestRequest()
		if _, err := store.run(guestIdempotencyTestSecret(), req); err != nil {
			t.Fatal(err)
		}
		store.restricted = true
		_, err := store.run(guestIdempotencyTestSecret(), req)
		requireGuestIdempotencyError(t, err, "ACCOUNT_LOGIN_REQUIRED", http.StatusForbidden)
	})

	t.Run("read only replay direct berhasil dan key baru ditolak", func(t *testing.T) {
		store := newGuestIdempotencyStore()
		req := guestIdempotencyTestRequest()
		first, err := store.run(guestIdempotencyTestSecret(), req)
		if err != nil {
			t.Fatal(err)
		}
		examKey := guestExamMapKey(req.ExamCode, req.Token)
		exam := store.exams[examKey]
		exam.TenantStatus = "read_only"
		store.exams[examKey] = exam
		store.restricted = true
		store.directAssignments[guestParticipantMapKey(first.ExamID, first.StudentID)] = true
		replay, err := store.run(guestIdempotencyTestSecret(), req)
		if err != nil || !replay.Replayed || replay.StudentID != first.StudentID {
			t.Fatalf("replay read_only/direct harus berhasil: replay=%+v err=%v", replay, err)
		}

		newReq := req
		newReq.Key = "44444444-4444-4444-8444-444444444444"
		_, err = store.run(guestIdempotencyTestSecret(), newReq)
		requireGuestIdempotencyError(t, err, "TENANT_READ_ONLY", http.StatusForbidden)
		if store.studentInserts != 1 || store.participantInserts != 1 {
			t.Fatalf("read_only menulis enrollment baru: student=%d participant=%d", store.studentInserts, store.participantInserts)
		}
	})
}
