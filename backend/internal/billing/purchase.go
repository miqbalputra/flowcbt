package billing

// purchase.go — pemfinalan pembayaran (PRD M10).
//
// Seluruh perubahan payment + hak paket terjadi dalam SATU transaksi Admin.
// Baris payment dikunci dengan FOR UPDATE sehingga webhook konkurEn/replay
// tidak dapat membuat subscription atau kredit ganda.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// errPaymentNotFound — order_id tidak dikenal pada scope yang diminta (404).
// Error yang sama dipakai untuk lintas tenant/provider agar tidak membocorkan
// keberadaan order milik tenant lain.
var errPaymentNotFound = httpx.NewErr(http.StatusNotFound, "PAYMENT_NOT_FOUND", "Payment tidak ditemukan")

// planInfo data plan untuk perhitungan langganan hasil pembelian.
type planInfo struct {
	Kind         string // monthly | per_exam | trial
	DurationDays *int   // NULL = default
	ExamQuota    *int   // NULL = tanpa batas (bulanan)
}

// purchaseScope membatasi order yang boleh difinalkan. tenantID dipakai oleh
// simulate-pay; provider/amountIDR dipakai oleh webhook gateway.
type purchaseScope struct {
	tenantID  string
	provider  string
	amountIDR *int
}

// purchaseTx adalah boundary transaksi yang dipakai applyPurchaseTx. pgx.Tx
// memenuhinya; interface kecil ini juga memungkinkan test atomisitas tanpa DB.
type purchaseTx interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// applyPurchase memfinalkan order untuk webhook/reconciliation yang telah
// terverifikasi. Pemanggil dengan konteks tenant WAJIB memakai
// applyPurchaseForTenant.
func (m *Module) applyPurchase(ctx context.Context, orderID string) error {
	return m.applyPurchaseScoped(ctx, orderID, purchaseScope{})
}

func (m *Module) applyPurchaseForTenant(ctx context.Context, orderID, tenantID string) error {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return httpx.NewErr(http.StatusUnauthorized, "UNAUTHORIZED", "Tenant wajib ada untuk memfinalkan order")
	}
	return m.applyPurchaseScoped(ctx, orderID, purchaseScope{tenantID: tenantID})
}

func (m *Module) applyPurchaseForProvider(ctx context.Context, orderID, provider string, amountIDR *int) error {
	provider = strings.TrimSpace(strings.ToLower(provider))
	if provider == "" {
		return httpx.NewErr(http.StatusBadRequest, "PROVIDER_REQUIRED", "Provider pembayaran wajib ada")
	}
	if amountIDR == nil {
		return httpx.NewErr(http.StatusBadRequest, "AMOUNT_REQUIRED", "Nominal pembayaran wajib diverifikasi sebelum settlement")
	}
	return m.applyPurchaseScoped(ctx, orderID, purchaseScope{provider: provider, amountIDR: amountIDR})
}

func (m *Module) applyPurchaseScoped(ctx context.Context, orderID string, scope purchaseScope) error {
	if strings.TrimSpace(orderID) == "" {
		return errPaymentNotFound
	}
	tx, err := m.a.DB.Admin.Begin(ctx)
	if err != nil {
		return err
	}
	return applyPurchaseTx(ctx, tx, orderID, scope)
}

