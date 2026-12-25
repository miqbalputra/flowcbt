package billing

import (
	"context"
	"crypto/sha512"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/ctxinfo"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakePurchaseRow struct {
	values []any
	err    error
}

func (r fakePurchaseRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination %d != values %d", len(dest), len(r.values))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			v, ok := r.values[i].(string)
			if !ok {
				return fmt.Errorf("kolom %d bukan string", i)
			}
			*d = v
		case *int:
			v, ok := r.values[i].(int)
			if !ok {
				return fmt.Errorf("kolom %d bukan int", i)
			}
			*d = v
		case **int:
			if r.values[i] == nil {
				*d = nil
				continue
			}
			v, ok := r.values[i].(int)
			if !ok {
				return fmt.Errorf("kolom %d bukan *int", i)
			}
			*d = &v
		default:
			return fmt.Errorf("tipe scan kolom %d tidak didukung %T", i, dest[i])
		}
	}
	return nil
}

type recordedPurchaseQuery struct {
	query string
	args  []any
}

type fakePurchaseTx struct {
	rows        []fakePurchaseRow
	queryIndex  int
	queries     []recordedPurchaseQuery
	execs       []recordedPurchaseQuery
	failExecOn  string
	committed   bool
	rolledBack  bool
	commitError error
}

func (f *fakePurchaseTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	f.queries = append(f.queries, recordedPurchaseQuery{query: query, args: append([]any(nil), args...)})
	idx := f.queryIndex
	f.queryIndex++
	if idx >= len(f.rows) {
		return fakePurchaseRow{err: fmt.Errorf("query row tak terduga: %s", query)}
	}
	return f.rows[idx]
}

