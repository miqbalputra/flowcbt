//go:build postgresql_integration

// Package testutil berisi guard bersama untuk test integrasi destruktif.
// Package ini hanya tersedia dengan build tag postgresql_integration dan tidak
// masuk binary produksi.
package testutil

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
)

const AllowDestructivePostgresEnv = "ALLOW_DESTRUCTIVE_POSTGRES"

// RequireDisposablePostgres WAJIB dipanggil sebelum pgx.Connect*, pool.Begin,
// atau helper lain yang dapat membuka koneksi pada test destruktif. Opt-in dan
// loopback diperiksa tanpa melakukan network I/O.
func RequireDisposablePostgres(rawDSN string) error {
	if strings.TrimSpace(os.Getenv(AllowDestructivePostgresEnv)) != "true" {
		return fmt.Errorf("%s=true wajib sebelum test destruktif PostgreSQL; set hanya pada instance disposable", AllowDestructivePostgresEnv)
	}
	if strings.TrimSpace(rawDSN) == "" {
		return errors.New("DSN PostgreSQL disposable wajib diisi")
	}
	cfg, err := pgx.ParseConfig(rawDSN)
	if err != nil {
		return fmt.Errorf("parse DSN PostgreSQL disposable: %w", err)
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return errors.New("host PostgreSQL disposable wajib loopback")
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("refusing non-loopback destructive PostgreSQL host %q", host)
		}
	}
	return nil
}
