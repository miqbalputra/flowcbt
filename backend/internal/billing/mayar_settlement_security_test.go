package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const mayarTestSecret = "unit-test-only-mayar-secret"

func mayarTestSignature(body string) string {
	mac := hmac.New(sha256.New, []byte(mayarTestSecret))
	_, _ = mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func runMayarTestRequest(processor mayarWebhookProcessor, body, signature string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/payment/mayar", strings.NewReader(body))
	if signature != "" {
		req.Header.Set("X-Callback-Signature", signature)
	}
	rr := httptest.NewRecorder()
	serveMayarWebhook(rr, req, processor)
	return rr
}

type mayarSettleCall struct {
	orderID   string
	provider  string
	amountIDR *int
}

type fakeMayarWebhookProcessor struct {
	settleCalls []mayarSettleCall
	settle      func(context.Context, string, string, *int) error
	updateCalls []string
}

func (p *fakeMayarWebhookProcessor) applyPurchaseForProvider(ctx context.Context, orderID, provider string, amountIDR *int) error {
	var amountCopy *int
	if amountIDR != nil {
		value := *amountIDR
		amountCopy = &value
	}
	p.settleCalls = append(p.settleCalls, mayarSettleCall{orderID: orderID, provider: provider, amountIDR: amountCopy})
	if p.settle != nil {
		return p.settle(ctx, orderID, provider, amountIDR)
	}
	return nil
}

func (p *fakeMayarWebhookProcessor) updatePaymentStatus(_ context.Context, orderID, provider, status string) error {
	p.updateCalls = append(p.updateCalls, orderID+":"+provider+":"+status)
	return nil
}

func mayarPurchaseRows(status, kind string, quota any, amount int) []fakePurchaseRow {
	return []fakePurchaseRow{
		{values: []any{"pay-1", "tenant-1", "plan-1", status, "mayar", amount}},
		{values: []any{kind, nil, quota}},
	}
}

func mayarProcessorUsingTx(tx *fakePurchaseTx) *fakeMayarWebhookProcessor {
	processor := &fakeMayarWebhookProcessor{}
	processor.settle = func(ctx context.Context, orderID, provider string, amountIDR *int) error {
		return applyPurchaseTx(ctx, tx, orderID, purchaseScope{provider: provider, amountIDR: amountIDR})
	}
	return processor
}

func TestSignedMayarPaidPassesNonNilExactAmount(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	tests := []struct {
		name string
		body string
	}{
		{
			name: "payload resmi dengan currency IDR",
			body: `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":"IDR"}}`,
		},
		{
			name: "kontrak Mayar IDR tanpa field currency",
			body: `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000}}`,
		},
		{
			name: "payload flat legacy tetap membutuhkan amount",
			body: `{"order_id":"order-1","status":"PAID","amount":40000,"currency":"IDR"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tx := &fakePurchaseTx{rows: mayarPurchaseRows("pending", "monthly", nil, 40000)}
			processor := mayarProcessorUsingTx(tx)
			rr := runMayarTestRequest(processor, tc.body, mayarTestSignature(tc.body))
			if rr.Code != http.StatusOK {
				t.Fatalf("paid sah harus diterima: code=%d body=%s", rr.Code, rr.Body.String())
			}
			if !tx.committed || tx.rolledBack || len(tx.execs) != 4 {
				t.Fatalf("settlement exact harus commit atomik: committed=%v rollback=%v execs=%d",
					tx.committed, tx.rolledBack, len(tx.execs))
			}
			if len(processor.settleCalls) != 1 {
				t.Fatalf("settle calls=%d, mau 1", len(processor.settleCalls))
			}
			call := processor.settleCalls[0]
			if call.orderID != "order-1" || call.provider != "mayar" || call.amountIDR == nil || *call.amountIDR != 40000 {
				t.Fatalf("scope settlement salah: %+v", call)
			}
		})
	}
}

func TestSignedMayarPaidAmountMismatchNeverSettles(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	tests := []struct {
		name          string
		storedStatus  string
		payloadAmount int
	}{
		{name: "nominal lebih kecil", storedStatus: "pending", payloadAmount: 10000},
		{name: "nominal lebih besar juga tidak exact", storedStatus: "pending", payloadAmount: 50000},
		{name: "replay paid dengan nominal berbeda", storedStatus: "paid", payloadAmount: 10000},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":%d,"currency":"IDR"}}`, tc.payloadAmount)
			tx := &fakePurchaseTx{rows: mayarPurchaseRows(tc.storedStatus, "monthly", nil, 40000)}
			processor := mayarProcessorUsingTx(tx)
			rr := runMayarTestRequest(processor, body, mayarTestSignature(body))
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "AMOUNT_MISMATCH") {
				t.Fatalf("amount mismatch harus 400: code=%d body=%s", rr.Code, rr.Body.String())
			}
			if len(tx.execs) != 0 || tx.committed || !tx.rolledBack {
				t.Fatalf("order tidak boleh settled: execs=%d committed=%v rollback=%v", len(tx.execs), tx.committed, tx.rolledBack)
			}
			if len(processor.settleCalls) != 1 || processor.settleCalls[0].amountIDR == nil ||
				*processor.settleCalls[0].amountIDR != tc.payloadAmount {
				t.Fatalf("amount payload harus diteruskan untuk exact check: %+v", processor.settleCalls)
			}
		})
	}
}