func (f *fakePurchaseTx) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	f.execs = append(f.execs, recordedPurchaseQuery{query: query, args: append([]any(nil), args...)})
	if f.failExecOn != "" && strings.Contains(strings.ToUpper(query), strings.ToUpper(f.failExecOn)) {
		return pgconn.CommandTag{}, errors.New("forced exec failure")
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (f *fakePurchaseTx) Commit(context.Context) error {
	if f.commitError != nil {
		return f.commitError
	}
	f.committed = true
	return nil
}

func (f *fakePurchaseTx) Rollback(context.Context) error {
	if !f.committed {
		f.rolledBack = true
	}
	return nil
}

func pendingPurchaseRows(kind string, quota any) []fakePurchaseRow {
	return []fakePurchaseRow{
		{values: []any{"pay-1", "tenant-1", "plan-1", "pending", "midtrans", 40000}},
		{values: []any{kind, nil, quota}},
	}
}

func TestApplyPurchaseTxAtomicAndTenantScoped(t *testing.T) {
	tx := &fakePurchaseTx{rows: pendingPurchaseRows("per_exam", 3)}
	amount := 40000
	err := applyPurchaseTx(context.Background(), tx, "order-1", purchaseScope{
		tenantID: "tenant-1", provider: "midtrans", amountIDR: &amount,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tx.committed || tx.rolledBack {
		t.Fatalf("transaksi sukses harus commit tanpa rollback: committed=%v rollback=%v", tx.committed, tx.rolledBack)
	}
	if len(tx.queries) != 2 || len(tx.queries[0].args) != 3 {
		t.Fatalf("query payment/plan tidak sesuai: %+v", tx.queries)
	}
	args := tx.queries[0].args
	if args[0] != "order-1" || args[1] != "tenant-1" || args[2] != "midtrans" {
		t.Errorf("scope order/tenant/provider salah: %#v", args)
	}
	if !strings.Contains(tx.queries[0].query, "FOR UPDATE") || !strings.Contains(tx.queries[0].query, "tenant_id::text=$2::text") {
		t.Errorf("payment harus dikunci dan di-scope tenant: %s", tx.queries[0].query)
	}
	if len(tx.execs) != 5 { // payment, expire subscription, insert subscription, kredit, tenant
		t.Fatalf("jumlah perubahan atomik = %d, mau 5: %+v", len(tx.execs), tx.execs)
	}
	joined := ""
	for _, q := range tx.execs {
		joined += q.query + "\n"
	}
	for _, fragment := range []string{"UPDATE payments", "UPDATE subscriptions", "INSERT INTO subscriptions", "INSERT INTO exam_credits", "UPDATE tenants"} {
		if !strings.Contains(joined, fragment) {
			t.Errorf("transaksi tidak memuat %s", fragment)
		}
	}
}

func TestApplyPurchaseTxRollsBackAllEffectsOnFailure(t *testing.T) {
	tx := &fakePurchaseTx{rows: pendingPurchaseRows("monthly", nil), failExecOn: "INSERT INTO subscriptions"}
	err := applyPurchaseTx(context.Background(), tx, "order-1", purchaseScope{tenantID: "tenant-1"})
	if err == nil {
		t.Fatal("kegagalan insert subscription harus dikembalikan")
	}
	if tx.committed || !tx.rolledBack {
		t.Fatalf("kegagalan harus rollback tanpa commit: committed=%v rollback=%v", tx.committed, tx.rolledBack)
	}
	if len(tx.execs) != 3 {
		t.Fatalf("eksekusi sebelum rollback tidak tercatat lengkap: %+v", tx.execs)
	}
}

func TestApplyPurchaseTxPaidReplayHasNoSideEffects(t *testing.T) {
	tx := &fakePurchaseTx{rows: []fakePurchaseRow{
		{values: []any{"pay-1", "tenant-1", "plan-1", "paid", "midtrans", 40000}},
	}}
	if err := applyPurchaseTx(context.Background(), tx, "order-1", purchaseScope{tenantID: "tenant-1", provider: "midtrans"}); err != nil {
		t.Fatal(err)
	}
	if !tx.committed || len(tx.execs) != 0 || len(tx.queries) != 1 {
		t.Fatalf("replay paid harus no-op: committed=%v execs=%d queries=%d", tx.committed, len(tx.execs), len(tx.queries))
	}
}

func TestApplyPurchaseTxRejectsCrossTenantAndAmountMismatch(t *testing.T) {
	t.Run("lintas tenant", func(t *testing.T) {
		tx := &fakePurchaseTx{rows: []fakePurchaseRow{{err: pgx.ErrNoRows}}}
		err := applyPurchaseTx(context.Background(), tx, "order-1", purchaseScope{tenantID: "tenant-lain"})
		if !errors.Is(err, errPaymentNotFound) {
			t.Fatalf("order lintas tenant harus 404 generik, dapat %v", err)
		}
		if len(tx.queries[0].args) != 3 || tx.queries[0].args[1] != "tenant-lain" || len(tx.execs) != 0 || !tx.rolledBack {
			t.Fatalf("scope/rollback lintas tenant salah: %+v", tx)
		}
	})

	t.Run("amount mismatch", func(t *testing.T) {
		tx := &fakePurchaseTx{rows: []fakePurchaseRow{
			{values: []any{"pay-1", "tenant-1", "plan-1", "pending", "midtrans", 10000}},
		}}
		amount := 40000
		err := applyPurchaseTx(context.Background(), tx, "order-1", purchaseScope{provider: "midtrans", amountIDR: &amount})
		if err == nil || !strings.Contains(err.Error(), "Nilai pembayaran") {
			t.Fatalf("amount mismatch harus ditolak: %v", err)
		}
		if len(tx.execs) != 0 || !tx.rolledBack || tx.committed {
			t.Fatalf("amount mismatch tidak boleh menerapkan purchase: %+v", tx)
		}
	})
}

func TestSimulatePayDisabledInProduction(t *testing.T) {
	const secret = "simulate-pay-test-secret"
	cfg := &config.Config{Env: "production", JWTSecret: secret}
	m := Init(app.New(cfg, nil))
	claims := &auth.Claims{UserID: "owner-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	req := httptest.NewRequest(http.MethodPost, "/billing/simulate-pay", strings.NewReader(`{"order_id":"order-1"}`)).
		WithContext(ctxinfo.WithClaims(context.Background(), claims))
	rr := httptest.NewRecorder()
	m.simulatePay(rr, req)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "SIMULATE_PAY_DISABLED") {
		t.Fatalf("handler production harus fail-closed, code=%d body=%s", rr.Code, rr.Body.String())
	}

	// Route juga tidak di-mount, bukan hanya disembunyikan di handler.
	r := chi.NewRouter()
	m.Routes(r)
	tok, err := auth.SignAccessToken(secret, claims, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/billing/simulate-pay", strings.NewReader(`{"order_id":"order-1"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("route simulasi production harus absent (404), dapat %d", rr.Code)
	}
}

func TestSimulatePayValidatesOrderBeforeDB(t *testing.T) {
	m := Init(app.New(&config.Config{Env: "development"}, nil))
	claims := &auth.Claims{UserID: "owner-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	req := httptest.NewRequest(http.MethodPost, "/billing/simulate-pay", strings.NewReader(`{}`)).
		WithContext(ctxinfo.WithClaims(context.Background(), claims))
	rr := httptest.NewRecorder()
	m.simulatePay(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "VALIDATION") {
		t.Fatalf("order_id kosong harus gagal validasi sebelum DB: %d %s", rr.Code, rr.Body.String())
	}
}

func TestMidtransEmptyServerKeyAlwaysRejected(t *testing.T) {
	t.Setenv("MIDTRANS_SERVER_KEY", "")
	m := Init(app.New(&config.Config{Env: "development"}, nil))
	body := `{"order_id":"order-1","status_code":"200","gross_amount":"40000.00","transaction_status":"settlement","signature_key":"` +
		fmt.Sprintf("%x", sha512.Sum512([]byte("order-1"+"200"+"40000.00"))) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/webhooks/payment/midtrans", strings.NewReader(body))
	rr := httptest.NewRecorder()
	// DB nil: signature yang valid dengan kunci kosong harus tetap ditolak sebelum DB.
	m.webhookMidtrans(rr, req)
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "WEBHOOK_NOT_CONFIGURED") {
		t.Fatalf("kunci kosong harus fail-closed, code=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestMayarStatusMapping(t *testing.T) {
	cases := map[string]string{
		"PAID":                         "paid",
		"paid":                         "paid",
		"SETTLED":                      "paid",
		"EXPIRED":                      "expired",
		"FAILED":                       "failed",
		"CANCELLED":                    "failed",
		"CHALLENGE":                    "challenge",
		"PENDING":                      "pending",
		"PENDING_WAITING_PAYMENT":      "pending",
		"PENDING_WAITING_CONFIRMATION": "pending",
	}
	for input, want := range cases {
		if got := mayarStatusKenali(input); got != want {
			t.Errorf("mayarStatusKenali(%q)=%q, mau %q", input, got, want)
		}
	}
}

func TestMayarPaymentStatusRequiresFinalEvent(t *testing.T) {
	tests := []struct {
		name              string
		event             string
		status            string
		transactionStatus string
		official          bool
		want              string
	}{
		{"legacy flat paid", "", "PAID", "", false, "paid"},
		{"official paid", "payment.received", "SUCCESS", "paid", true, "paid"},
		{"reminder bukan paid", "payment.reminder", "PAID", "paid", true, "pending"},
		{"transaction masih pending", "payment.received", "SUCCESS", "pending", true, "pending"},
		{"nested tanpa event tidak menggrant", "", "PAID", "paid", true, "pending"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mayarPaymentStatus(tc.event, tc.status, tc.transactionStatus, tc.official); got != tc.want {
				t.Fatalf("mayarPaymentStatus()=%q, mau %q", got, tc.want)
			}
		})
	}
}

func TestParseMidtransAmountIDR(t *testing.T) {
	for input, want := range map[string]int{"40000": 40000, "40000.00": 40000, "0.00": 0} {
		got, ok := parseMidtransAmountIDR(input)
		if !ok || got != want {
			t.Errorf("parseMidtransAmountIDR(%q)=%d,%v; mau %d,true", input, got, ok, want)
		}
	}
	for _, input := range []string{"", "abc", "10.01", "-1", "1.2.3"} {
		if _, ok := parseMidtransAmountIDR(input); ok {
			t.Errorf("amount %q seharusnya ditolak", input)
		}
	}
}

func TestApplyPurchaseForProviderRejectsNilAmountBeforeDB(t *testing.T) {
	m := Init(app.New(&config.Config{Env: "test"}, nil))
	err := m.applyPurchaseForProvider(context.Background(), "order-1", "mayar", nil)
	if err == nil || !strings.Contains(err.Error(), "Nominal pembayaran") {
		t.Fatalf("amountIDR=nil harus fail-closed sebelum DB, dapat %v", err)
	}
}
