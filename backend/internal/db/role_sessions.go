package db

import (
	"context"
	"fmt"
	"time"
)

const (
	appBackendTerminationTimeout = 5 * time.Second
	appBackendTerminationPoll    = 25 * time.Millisecond

	appBackendCountSQL = `SELECT count(*)::bigint FROM pg_stat_activity
WHERE usename = $1::name AND pid <> pg_backend_pid()`
	terminateAppBackendsSQL = `SELECT count(*)::bigint,
       COALESCE(bool_and(pg_terminate_backend(pid)), true)
FROM pg_stat_activity
WHERE usename = $1::name AND pid <> pg_backend_pid()`
)

// terminateOldAppBackends dipanggil setelah ALTER ROLE ... NOLOGIN dan sebelum
// ACL preflight/DDL. NOLOGIN hanya mencegah login baru; backend yang sudah ada
// harus benar-benar disignal dan count pg_stat_activity harus mencapai nol.
//
// PostgreSQL 16 tidak memberi hak terminasi hanya karena admin mempunyai
// CREATEROLE/ADMIN OPTION. Query terminasi karena itu dijalankan nyata: admin
// non-superuser memerlukan privilege role target atau pg_signal_backend. Bila
// signal/count tidak dapat diverifikasi, migrasi/rotasi gagal sebelum DDL dan
// role tetap NOLOGIN. Fresh role tanpa backend tetap memerlukan satu count saja.
//
// Pending migration dan rotasi eksplisit sengaja memutus sesi App lama. Jalur
// no-op tidak memanggil helper ini sehingga koneksi App yang sudah ada tetap hidup.
func terminateOldAppBackends(ctx context.Context, conn migrationConn, role string) error {
	waitCtx, cancel := context.WithTimeout(ctx, appBackendTerminationTimeout)
	defer cancel()
	ticker := time.NewTicker(appBackendTerminationPoll)
	defer ticker.Stop()

	for {
		var remaining int64
		if err := conn.QueryRow(waitCtx, appBackendCountSQL, role).Scan(&remaining); err != nil {
			return fmt.Errorf("menghitung backend app lama sebelum DDL: %w", err)
		}
		if remaining == 0 {
			return nil
		}

		var signaled int64
		var allSignaled bool
		if err := conn.QueryRow(waitCtx, terminateAppBackendsSQL, role).Scan(&signaled, &allSignaled); err != nil {
			return fmt.Errorf("terminasi %d backend app lama gagal; migrasi/rotasi berhenti sebelum DDL dan role tetap NOLOGIN. Admin non-superuser memerlukan privilege role target atau GRANT pg_signal_backend TO admin; remediasi privilege/sesi secara manual: %w", remaining, err)
		}
		if signaled != remaining || !allSignaled {
			return fmt.Errorf("terminasi backend app tidak dapat diverifikasi (remaining=%d signaled=%d all_signaled=%t); migrasi/rotasi berhenti sebelum DDL dan role tetap NOLOGIN", remaining, signaled, allSignaled)
		}

		select {
		case <-waitCtx.Done():
			return fmt.Errorf("menunggu backend app lama mencapai nol gagal (remaining=%d); migrasi/rotasi berhenti sebelum DDL dan role tetap NOLOGIN: %w", remaining, waitCtx.Err())
		case <-ticker.C:
		}
	}
}