func TestSignedMayarPaidRejectsInvalidAmountAndCurrencyBeforeSettlement(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	tests := []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name:     "currency mismatch",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":"USD"}}`,
			wantCode: "CURRENCY_MISMATCH",
		},
		{
			name:     "currency kosong",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":""}}`,
			wantCode: "CURRENCY_MISMATCH",
		},
		{
			name:     "currency root bertentangan",
			body:     `{"event":"payment.received","currency":"USD","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":"IDR"}}`,
			wantCode: "CURRENCY_MISMATCH",
		},
		{
			name:     "amount hilang",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","currency":"IDR"}}`,
			wantCode: "AMOUNT_INVALID",
		},
		{
			name:     "amount null",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":null}}`,
			wantCode: "AMOUNT_INVALID",
		},
		{
			name:     "amount negatif",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":-1}}`,
			wantCode: "AMOUNT_INVALID",
		},
		{
			name:     "amount pecahan bukan integer kontrak",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000.5}}`,
			wantCode: "BAD_REQUEST",
		},
		{
			name:     "amount string bukan integer kontrak",
			body:     `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":"40000"}}`,
			wantCode: "BAD_REQUEST",
		},
		{
			name:     "amount root dan data bertentangan",
			body:     `{"event":"payment.received","amount":40000,"data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":10000}}`,
			wantCode: "AMOUNT_MISMATCH",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			processor := &fakeMayarWebhookProcessor{}
			rr := runMayarTestRequest(processor, tc.body, mayarTestSignature(tc.body))
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), tc.wantCode) {
				t.Fatalf("payload invalid harus ditolak %s: code=%d body=%s", tc.wantCode, rr.Code, rr.Body.String())
			}
			if len(processor.settleCalls) != 0 || len(processor.updateCalls) != 0 {
				t.Fatalf("payload invalid tidak boleh menyentuh settlement: settle=%+v update=%+v",
					processor.settleCalls, processor.updateCalls)
			}
		})
	}
}

func TestMayarPublicWebhookRejectsEmptyAndWrongSignature(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	body := `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":"IDR"}}`
	for _, tc := range []struct {
		name      string
		signature string
	}{
		{name: "signature kosong"},
		{name: "signature salah", signature: "0000"},
		{name: "signature untuk body lain", signature: mayarTestSignature(`{}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			processor := &fakeMayarWebhookProcessor{}
			rr := runMayarTestRequest(processor, body, tc.signature)
			if rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), "SIGNATURE_INVALID") {
				t.Fatalf("signature invalid harus 401: code=%d body=%s", rr.Code, rr.Body.String())
			}
			if len(processor.settleCalls) != 0 || len(processor.updateCalls) != 0 {
				t.Fatalf("signature invalid tidak boleh menyentuh DB: %+v", processor)
			}
		})
	}
}

func TestSignedMayarPaidReplayHasNoAdditionalEffects(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	body := `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":"IDR"}}`
	firstTx := &fakePurchaseTx{rows: mayarPurchaseRows("pending", "monthly", nil, 40000)}
	replayTx := &fakePurchaseTx{rows: mayarPurchaseRows("paid", "monthly", nil, 40000)}
	txs := []*fakePurchaseTx{firstTx, replayTx}
	processor := &fakeMayarWebhookProcessor{}
	settleIndex := 0
	processor.settle = func(ctx context.Context, orderID, provider string, amountIDR *int) error {
		if settleIndex >= len(txs) {
			return fmt.Errorf("settlement tak terduga ke-%d", settleIndex+1)
		}
		tx := txs[settleIndex]
		settleIndex++
		return applyPurchaseTx(ctx, tx, orderID, purchaseScope{provider: provider, amountIDR: amountIDR})
	}

	for attempt := 1; attempt <= 2; attempt++ {
		rr := runMayarTestRequest(processor, body, mayarTestSignature(body))
		if rr.Code != http.StatusOK {
			t.Fatalf("replay sah attempt %d harus sukses idempoten: code=%d body=%s", attempt, rr.Code, rr.Body.String())
		}
	}
	if settleIndex != 2 || !firstTx.committed || !replayTx.committed {
		t.Fatalf("dua request harus memakai boundary transaksi: index=%d first=%+v replay=%+v", settleIndex, firstTx, replayTx)
	}
	if len(replayTx.execs) != 0 || len(replayTx.queries) != 1 {
		t.Fatalf("replay paid harus no-op: execs=%d queries=%d", len(replayTx.execs), len(replayTx.queries))
	}
	subscriptionInserts := 0
	for _, tx := range txs {
		for _, exec := range tx.execs {
			if strings.Contains(exec.query, "INSERT INTO subscriptions") {
				subscriptionInserts++
			}
		}
	}
	if subscriptionInserts != 1 {
		t.Fatalf("subscription harus dibuat tepat sekali, dapat %d", subscriptionInserts)
	}
}

func TestSignedMayarSettlementRollsBackLateFailure(t *testing.T) {
	t.Setenv("MAYAR_WEBHOOK_SECRET", mayarTestSecret)
	body := `{"event":"payment.received","data":{"external_id":"order-1","status":"SUCCESS","transactionStatus":"paid","amount":40000,"currency":"IDR"}}`
	tx := &fakePurchaseTx{
		rows:       mayarPurchaseRows("pending", "per_exam", 3, 40000),
		failExecOn: "UPDATE tenants",
	}
	processor := mayarProcessorUsingTx(tx)
	rr := runMayarTestRequest(processor, body, mayarTestSignature(body))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("kegagalan akhir harus 500: code=%d body=%s", rr.Code, rr.Body.String())
	}
	if tx.committed || !tx.rolledBack {
		t.Fatalf("payment/subscription/kredit/tenant harus satu rollback: committed=%v rollback=%v", tx.committed, tx.rolledBack)
	}
	if len(tx.execs) != 5 || !strings.Contains(tx.execs[len(tx.execs)-1].query, "UPDATE tenants") {
		t.Fatalf("kegagalan harus terjadi setelah seluruh efek sebelumnya: %+v", tx.execs)
	}
}
