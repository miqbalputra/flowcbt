// Package mailq — antrian email (tabel jobs kind='email') yang diproses worker.
// Dipakai untuk email verifikasi, reset password, dan notifikasi nilai rilis.
package mailq

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Execer minimal agar bisa dipakai dari tx (WithTenant) maupun pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Enqueue menambah satu job email. tenantID boleh "" (email global sistem).
func Enqueue(ctx context.Context, ex Execer, tenantID, to, subject, body string) error {
	if ex == nil {
		return errors.New("mailq: eksekutor tidak tersedia")
	}
	to = strings.TrimSpace(to)
	if to == "" || !strings.Contains(to, "@") {
		return errors.New("mailq: penerima email tidak valid")
	}
	if strings.TrimSpace(subject) == "" {
		return errors.New("mailq: subject email wajib diisi")
	}
	payload, err := json.Marshal(map[string]string{
		"to": to, "subject": subject, "body": body,
	})
	if err != nil {
		return err
	}
	_, err = ex.Exec(ctx, `INSERT INTO jobs(tenant_id, kind, payload) VALUES ($1,'email',$2)`,
		nullIfEmpty(tenantID), string(payload))
	return err
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
