package mailq

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type recordingExecer struct {
	query string
	args  []any
	calls int
}

func (r *recordingExecer) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	r.calls++
	r.query = query
	r.args = append([]any(nil), args...)
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestEnqueueWritesWorkerCompatibleEmailJob(t *testing.T) {
	ex := &recordingExecer{}
	if err := Enqueue(context.Background(), ex, "tenant-1", " user@example.com ", "Reset password", "Token: abc"); err != nil {
		t.Fatal(err)
	}
	if ex.calls != 1 || len(ex.args) != 2 || ex.args[0] != "tenant-1" {
		t.Fatalf("job/tenant tidak ditulis dengan benar: calls=%d args=%#v", ex.calls, ex.args)
	}
	var payload map[string]string
	raw, ok := ex.args[1].(string)
	if !ok {
		t.Fatalf("payload bukan JSON string: %T", ex.args[1])
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["to"] != "user@example.com" || payload["subject"] != "Reset password" || payload["body"] != "Token: abc" {
		t.Errorf("payload tidak kompatibel dengan worker: %+v", payload)
	}
}

func TestEnqueueRejectsInvalidInputBeforeExec(t *testing.T) {
	for _, tc := range []struct {
		to      string
		subject string
	}{
		{"", "subject"},
		{"bukan-email", "subject"},
		{"user@example.com", " "},
	} {
		ex := &recordingExecer{}
		if err := Enqueue(context.Background(), ex, "", tc.to, tc.subject, "body"); err == nil {
			t.Errorf("input %+v seharusnya ditolak", tc)
		}
		if ex.calls != 0 {
			t.Errorf("input invalid tidak boleh menulis job: %+v", tc)
		}
	}
	if err := Enqueue(context.Background(), nil, "", "user@example.com", "subject", "body"); err == nil {
		t.Fatal("eksekutor nil harus ditolak")
	}
}
