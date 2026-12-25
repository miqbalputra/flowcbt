package billing

// webhooks.go — callback payment gateway (tanpa auth; verifikasi signature).
//
// Midtrans: SHA512(order_id + status_code + gross_amount + SERVER_KEY).
// Mayar: HMAC-SHA256 body mentah dengan MAYAR_WEBHOOK_SECRET. Keduanya
// menerapkan pembelian melalui transaksi atomik/idempoten di purchase.go.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"flowcbt/backend/internal/httpx"
)

// midtransServerKey membaca SERVER_KEY Midtrans dari environment.
func midtransServerKey() string { return strings.TrimSpace(os.Getenv("MIDTRANS_SERVER_KEY")) }

// konstanEq membandingkan dua string secara konstan-waktu (anti timing-attack).
func konstanEq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// statusKenali memetakan transaction_status Midtrans → status internal.
func statusKenali(transactionStatus string) string {
	switch strings.ToLower(strings.TrimSpace(transactionStatus)) {
	case "settlement", "capture":
		return "paid"
	case "expire", "expired":
		return "expired"
	case "deny", "cancel", "cancelled", "canceled", "failed":
		return "failed"
	default:
		return "pending"
	}
}

// mayarStatusKenali memetakan status Mayar secara terpisah. Mayar memakai
// uppercase/underscore, sehingga tidak boleh dilempar ke mapper Midtrans.
func mayarStatusKenali(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "PAID", "SETTLED", "SETTLEMENT", "SUCCESS", "CAPTURE":
		return "paid"
	case "EXPIRED", "EXPIRE":
		return "expired"
	case "FAILED", "FAIL", "DENIED", "DENY", "CANCELLED", "CANCELED", "CANCEL":
		return "failed"
	case "CHALLENGE", "PENDING_CHALLENGE":
		return "challenge"
	case "PENDING", "PENDING_WAITING_PAYMENT", "PENDING_WAITING_CONFIRMATION",
		"WAITING_PAYMENT", "WAITING_CONFIRMATION", "CREATED", "NEW":
		return "pending"
	default:
		return "pending"
	}
}

// mayarPaymentStatus mencegah event reminder/notifikasi non-final menggrant
// akses. Pada payload resmi, paid hanya berlaku untuk payment.received dan
// transactionStatus (bila ada) juga harus menyatakan paid.
func mayarPaymentStatus(event, status, transactionStatus string, officialPayload bool) string {
	internal := mayarStatusKenali(status)
	if internal != "paid" || !officialPayload {
		return internal
	}
	if !strings.EqualFold(strings.TrimSpace(event), "payment.received") {
		return "pending"
	}
	if strings.TrimSpace(transactionStatus) != "" && mayarStatusKenali(transactionStatus) != "paid" {
		return "pending"
	}
	return "paid"
}

func parseMidtransAmountIDR(raw string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) == 0 || len(parts) > 2 || parts[0] == "" {
		return 0, false
	}
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || whole < 0 || int64(int(whole)) != whole {
		return 0, false
	}
	if len(parts) == 2 && strings.Trim(parts[1], "0") != "" {
		return 0, false // amount IDR harus berupa bilangan bulat
	}
	return int(whole), true
}

