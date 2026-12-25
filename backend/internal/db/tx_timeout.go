package db

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const statementTimeoutSQL = `SELECT set_config('statement_timeout', $1::text, true)`

type txBeginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

// statementTimeoutValue memakai satuan millisecond PostgreSQL. Nilai positif
// sub-millisecond dibulatkan ke atas agar tidak berubah menjadi 0 (disabled),
// sedangkan nilai ekstrem di-clamp ke batas integer GUC PostgreSQL.
func statementTimeoutValue(timeout time.Duration) string {
	if timeout <= 0 {
		return "0ms"
	}
	const maxPostgresTimeoutMS = int64(1<<31 - 1)
	milliseconds := timeout.Milliseconds()
	if milliseconds < 1 {
		milliseconds = 1
	}
	if milliseconds > maxPostgresTimeoutMS {
		milliseconds = maxPostgresTimeoutMS
	}
	return strconv.FormatInt(milliseconds, 10) + "ms"
}

// beginTx memasang statement_timeout sebagai SET LOCAL sebelum callback.
// Berbeda dari context pgx, GUC ini tetap mengikat lock wait/FOR UPDATE walaupun
// handler menjalankan tx.Query dengan r.Context asli, bukan derived context.
func (d *DB) beginTx(ctx context.Context, beginner txBeginner) (pgx.Tx, error) {
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if d.queryTimeout <= 0 {
		return tx, nil
	}
	if _, err := tx.Exec(ctx, statementTimeoutSQL, statementTimeoutValue(d.queryTimeout)); err != nil {
		rollbackTx(ctx, tx)
		return nil, fmt.Errorf("set statement_timeout transaksi: %w", err)
	}
	return tx, nil
}

// commitTx tetap memakai context query untuk operasi commit itu sendiri agar
// cancellation tidak memicu commit baru. Jika hasil commit gagal/tidak pasti,
// rollback cleanup mendapat budget independen melalui rollbackTx.
func commitTx(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		rollbackTx(ctx, tx)
		return err
	}
	return nil
}

func (d *DB) withTenantOn(ctx context.Context, beginner txBeginner, tenantID string, fn func(pgx.Tx) error) error {
	ctx, cancel := d.withQueryTimeout(ctx)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			// Seluruh retry tetap memakai satu budget queryTimeout.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(50*attempt) * time.Millisecond):
			}
		}
		err := d.withTenantOnceOn(ctx, beginner, tenantID, fn)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryableTxErr(err) {
			return err
		}
	}
	return lastErr
}

func (d *DB) withTenantOnceOn(ctx context.Context, beginner txBeginner, tenantID string, fn func(pgx.Tx) error) error {
	tx, err := d.beginTx(ctx, beginner)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID); err != nil {
		rollbackTx(ctx, tx)
		return err
	}
	if err := fn(tx); err != nil {
		rollbackTx(ctx, tx)
		return err
	}
	return commitTx(ctx, tx)
}

func (d *DB) withAdminTxOn(ctx context.Context, beginner txBeginner, fn func(pgx.Tx) error) error {
	ctx, cancel := d.withQueryTimeout(ctx)
	defer cancel()
	tx, err := d.beginTx(ctx, beginner)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		rollbackTx(ctx, tx)
		return err
	}
	return commitTx(ctx, tx)
}
