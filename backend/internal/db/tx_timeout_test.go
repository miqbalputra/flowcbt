package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type recordedTxCall struct {
	kind        string
	sql         string
	args        []any
	ctxErr      error
	hasDeadline bool
	deadline    time.Time
}

type recordingTx struct {
	pgx.Tx
	calls       *[]recordedTxCall
	execErrors  map[string]error
	commitErr   error
	afterCommit func()
}

func (tx *recordingTx) record(kind, sql string, ctx context.Context, args []any) {
	deadline, hasDeadline := ctx.Deadline()
	*tx.calls = append(*tx.calls, recordedTxCall{
		kind: kind, sql: sql, args: append([]any(nil), args...),
		ctxErr: ctx.Err(), hasDeadline: hasDeadline, deadline: deadline,
	})
}

func (tx *recordingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.record("exec", sql, ctx, args)
	return pgconn.CommandTag{}, tx.execErrors[sql]
}

func (tx *recordingTx) Commit(ctx context.Context) error {
	tx.record("commit", "COMMIT", ctx, nil)
	if tx.afterCommit != nil {
		tx.afterCommit()
	}
	return tx.commitErr
}

func (tx *recordingTx) Rollback(ctx context.Context) error {
	tx.record("rollback", "ROLLBACK", ctx, nil)
	return nil
}

type recordingBeginner struct {
	calls *[]recordedTxCall
	tx    pgx.Tx
	err   error
}

func (b *recordingBeginner) Begin(ctx context.Context) (pgx.Tx, error) {
	deadline, hasDeadline := ctx.Deadline()
	*b.calls = append(*b.calls, recordedTxCall{kind: "begin", ctxErr: ctx.Err(), hasDeadline: hasDeadline, deadline: deadline})
	return b.tx, b.err
}

func recordedCallKinds(calls []recordedTxCall) []string {
	out := make([]string, 0, len(calls))
	for _, call := range calls {
		out = append(out, call.kind)
	}
	return out
}

func newRecordingTx(calls *[]recordedTxCall) *recordingTx {
	return &recordingTx{calls: calls, execErrors: map[string]error{}}
}