// webhookMidtrans — POST /webhooks/payment/midtrans.
func (m *Module) webhookMidtrans(w http.ResponseWriter, r *http.Request) {
	serverKey := midtransServerKey()
	if serverKey == "" {
		// Jangan pernah menghitung signature dengan kunci kosong: kunci publik/
		// kosong akan membuat siapa pun dapat memalsukan callback paid.
		slog.Error("webhook midtrans ditolak: MIDTRANS_SERVER_KEY tidak diset")
		httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "WEBHOOK_NOT_CONFIGURED",
			"Verifikasi webhook Midtrans belum dikonfigurasi; notifikasi ditolak"))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body tidak terbaca"))
		return
	}
	var notif struct {
		OrderID           string `json:"order_id"`
		StatusCode        string `json:"status_code"`
		GrossAmount       string `json:"gross_amount"`
		SignatureKey      string `json:"signature_key"`
		TransactionStatus string `json:"transaction_status"`
		FraudStatus       string `json:"fraud_status"`
		PaymentType       string `json:"payment_type"`
	}
	if err := json.Unmarshal(body, &notif); err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body tidak valid"))
		return
	}
	if strings.TrimSpace(notif.OrderID) == "" || strings.TrimSpace(notif.StatusCode) == "" ||
		strings.TrimSpace(notif.GrossAmount) == "" || strings.TrimSpace(notif.TransactionStatus) == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Field notifikasi Midtrans tidak lengkap"))
		return
	}
	want := fmt.Sprintf("%x", sha512.Sum512([]byte(
		notif.OrderID+notif.StatusCode+notif.GrossAmount+serverKey)))
	if strings.TrimSpace(notif.SignatureKey) == "" || !konstanEq(strings.TrimSpace(notif.SignatureKey), want) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "SIGNATURE_INVALID",
			"Tanda tangan webhook tidak valid"))
		return
	}
	amountIDR, ok := parseMidtransAmountIDR(notif.GrossAmount)
	if !ok {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "AMOUNT_INVALID", "gross_amount tidak valid"))
		return
	}

	internalStatus := statusKenali(notif.TransactionStatus)
	if strings.EqualFold(strings.TrimSpace(notif.TransactionStatus), "capture") {
		// Capture kartu kredit baru final bila Midtrans menyatakan accept.
		switch strings.ToLower(strings.TrimSpace(notif.FraudStatus)) {
		case "accept":
			internalStatus = "paid"
		case "challenge":
			internalStatus = "challenge"
		default:
			internalStatus = "pending"
		}
	}
	switch internalStatus {
	case "paid":
		if err := m.applyPurchaseForProvider(r.Context(), notif.OrderID, "midtrans", &amountIDR); err != nil {
			httpx.Error(w, err)
			return
		}
	case "expired", "failed", "challenge":
		if err := m.updatePaymentStatus(r.Context(), notif.OrderID, "midtrans", internalStatus); err != nil {
			httpx.Error(w, err)
			return
		}
	}
	httpx.OK(w, map[string]any{"ok": true})
}

// mayarWebhookData mengikuti kontrak webhook Mayar: amount adalah JSON integer.
// Mayar merupakan payment rail IDR; currency tidak selalu disertakan pada payload,
// tetapi bila ada nilainya wajib IDR agar mismatch tidak pernah diabaikan.
type mayarWebhookData struct {
	ID                string  `json:"id"`
	ExternalID        string  `json:"external_id"`
	OrderID           string  `json:"order_id"`
	Status            string  `json:"status"`
	TransactionStatus string  `json:"transactionStatus"`
	Amount            *int    `json:"amount"`
	Currency          *string `json:"currency"`
}

type mayarWebhookPayload struct {
	ExternalID        string            `json:"external_id"`
	OrderID           string            `json:"order_id"`
	Status            string            `json:"status"`
	TransactionStatus string            `json:"transactionStatus"`
	Event             string            `json:"event"`
	Amount            *int              `json:"amount"`
	Currency          *string           `json:"currency"`
	Data              *mayarWebhookData `json:"data"`
}

// mayarWebhookProcessor adalah boundary settlement yang dapat diuji tanpa pool
// atau request ke provider. *Module mengimplementasikannya dengan transaksi DB.
type mayarWebhookProcessor interface {
	applyPurchaseForProvider(ctx context.Context, orderID, provider string, amountIDR *int) error
	updatePaymentStatus(ctx context.Context, orderID, provider, status string) error
}

// webhookMayar — POST /webhooks/payment/mayar. Route ini selalu publik dan
// karena itu SELALU wajib HMAC pada setiap environment, termasuk development.
// Mode tanpa signature hanya tersedia melalui simulate-pay owner di development.
func (m *Module) webhookMayar(w http.ResponseWriter, r *http.Request) {
	serveMayarWebhook(w, r, m)
}

func serveMayarWebhook(w http.ResponseWriter, r *http.Request, processor mayarWebhookProcessor) {
	secret := strings.TrimSpace(os.Getenv("MAYAR_WEBHOOK_SECRET"))
	if secret == "" {
		slog.Error("webhook publik mayar ditolak: MAYAR_WEBHOOK_SECRET wajib di-set", "remote", r.RemoteAddr)
		httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "WEBHOOK_NOT_CONFIGURED",
			"Verifikasi webhook belum dikonfigurasi; notifikasi ditolak"))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body tidak terbaca"))
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	got := strings.TrimSpace(r.Header.Get("X-Callback-Signature"))
	if got == "" || !konstanEq(want, got) {
		httpx.Error(w, httpx.NewErr(http.StatusUnauthorized, "SIGNATURE_INVALID",
			"Tanda tangan webhook tidak valid"))
		return
	}
	if err := processMayarWebhook(r.Context(), body, processor); err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"ok": true})
}

