package db

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
)

func t8TestDSN(user, password, host, port, database string) string {
	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     net.JoinHostPort(host, port),
		Path:     "/" + database,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

func assertT8ConnectRejectedBeforeDial(t *testing.T, want string, build func(port string) (admin, app string)) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepts atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			accepts.Add(1)
			_ = conn.Close()
		}
	}()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	adminURL, appURL := build(port)
	limits := config.DefaultDBPoolConfig()
	limits.ConnectTimeout = 100 * time.Millisecond
	limits.PingTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	connected, connectErr := ConnectWithPoolConfig(ctx, adminURL, appURL, limits)
	cancel()
	if connected != nil {
		connected.Close()
	}
	_ = listener.Close()
	<-done
	if connected != nil {
		t.Fatal("pool berbahaya dikembalikan")
	}
	if connectErr == nil || !strings.Contains(connectErr.Error(), want) {
		t.Fatalf("ConnectWithPoolConfig error = %v, want memuat %q", connectErr, want)
	}
	if got := accepts.Load(); got != 0 {
		t.Fatalf("penolakan terjadi setelah dial: listener menerima %d koneksi; error=%v", got, connectErr)
	}
}

func TestT8ConnectRejectsEndpointMismatchAndAmbientBeforeDial(t *testing.T) {
	t.Run("different host", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "endpoint", func(port string) (string, string) {
			return t8TestDSN("admin_user", "admin-secret", "127.0.0.1", port, "flowcbt"),
				t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.2", port, "flowcbt")
		})
	})
	t.Run("host case alias", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "endpoint", func(port string) (string, string) {
			return t8TestDSN("admin_user", "admin-secret", "localhost", port, "flowcbt"),
				t8TestDSN("flowcbt_app", "app-secret-123", "LOCALHOST", port, "flowcbt")
		})
	})
	t.Run("host trailing dot alias", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "endpoint", func(port string) (string, string) {
			return t8TestDSN("admin_user", "admin-secret", "127.0.0.1", port, "flowcbt"),
				t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.1.", port, "flowcbt")
		})
	})
	t.Run("different database", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "database", func(port string) (string, string) {
			return t8TestDSN("admin_user", "admin-secret", "127.0.0.1", port, "flowcbt"),
				t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.1", port, "other")
		})
	})
	t.Run("fallback", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "host", func(port string) (string, string) {
			admin := fmt.Sprintf("postgres://admin_user:admin-secret@127.0.0.1:%[1]s,127.0.0.1:%[1]s/flowcbt?sslmode=disable", port)
			return admin, t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.1", port, "flowcbt")
		})
	})
	t.Run("empty host with ambient PGHOST", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "host", func(port string) (string, string) {
			t.Setenv("PGHOST", "127.0.0.1")
			t.Setenv("PGPORT", port)
			admin := fmt.Sprintf("postgres://admin_user:admin-secret@:%s/flowcbt?sslmode=disable", port)
			return admin, t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.1", port, "flowcbt")
		})
	})
	t.Run("empty port with ambient PGPORT", func(t *testing.T) {
		assertT8ConnectRejectedBeforeDial(t, "port", func(port string) (string, string) {
			t.Setenv("PGHOST", "127.0.0.1")
			t.Setenv("PGPORT", port)
			admin := "postgres://admin_user:admin-secret@127.0.0.1:/flowcbt?sslmode=disable"
			return admin, t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.1", port, "flowcbt")
		})
	})
}

func TestT8EffectiveAdminAppComparisonValidControl(t *testing.T) {
	admin, err := config.ParseEffectivePostgresConfig(t8TestDSN("admin_user", "admin-secret", "127.0.0.1", "5432", "flowcbt"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := config.ParseEffectivePostgresConfig(t8TestDSN("flowcbt_app", "app-secret-123", "127.0.0.1", "5432", "flowcbt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateDistinctAppEffectiveConfigs(admin, app); err != nil {
		t.Fatalf("kontrol Admin/App efektif identik ditolak: %v", err)
	}
	if admin.PoolConfig.ConnConfig != admin.ConnConfig || app.PoolConfig.ConnConfig != app.ConnConfig {
		t.Fatal("perbandingan dan pool tidak berbagi konfigurasi efektif yang sama")
	}
}