// applyPurchaseTx menerapkan pembelian dan commit/rollback dalam boundary yang
// sama. Tidak ada pemanggil yang boleh meng-update payment di transaksi lain.
func applyPurchaseTx(ctx context.Context, tx purchaseTx, orderID string, scope purchaseScope) error {
	defer tx.Rollback(ctx) // noop setelah Commit pada pgx.Tx

	var (
		payID       string
		payTenant   string
		planID      string
		payStatus   string
		payProvider string
		payAmount   int
	)
	// Scope bersifat opsional untuk reconciliation lama, tetapi simulate-pay
	// selalu mengisi tenantID dan webhook selalu mengisi provider.
	if err := tx.QueryRow(ctx, `
		SELECT id::text, tenant_id::text, COALESCE(plan_id::text,''), status, provider, amount_idr
		FROM payments
		WHERE order_id=$1
		  AND ($2::text='' OR tenant_id::text=$2::text)
		  AND ($3::text='' OR provider=$3::text)
		FOR UPDATE`, orderID, scope.tenantID, scope.provider).
		Scan(&payID, &payTenant, &planID, &payStatus, &payProvider, &payAmount); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errPaymentNotFound
		}
		return err
	}
	if scope.amountIDR != nil && payAmount != *scope.amountIDR {
		return httpx.NewErr(http.StatusBadRequest, "AMOUNT_MISMATCH", "Nilai pembayaran tidak cocok dengan order")
	}
	if payStatus == "paid" {
		// Replay webhook: sukses tanpa mengulangi efek samping.
		return tx.Commit(ctx)
	}
	if payStatus != "pending" {
		return httpx.NewErr(http.StatusConflict, "PAYMENT_NOT_PENDING", "Payment sudah berstatus final dan bukan paid")
	}
	if payTenant == "" {
		return httpx.NewErr(http.StatusConflict, "PAYMENT_TENANT_MISSING", "Payment tidak terikat tenant")
	}
	if planID == "" {
		return httpx.NewErr(http.StatusConflict, "PLAN_MISSING", "Payment tidak terikat paket")
	}

	// Plan wajib dibaca dan valid; fallback monthly saat query gagal dapat
	// memberikan hak paket yang salah.
	var plan planInfo
	if err := tx.QueryRow(ctx, `SELECT kind, duration_days, exam_quota FROM plans WHERE id=$1`, planID).
		Scan(&plan.Kind, &plan.DurationDays, &plan.ExamQuota); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.NewErr(http.StatusConflict, "PLAN_MISSING", "Paket pada payment tidak ditemukan")
		}
		return err
	}

	// 1) Payment lunas, masih dengan guard status untuk defense-in-depth.
	tag, err := tx.Exec(ctx, `
		UPDATE payments SET status='paid', paid_at=now(), snapshot_at=now(), updated_at=now()
		WHERE id=$1 AND status='pending'`, payID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return httpx.NewErr(http.StatusConflict, "PAYMENT_NOT_PENDING", "Status payment berubah sebelum diterapkan")
	}

	// 2) Langganan aktif lama diekspire, lalu subscription baru dibuat.
	if _, err := tx.Exec(ctx,
		`UPDATE subscriptions SET status='expired' WHERE tenant_id=$1 AND status='active'`,
		payTenant); err != nil {
		return err
	}

	// 3) Subscription baru mengikuti kind paket.
	durDays := 30
	if plan.DurationDays != nil && *plan.DurationDays > 0 {
		durDays = *plan.DurationDays
	}
	endsAt := time.Now().AddDate(0, 0, durDays)
	if _, err := tx.Exec(ctx, `
		INSERT INTO subscriptions(tenant_id, plan_id, kind, starts_at, ends_at, status, payment_id)
		VALUES ($1, $2::uuid, $3, now(), $4, 'active', $5)`,
		payTenant, planID, plan.Kind, endsAt, payID); err != nil {
		return err
	}

	// 4) Kuota ujian untuk paket per ujian (exam_quota dari plan).
	if plan.ExamQuota != nil && *plan.ExamQuota > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO exam_credits(tenant_id, payment_id, quantity, used, note)
			VALUES ($1, $2, $3, 0, $4)`,
			payTenant, payID, *plan.ExamQuota, "Kuota ujian paket per ujian"); err != nil {
			return err
		}
	}

	// 5) Pulihkan HANYA read_only yang memiliki marker retensi lengkap.
	// suspended adalah keputusan administratif dan tidak boleh berubah akibat
	// webhook. read_only tanpa marker juga dibiarkan agar tidak menebak asal
	// statusnya. Predicate ini dievaluasi ulang setelah row lock bila admin
	// mengubah status tenant secara konkurEn.
	if _, err := tx.Exec(ctx, `
		UPDATE tenants SET status='active', retention_started_at=NULL, retention_delete_at=NULL, updated_at=now()
		WHERE id=$1
		  AND status='read_only'
		  AND retention_started_at IS NOT NULL
		  AND retention_delete_at IS NOT NULL`, payTenant); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	slog.Info("purchase diterapkan", "order_id", orderID, "tenant", payTenant, "provider", payProvider, "kind", plan.Kind)
	return nil
}