// mayarPaidAmountIDR menolak amount hilang/null/negatif dan currency non-IDR.
// Pointer amount memastikan paid tidak pernah lagi meneruskan amountIDR=nil.
func mayarPaidAmountIDR(p *mayarWebhookPayload, officialPayload bool) (int, error) {
	amount := p.Amount
	currency := p.Currency
	if officialPayload {
		if p.Data == nil {
			return 0, httpx.NewErr(http.StatusBadRequest, "AMOUNT_INVALID", "Data amount Mayar wajib ada")
		}
		if p.Amount != nil && p.Data.Amount != nil && *p.Amount != *p.Data.Amount {
			return 0, httpx.NewErr(http.StatusBadRequest, "AMOUNT_MISMATCH", "Amount Mayar pada payload tidak konsisten")
		}
		amount = p.Data.Amount
		currency = p.Data.Currency
		// Jangan biarkan currency bertentangan di level root dan data.
		if p.Currency != nil && !strings.EqualFold(strings.TrimSpace(*p.Currency), "IDR") {
			return 0, httpx.NewErr(http.StatusBadRequest, "CURRENCY_MISMATCH", "Currency pembayaran harus IDR")
		}
	}
	if amount == nil || *amount < 0 {
		return 0, httpx.NewErr(http.StatusBadRequest, "AMOUNT_INVALID", "Amount Mayar wajib berupa integer non-negatif")
	}
	if currency != nil && !strings.EqualFold(strings.TrimSpace(*currency), "IDR") {
		return 0, httpx.NewErr(http.StatusBadRequest, "CURRENCY_MISMATCH", "Currency pembayaran harus IDR")
	}
	return *amount, nil
}

func processMayarWebhook(ctx context.Context, body []byte, processor mayarWebhookProcessor) error {
	var p mayarWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body tidak valid")
	}
	orderID := strings.TrimSpace(p.OrderID)
	if orderID == "" {
		orderID = strings.TrimSpace(p.ExternalID)
	}
	status := strings.TrimSpace(p.Status)
	transactionStatus := strings.TrimSpace(p.TransactionStatus)
	if p.Data != nil {
		if orderID == "" {
			orderID = strings.TrimSpace(p.Data.OrderID)
		}
		if orderID == "" {
			orderID = strings.TrimSpace(p.Data.ExternalID)
		}
		if orderID == "" {
			orderID = strings.TrimSpace(p.Data.ID)
		}
		if status == "" {
			status = strings.TrimSpace(p.Data.Status)
		}
		if transactionStatus == "" {
			transactionStatus = strings.TrimSpace(p.Data.TransactionStatus)
		}
	}
	if status == "" && strings.EqualFold(strings.TrimSpace(p.Event), "payment.received") {
		status = "PAID"
	}
	if orderID == "" || status == "" {
		return httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Order ID dan status Mayar wajib ada")
	}

	officialPayload := p.Data != nil || strings.TrimSpace(p.Event) != ""
	internalStatus := mayarPaymentStatus(p.Event, status, transactionStatus, officialPayload)
	switch internalStatus {
	case "paid":
		amountIDR, err := mayarPaidAmountIDR(&p, officialPayload)
		if err != nil {
			return err
		}
		return processor.applyPurchaseForProvider(ctx, orderID, "mayar", &amountIDR)
	case "expired", "failed", "challenge":
		return processor.updatePaymentStatus(ctx, orderID, "mayar", internalStatus)
	default:
		return nil
	}
}

// updatePaymentStatus mengubah status non-paid hanya untuk provider yang
// sesuai. Replay pada status final tetap sukses; order unknown tetap 404.
func (m *Module) updatePaymentStatus(ctx context.Context, orderID, provider, status string) error {
	switch status {
	case "expired", "failed", "challenge":
	default:
		return httpx.NewErr(http.StatusBadRequest, "STATUS_INVALID", "Status pembayaran tidak didukung")
	}
	tag, err := m.a.DB.Admin.Exec(ctx, `
		UPDATE payments SET status=$3, updated_at=now()
		WHERE order_id=$1 AND provider=$2 AND status='pending'`, orderID, provider, status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := m.a.DB.Admin.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM payments WHERE order_id=$1 AND provider=$2)`, orderID, provider).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errPaymentNotFound
	}
	return nil
}

// settlePaymentByOrderID dipertahankan untuk reconciliation lama. Implementasi
// lamanya meng-update paid lebih dulu lalu applyPurchase di transaksi lain;
// sekarang seluruhnya didelegasikan ke satu transaksi atomik/idempoten.
func (m *Module) settlePaymentByOrderID(ctx context.Context, orderID string) error {
	return m.applyPurchase(ctx, orderID)
}