func TestTenantTransactionSetsStatementTimeoutBeforeCallback(t *testing.T) {
	var calls []recordedTxCall
	tx := newRecordingTx(&calls)
	beginner := &recordingBeginner{calls: &calls, tx: tx}
	d := &DB{queryTimeout: 1500 * time.Millisecond}
	err := d.withTenantOn(context.Background(), beginner, "tenant-123", func(pgx.Tx) error {
		calls = append(calls, recordedTxCall{kind: "callback"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(recordedCallKinds(calls), ","); got != "begin,exec,exec,callback,commit" {
		t.Fatalf("urutan tenant salah: %s", got)
	}
	if calls[1].sql != statementTimeoutSQL || len(calls[1].args) != 1 || calls[1].args[0] != "1500ms" {
		t.Fatalf("statement_timeout tenant tidak diterapkan lebih dulu: %+v", calls[1])
	}
	if !strings.Contains(calls[2].sql, "app.tenant_id") || calls[2].args[0] != "tenant-123" {
		t.Fatalf("tenant GUC harus setelah statement_timeout: %+v", calls[2])
	}
	for _, index := range []int{0, 1, 2, len(calls) - 1} {
		if !calls[index].hasDeadline {
			t.Errorf("call %s tidak memakai derived query timeout", calls[index].kind)
		}
	}
}

func TestAdminTransactionSetsStatementTimeoutBeforeCallback(t *testing.T) {
	var calls []recordedTxCall
	tx := newRecordingTx(&calls)
	beginner := &recordingBeginner{calls: &calls, tx: tx}
	d := &DB{queryTimeout: 2 * time.Second}
	err := d.withAdminTxOn(context.Background(), beginner, func(pgx.Tx) error {
		calls = append(calls, recordedTxCall{kind: "callback"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(recordedCallKinds(calls), ","); got != "begin,exec,callback,commit" {
		t.Fatalf("urutan admin salah: %s", got)
	}
	if calls[1].sql != statementTimeoutSQL || calls[1].args[0] != "2000ms" {
		t.Fatalf("statement_timeout admin tidak diterapkan sebelum callback: %+v", calls[1])
	}
}

func TestTransactionTimeoutCanRemainDisabled(t *testing.T) {
	var calls []recordedTxCall
	tx := newRecordingTx(&calls)
	beginner := &recordingBeginner{calls: &calls, tx: tx}
	d := &DB{}
	if err := d.withAdminTxOn(context.Background(), beginner, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if call.sql == statementTimeoutSQL {
			t.Fatal("queryTimeout<=0 harus mempertahankan perilaku timeout disabled")
		}
	}
}

func TestStatementTimeoutValueBoundsPostgresGUC(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		want    string
	}{
		{0, "0ms"},
		{500 * time.Microsecond, "1ms"},
		{1500 * time.Millisecond, "1500ms"},
		{time.Duration(1<<63 - 1), "2147483647ms"},
	} {
		if got := statementTimeoutValue(tc.timeout); got != tc.want {
			t.Errorf("statementTimeoutValue(%v) = %q, want %q", tc.timeout, got, tc.want)
		}
	}
}

func TestCallbackCancellationRollbackUsesIndependentBudget(t *testing.T) {
	var calls []recordedTxCall
	tx := newRecordingTx(&calls)
	beginner := &recordingBeginner{calls: &calls, tx: tx}
	d := &DB{queryTimeout: time.Minute}
	ctx, cancel := context.WithCancel(context.Background())
	callbackErr := errors.New("callback failed")
	err := d.withAdminTxOn(ctx, beginner, func(pgx.Tx) error {
		cancel()
		return callbackErr
	})
	if !errors.Is(err, callbackErr) {
		t.Fatalf("error callback hilang: %v", err)
	}
	last := calls[len(calls)-1]
	if last.kind != "rollback" {
		t.Fatalf("callback error harus rollback, calls=%v", recordedCallKinds(calls))
	}
	if last.ctxErr != nil || !last.hasDeadline {
		t.Fatalf("rollback mewarisi context mati/tanpa budget: %+v", last)
	}
	if remaining := time.Until(last.deadline); remaining <= 0 || remaining > 5*time.Second {
		t.Fatalf("budget rollback tidak independen/bounded: %v", remaining)
	}
}

func TestCommitErrorAlsoGetsIndependentRollbackCleanup(t *testing.T) {
	var calls []recordedTxCall
	tx := newRecordingTx(&calls)
	beginner := &recordingBeginner{calls: &calls, tx: tx}
	d := &DB{queryTimeout: time.Minute}
	ctx, cancel := context.WithCancel(context.Background())
	commitErr := errors.New("commit result unknown")
	tx.commitErr = commitErr
	tx.afterCommit = cancel
	err := d.withAdminTxOn(ctx, beginner, func(pgx.Tx) error {
		calls = append(calls, recordedTxCall{kind: "callback"})
		return nil
	})
	if !errors.Is(err, commitErr) {
		t.Fatalf("error commit hilang: %v", err)
	}
	if got := strings.Join(recordedCallKinds(calls), ","); got != "begin,exec,callback,commit,rollback" {
		t.Fatalf("cleanup commit salah: %s", got)
	}
	last := calls[len(calls)-1]
	if last.kind != "rollback" || last.ctxErr != nil || !last.hasDeadline {
		t.Fatalf("rollback setelah commit error tidak independen: %+v", last)
	}
}

func TestStatementTimeoutFailureRollsBackWithoutCallback(t *testing.T) {
	var calls []recordedTxCall
	tx := newRecordingTx(&calls)
	setErr := errors.New("set GUC failed")
	tx.execErrors[statementTimeoutSQL] = setErr
	beginner := &recordingBeginner{calls: &calls, tx: tx}
	d := &DB{queryTimeout: time.Second}
	called := false
	err := d.withAdminTxOn(context.Background(), beginner, func(pgx.Tx) error {
		called = true
		return nil
	})
	if !errors.Is(err, setErr) || called {
		t.Fatalf("error setting timeout harus menghentikan callback: err=%v called=%v", err, called)
	}
	if got := strings.Join(recordedCallKinds(calls), ","); got != "begin,exec,rollback" {
		t.Fatalf("cleanup setting timeout salah: %s", got)
	}
}
