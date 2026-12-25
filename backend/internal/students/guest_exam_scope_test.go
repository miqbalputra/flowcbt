package students

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

func addGuestScopeExam(store *guestIdempotencyStore, code, token, examID, tenantID string) {
	exam := activeGuestExamAuthorization()
	exam.ExamID = examID
	exam.TenantID = tenantID
	store.exams[guestExamMapKey(code, token)] = exam
}

func TestGuestIdempotencyKeyIsScopedPerExamNotGlobal(t *testing.T) {
	store := newGuestIdempotencyStore()
	req := guestIdempotencyTestRequest()
	first, err := store.run(guestIdempotencyTestSecret(), req)
	if err != nil {
		t.Fatal(err)
	}

	// Exam code dan seluruh payload identitas sama, tetapi exam/tenant berbeda.
	addGuestScopeExam(store, req.ExamCode, "TOKEN2", "88888888-8888-4888-8888-888888888888", "66666666-6666-4666-8666-666666666666")
	secondReq := req
	secondReq.Token = "TOKEN2"
	second, err := store.run(guestIdempotencyTestSecret(), secondReq)
	if err != nil || second.Replayed || second.StudentID == first.StudentID || second.ExamID == first.ExamID || second.TenantID == first.TenantID {
		t.Fatalf("key lintas exam harus identitas independen: first=%+v second=%+v err=%v", first, second, err)
	}
	if store.studentInserts != 2 || store.participantInserts != 2 {
		t.Fatalf("scope exam harus tepat dua enrollment independen: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}
	response := guestStudentResponse(second)
	if response["exam_id"] != second.ExamID || response["tenant_id"] != second.TenantID {
		t.Fatalf("response guest tidak membawa scope untuk completion frontend: %#v", response)
	}

	firstReplay, err := store.run(guestIdempotencyTestSecret(), req)
	if err != nil || !firstReplay.Replayed || firstReplay.StudentID != first.StudentID {
		t.Fatalf("replay exam pertama tertukar: first=%+v replay=%+v err=%v", first, firstReplay, err)
	}
	secondReplay, err := store.run(guestIdempotencyTestSecret(), secondReq)
	if err != nil || !secondReplay.Replayed || secondReplay.StudentID != second.StudentID {
		t.Fatalf("replay exam kedua tertukar: second=%+v replay=%+v err=%v", second, secondReplay, err)
	}

	// Payload berbeda dalam scope exam yang sama tetap conflict dan zero write.
	mismatch := secondReq
	mismatch.Name = "Payload Berbeda"
	_, err = store.run(guestIdempotencyTestSecret(), mismatch)
	requireGuestIdempotencyError(t, err, "IDEMPOTENCY_CONFLICT", http.StatusConflict)
	if store.studentInserts != 2 || store.participantInserts != 2 {
		t.Fatalf("payload mismatch dalam exam menulis data: student=%d participant=%d", store.studentInserts, store.participantInserts)
	}
}

func TestGuestIdempotencyConcurrentSameKeyAcrossExamsHasZeroDuplicate(t *testing.T) {
	for iteration := 0; iteration < 10; iteration++ {
		store := newGuestIdempotencyStore()
		req := guestIdempotencyTestRequest()
		req.Key = fmt.Sprintf("55555555-5555-4555-8555-%012d", iteration)
		addGuestScopeExam(store, req.ExamCode, "TOKEN2", "88888888-8888-4888-8888-888888888888", "66666666-6666-4666-8666-666666666666")
		requests := []guestEnrollmentRequest{req, req}
		requests[1].Token = "TOKEN2"
		start := make(chan struct{})
		type outcome struct {
			enrollment guestEnrollment
			err        error
		}
		outcomes := make(chan outcome, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				<-start
				enrollment, err := store.run(guestIdempotencyTestSecret(), requests[index%2])
				outcomes <- outcome{enrollment: enrollment, err: err}
			}(i)
		}
		close(start)
		wg.Wait()
		close(outcomes)
		byExam := map[string]string{}
		for outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("iterasi %d: replay lintas exam gagal: %v", iteration, outcome.err)
			}
			if previous := byExam[outcome.enrollment.ExamID]; previous != "" && previous != outcome.enrollment.StudentID {
				t.Fatalf("iterasi %d: duplicate student dalam exam %s: %s vs %s", iteration, outcome.enrollment.ExamID, previous, outcome.enrollment.StudentID)
			}
			byExam[outcome.enrollment.ExamID] = outcome.enrollment.StudentID
		}
		if len(byExam) != 2 || byExam[guestTestExamID] == byExam["88888888-8888-4888-8888-888888888888"] || store.studentInserts != 2 || store.participantInserts != 2 {
			t.Fatalf("iterasi %d: scope konkurensi tidak tepat: byExam=%#v student=%d participant=%d", iteration, byExam, store.studentInserts, store.participantInserts)
		}
	}
}
