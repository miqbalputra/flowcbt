package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func t8SessionBootstrapConfig() appBootstrapConfig {
	return appBootstrapConfig{
		admin:    postgresDSNIdentity{user: "flowcbt"},
		role:     ApplicationRoleName,
		password: "app-secret-123",
	}
}

func t8ExistingRoleStub() *bootstrapConnStub {
	return &bootstrapConnStub{
		adminCurrent: "flowcbt",
		adminSession: "flowcbt",
		adminSuper:   true,
		roleExists:   true,
		canLogin:     true,
	}
}

func t8OperationIndex(operations []string, prefix, sql string) int {
	target := prefix + sql
	for i, operation := range operations {
		if operation == target {
			return i
		}
	}
	return -1
}

func TestT8TerminateOldAppBackendsFreshNeedsNoSignalPrivilege(t *testing.T) {
	conn := &bootstrapConnStub{}
	if err := terminateOldAppBackends(context.Background(), conn, ApplicationRoleName); err != nil {
		t.Fatalf("fresh role tanpa backend harus didukung: %v", err)
	}
	if conn.terminateCalls != 0 {
		t.Fatalf("fresh role tidak boleh memerlukan pg_signal_backend: terminate calls=%d", conn.terminateCalls)
	}
	if got := t8OperationIndex(conn.operations, "query:", appBackendCountSQL); got < 0 {
		t.Fatalf("count backend wajib dibuktikan: %v", conn.operations)
	}
}

func TestT8TerminateOldAppBackendsSignalsAndVerifiesZero(t *testing.T) {
	conn := &bootstrapConnStub{
		backendCounts:        []int64{2, 0},
		terminateSignaled:    2,
		terminateAllSignaled: true,
	}
	if err := terminateOldAppBackends(context.Background(), conn, ApplicationRoleName); err != nil {
		t.Fatal(err)
	}
	if conn.terminateCalls != 1 {
		t.Fatalf("terminate calls=%d, want 1", conn.terminateCalls)
	}
	count := t8OperationIndex(conn.operations, "query:", appBackendCountSQL)
	terminate := t8OperationIndex(conn.operations, "query:", terminateAppBackendsSQL)
	if count < 0 || terminate <= count || len(conn.operations) != 3 || conn.operations[2] != "query:"+appBackendCountSQL {
		t.Fatalf("urutan count/terminate/count verifikasi salah: %v", conn.operations)
	}
}

func TestT8TerminateOldAppBackendsFailsClosed(t *testing.T) {
	t.Run("permission denied", func(t *testing.T) {
		conn := &bootstrapConnStub{backendCounts: []int64{1}, terminateErr: errors.New("permission denied to terminate process")}
		err := terminateOldAppBackends(context.Background(), conn, ApplicationRoleName)
		if err == nil || !strings.Contains(err.Error(), "pg_signal_backend") || !strings.Contains(err.Error(), "NOLOGIN") {
			t.Fatalf("permission failure harus memberi remediasi dan fail closed: %v", err)
		}
	})
	t.Run("signal not verified", func(t *testing.T) {
		conn := &bootstrapConnStub{backendCounts: []int64{1}, terminateSignaled: 0, terminateAllSignaled: false}
		if err := terminateOldAppBackends(context.Background(), conn, ApplicationRoleName); err == nil || !strings.Contains(err.Error(), "tidak dapat diverifikasi") {
			t.Fatalf("signal false harus ditolak: %v", err)
		}
	})
	t.Run("backend never disappears", func(t *testing.T) {
		conn := &bootstrapConnStub{backendCountDefault: 1, terminateSignaled: 1, terminateAllSignaled: true}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		err := terminateOldAppBackends(ctx, conn, ApplicationRoleName)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "NOLOGIN") {
			t.Fatalf("backend yang tidak hilang harus timeout sebelum DDL: %v", err)
		}
	})
}

func TestT8ContainmentOrdersTerminationAndACLBeforeReset(t *testing.T) {
	conn := t8ExistingRoleStub()
	conn.backendCounts = []int64{1, 0}
	conn.terminateSignaled = 1
	conn.terminateAllSignaled = true
	if err := bootstrapAppRole(context.Background(), conn, t8SessionBootstrapConfig()); err != nil {
		t.Fatal(err)
	}
	alter := t8OperationIndex(conn.operations, "exec:", `ALTER ROLE "flowcbt_app" WITH NOLOGIN`)
	count := t8OperationIndex(conn.operations, "query:", appBackendCountSQL)
	terminate := t8OperationIndex(conn.operations, "query:", terminateAppBackendsSQL)
	grants := t8OperationIndex(conn.operations, "query:", verifyAppRoleGrantsSQL)
	acl := t8OperationIndex(conn.operations, "query:", appRoleEffectiveACLSQL)
	reset := -1
	for i, operation := range conn.operations {
		if strings.HasPrefix(operation, "exec:REVOKE ALL PRIVILEGES ON ALL TABLES") {
			reset = i
			break
		}
	}
	if !(alter >= 0 && alter < count && count < terminate && terminate < grants && grants < acl && acl < reset) {
		t.Fatalf("urutan NOLOGIN/terminasi/ACL/reset salah: alter=%d count=%d terminate=%d grants=%d acl=%d reset=%d; %v", alter, count, terminate, grants, acl, reset, conn.operations)
	}
}

func TestT8ContainmentFailuresStopBeforeResetAndDDL(t *testing.T) {
	t.Run("termination failure skips ACL and reset", func(t *testing.T) {
		conn := t8ExistingRoleStub()
		conn.backendCounts = []int64{1}
		conn.terminateErr = errors.New("permission denied")
		err := bootstrapAppRole(context.Background(), conn, t8SessionBootstrapConfig())
		if err == nil || conn.canLogin {
			t.Fatalf("termination failure harus meninggalkan role NOLOGIN: canLogin=%v err=%v", conn.canLogin, err)
		}
		for _, operation := range conn.operations {
			if operation == "query:"+verifyAppRoleGrantsSQL || strings.HasPrefix(operation, "exec:REVOKE ") || strings.Contains(operation, "CREATE TABLE") {
				t.Fatalf("ACL/reset/DDL berjalan setelah terminasi gagal: %v", conn.operations)
			}
		}
	})
	t.Run("dangerous ACL is not silently reset", func(t *testing.T) {
		conn := t8ExistingRoleStub()
		conn.effectiveACLViolations = "public.app_settings:SELECT:COLUMN"
		err := bootstrapAppRole(context.Background(), conn, t8SessionBootstrapConfig())
		if err == nil || !strings.Contains(err.Error(), "NOLOGIN") || !strings.Contains(err.Error(), "PUBLIC") || conn.canLogin {
			t.Fatalf("ACL failure harus fail closed dengan remediasi manual: canLogin=%v err=%v", conn.canLogin, err)
		}
		for _, operation := range conn.operations {
			if strings.HasPrefix(operation, "exec:REVOKE ") || strings.HasPrefix(operation, "exec:GRANT ") || strings.Contains(operation, "CREATE TABLE") {
				t.Fatalf("ACL berbahaya direset/diganti secara diam-diam: %v", conn.operations)
			}
		}
	})
}
