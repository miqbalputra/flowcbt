//go:build postgresql_integration

package students

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgreSQLStudentLockMatrixKeyShareVersusShare(t *testing.T) {
	env := newStudentLockPGEnv(t)
	const tenantID = "11111111-1111-4111-8111-111111111111"
	if _, err := env.conn.Exec(env.ctx, `INSERT INTO tenants(id,status) VALUES ($1,'active')`, tenantID); err != nil {
		t.Fatal(err)
	}

	t.Run("KEY SHARE memungkinkan UPDATE status", func(t *testing.T) {
		holder, err := env.pool.Begin(env.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(env.ctx, `SELECT status FROM tenants WHERE id=$1 FOR KEY SHARE`, tenantID); err != nil {
			t.Fatal(err)
		}
		writer, err := env.pool.Begin(env.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(context.Background())
		if _, err := writer.Exec(env.ctx, `SET LOCAL lock_timeout='300ms'`); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Exec(env.ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenantID); err != nil {
			t.Fatalf("KEY SHARE ternyata memblokir UPDATE status: %v", err)
		}
	})

	t.Run("SHARE memblokir UPDATE tetapi kompatibel peer dan FK", func(t *testing.T) {
		holder, err := env.pool.Begin(env.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(env.ctx, `SELECT status FROM tenants WHERE id=$1 FOR SHARE`, tenantID); err != nil {
			t.Fatal(err)
		}
		writer, err := env.pool.Begin(env.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Exec(env.ctx, `SET LOCAL lock_timeout='300ms'`); err != nil {
			t.Fatal(err)
		}
		_, updateErr := writer.Exec(env.ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenantID)
		_ = writer.Rollback(context.Background())
		var pgErr *pgconn.PgError
		if !errors.As(updateErr, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("SHARE harus memblokir UPDATE status dengan 55P03: %v", updateErr)
		}

		peer, err := env.pool.Begin(env.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Rollback(context.Background())
		if _, err := peer.Exec(env.ctx, `SET LOCAL lock_timeout='300ms'`); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.Exec(env.ctx, `SELECT status FROM tenants WHERE id=$1 FOR SHARE`, tenantID); err != nil {
			t.Fatalf("sesama SHARE tidak boleh terserialisasi: %v", err)
		}
		if _, err := peer.Exec(env.ctx, `
			INSERT INTO refresh_tokens(tenant_id,user_id,token_hash,typ,sid,expires_at)
			VALUES ($1,$2,'matrix-fk','student',$2,now()+interval '1 hour')`,
			tenantID, "22222222-2222-4222-8222-222222222222"); err != nil {
			t.Fatalf("FK KEY SHARE harus kompatibel dengan SHARE: %v", err)
		}
	})

	_, _, sessions := env.counts(t)
	if sessions != 0 {
		t.Fatalf("rollback matrix menyisakan session: %d", sessions)
	}
}
