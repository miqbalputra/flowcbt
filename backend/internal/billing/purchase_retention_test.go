package billing

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// retentionFakePurchaseTx menerapkan transisi tenant hanya bila query benar-
// benar mengandung guard retensi. Ini membuat regresi predicate SQL gagal,
// bukan sekadar memeriksa bahwa sebuah UPDATE tenants pernah dipanggil.
type retentionFakePurchaseTx struct {
	*fakePurchaseTx
	status           string
	retentionStarted bool
	retentionDelete  bool
	tenantQuery      string
}

func (tx *retentionFakePurchaseTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.fakePurchaseTx.Exec(ctx, query, args...)
	if err != nil || !strings.Contains(query, "UPDATE tenants") {
		return tag, err
	}
	tx.tenantQuery = query
	normalized := strings.Join(strings.Fields(query), " ")
	guarded := strings.Contains(normalized, "status='read_only'") &&
		strings.Contains(normalized, "retention_started_at IS NOT NULL") &&
		strings.Contains(normalized, "retention_delete_at IS NOT NULL")
	if guarded && tx.status == "read_only" && tx.retentionStarted && tx.retentionDelete {
		tx.status = "active"
		tx.retentionStarted = false
		tx.retentionDelete = false
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func TestApplyPurchaseTxRestoresOnlyMarkedRetentionReadOnly(t *testing.T) {
	tests := []struct {
		name           string
		initialStatus  string
		initialStarted bool
		initialDelete  bool
		wantStatus     string
		wantStarted    bool
		wantDelete     bool
	}{
		{
			name: "active dan marker tidak diubah", initialStatus: "active",
			initialStarted: true, initialDelete: true,
			wantStatus: "active", wantStarted: true, wantDelete: true,
		},
		{
			name: "read_only retensi lengkap dipulihkan", initialStatus: "read_only",
			initialStarted: true, initialDelete: true,
			wantStatus: "active", wantStarted: false, wantDelete: false,
		},
		{
			name: "read_only tanpa retention_started_at tetap", initialStatus: "read_only",
			initialStarted: false, initialDelete: true,
			wantStatus: "read_only", wantStarted: false, wantDelete: true,
		},
		{
			name: "read_only tanpa retention_delete_at tetap", initialStatus: "read_only",
			initialStarted: true, initialDelete: false,
			wantStatus: "read_only", wantStarted: true, wantDelete: false,
		},
		{
			name: "read_only tanpa marker tetap", initialStatus: "read_only",
			wantStatus: "read_only",
		},
		{
			name: "suspended dengan marker retensi tetap suspended", initialStatus: "suspended",
			initialStarted: true, initialDelete: true,
			wantStatus: "suspended", wantStarted: true, wantDelete: true,
		},
		{
			name: "suspended tanpa marker tetap suspended", initialStatus: "suspended",
			wantStatus: "suspended",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tx := &retentionFakePurchaseTx{
				fakePurchaseTx:   &fakePurchaseTx{rows: pendingPurchaseRows("monthly", nil)},
				status:           tc.initialStatus,
				retentionStarted: tc.initialStarted,
				retentionDelete:  tc.initialDelete,
			}
			amount := 40000
			err := applyPurchaseTx(context.Background(), tx, "order-1", purchaseScope{
				provider: "midtrans", amountIDR: &amount,
			})
			if err != nil {
				t.Fatalf("settlement sah harus tetap atomik dan berhasil: %v", err)
			}
			if !tx.committed || tx.rolledBack {
				t.Fatalf("transaksi harus commit: committed=%v rolledBack=%v", tx.committed, tx.rolledBack)
			}
			if tx.status != tc.wantStatus || tx.retentionStarted != tc.wantStarted || tx.retentionDelete != tc.wantDelete {
				t.Fatalf("status/marker=(%s,%v,%v), mau (%s,%v,%v)",
					tx.status, tx.retentionStarted, tx.retentionDelete,
					tc.wantStatus, tc.wantStarted, tc.wantDelete)
			}

			query := strings.Join(strings.Fields(tx.tenantQuery), " ")
			if query == "" {
				t.Fatal("UPDATE tenants tidak tercatat")
			}
			if strings.Contains(query, "suspended") {
				t.Fatalf("purchase tidak boleh memuat transisi suspended: %s", query)
			}
			for _, fragment := range []string{
				"status='read_only'",
				"retention_started_at IS NOT NULL",
				"retention_delete_at IS NOT NULL",
				"retention_started_at=NULL",
				"retention_delete_at=NULL",
			} {
				if !strings.Contains(query, fragment) {
					t.Errorf("guard/clear marker %q absent dari query: %s", fragment, query)
				}
			}
		})
	}
}
