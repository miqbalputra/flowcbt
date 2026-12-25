package config

import (
	"crypto/x509"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func unsetT8Environment(t *testing.T, key string) {
	t.Helper()
	old, present := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func TestT8ExplicitSingleEndpointPinsAmbientHostAndPort(t *testing.T) {
	unsetT8Environment(t, "PGSSLMODE")
	t.Setenv("PGHOST", "10.23.45.67")
	t.Setenv("PGPORT", "6543")
	valid := effectiveTestDSN("127.0.0.1:5432", "sslmode=disable")
	effective, err := ParseEffectivePostgresConfig(valid)
	if err != nil {
		t.Fatalf("kontrol explicit host/port valid ditolak: %v", err)
	}
	if effective.ConnConfig.Host != "127.0.0.1" || effective.ConnConfig.Port != 5432 || len(effective.ConnConfig.Fallbacks) != 0 {
		t.Fatalf("ambient PGHOST/PGPORT mengubah endpoint efektif: host=%q port=%d fallbacks=%d", effective.ConnConfig.Host, effective.ConnConfig.Port, len(effective.ConnConfig.Fallbacks))
	}

	for _, tc := range []struct {
		name      string
		authority string
		query     string
		want      string
	}{
		{name: "empty host cannot inherit PGHOST", authority: ":5432", query: "sslmode=disable", want: "host"},
		{name: "empty port cannot inherit PGPORT", authority: "127.0.0.1:", query: "sslmode=disable", want: "port"},
		{name: "missing port", authority: "127.0.0.1", query: "sslmode=disable", want: "port"},
		{name: "Unix socket without port", authority: "%2Ftmp%2Fflowcbt.sock", query: "sslmode=disable", want: "port"},
		{name: "empty multi-host element", authority: "127.0.0.1:5432,:5433", query: "sslmode=disable", want: "host"},
		{name: "remote and Unix fallback", authority: "10.0.0.1:5432,%2Ftmp%2Fflowcbt.sock:5432", query: "sslmode=disable", want: "host"},
		{name: "encoded comma becomes fallback", authority: "127.0.0.1%2C10.0.0.1:5432", query: "sslmode=disable", want: "host"},
		{name: "service port", authority: "127.0.0.1:postgresql", query: "sslmode=disable", want: "port"},
		{name: "encoded port", authority: "127.0.0.1:%35%34%33%32", query: "sslmode=disable", want: "port"},
		{name: "unbracketed IPv6", authority: "::1:5432", query: "sslmode=disable", want: "IPv6"},
		{name: "encoded IPv6 colon bypass", authority: "%3A%3A1:5432", query: "sslmode=disable", want: "IPv6"},
		{name: "remote missing sslmode", authority: "db.example:5432", query: "", want: "sslmode"},
		{name: "localhost missing sslmode", authority: "localhost:5432", query: "", want: "sslmode"},
		{name: "explicit prefer fallback", authority: "127.0.0.1:5432", query: "sslmode=prefer", want: "prefer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := effectiveTestDSN(tc.authority, tc.query)
			if _, err := ParseEffectivePostgresConfig(raw); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseEffectivePostgresConfig(%q) error = %v, want memuat %q", raw, err, tc.want)
			}
		})
	}

	for _, authority := range []string{"127.0.0.1:5432", "[::1]:5432", "%2Ftmp%2Fflowcbt.sock:5432"} {
		t.Run("valid_"+authority, func(t *testing.T) {
			effective, err := ParseEffectivePostgresConfig(effectiveTestDSN(authority, "sslmode=disable"))
			if err != nil {
				t.Fatalf("kontrol endpoint tunggal ditolak: %v", err)
			}
			endpoints := effective.Endpoints()
			if len(endpoints) != 1 || endpoints[0].Host == "" || endpoints[0].Port != 5432 {
				t.Fatalf("endpoint efektif tidak dipin: %+v", endpoints)
			}
		})
	}
}

func TestT8LocalSSLModeDefaultNeverInheritsAmbientOrFallback(t *testing.T) {
	unsetT8Environment(t, "PGSSLMODE")
	for _, authority := range []string{"127.0.0.1:5432", "[::1]:5432", "%2Ftmp%2Fflowcbt.sock:5432"} {
		for _, trailingQuestion := range []bool{false, true} {
			raw := effectiveTestDSN(authority, "")
			if !trailingQuestion {
				raw = strings.TrimSuffix(raw, "?")
			}
			effective, err := ParseEffectivePostgresConfig(raw)
			if err != nil {
				t.Fatalf("default lokal %q ditolak: %v", raw, err)
			}
			if effective.ConnConfig.TLSConfig != nil || len(effective.ConnConfig.Fallbacks) != 0 || effective.rawQueryValues().Get("sslmode") != "disable" {
				t.Fatalf("default lokal tidak dipin menjadi single-endpoint disable: %+v", effective.ConnConfig)
			}
		}
	}
	t.Run("ambient PGSSLMODE is rejected", func(t *testing.T) {
		t.Setenv("PGSSLMODE", "prefer")
		if _, err := ParseEffectivePostgresConfig(effectiveTestDSN("127.0.0.1:5432", "")); err == nil || !strings.Contains(err.Error(), "ambient") {
			t.Fatalf("PGSSLMODE ambient tidak boleh diwarisi/ditimpa diam-diam: %v", err)
		}
	})
}

func TestT8LoopbackAndMixedEndpointPolicyMatrix(t *testing.T) {
	rootCA := writeFollowupValidRootCA(t)
	for _, environment := range []string{EnvironmentProduction, EnvironmentStaging} {
		for _, host := range []string{"127.0.0.1", "::1"} {
			if err := validateProductionDSN(followupTestDSN(host, "sslmode=disable"), environment); err != nil {
				t.Errorf("literal loopback %s pada %s ditolak: %v", host, environment, err)
			}
		}
		for _, host := range []string{"localhost", "db.localhost", "10.0.0.8"} {
			if err := validateProductionDSN(followupTestDSN(host, "sslmode=disable"), environment); err == nil || !strings.Contains(err.Error(), "verify-full") {
				t.Errorf("remote/DNS %s pada %s mendapat exception loopback: %v", host, environment, err)
			}
			if err := validateProductionDSN(followupTestDSN(host, followupValidTLSQuery(rootCA)), environment); err != nil {
				t.Errorf("remote/DNS %s verify-full valid pada %s ditolak: %v", host, environment, err)
			}
		}
		socket := "postgres://flowcbt_app:app-secret-123!@%2Ftmp%2Fflowcbt.sock:5432/flowcbt?sslmode=disable"
		if err := validateProductionDSN(socket, environment); err != nil {
			t.Errorf("Unix socket eksplisit pada %s ditolak: %v", environment, err)
		}
		mixed := effectiveTestDSN("127.0.0.1:5432,10.0.0.1:5432", followupValidTLSQuery(rootCA))
		if err := validateProductionDSN(mixed, environment); err == nil {
			t.Errorf("mixed local/remote fallback pada %s diterima", environment)
		}
	}
	for _, environment := range []string{EnvironmentDevelopment, EnvironmentTest} {
		if err := validateProductionDSN(followupTestDSN("localhost", "sslmode=disable"), environment); err != nil {
			t.Errorf("localhost explicit %s harus tetap didukung: %v", environment, err)
		}
	}
}

func TestT8PlusDecoderCharacterizationAndEffectiveRootCA(t *testing.T) {
	now := time.Now()
	spaceSource := writeFollowupTestCertificate(t, "T8 space CA", true, now.Add(-time.Hour), now.Add(time.Hour))
	plusSource := writeFollowupTestCertificate(t, "T8 plus CA", true, now.Add(-time.Hour), now.Add(time.Hour))
	dir := t.TempDir()
	spacePath := filepath.Join(dir, "root ca.pem")
	plusPath := filepath.Join(dir, "root+ca.pem")
	for _, item := range []struct{ source, destination string }{{spaceSource, spacePath}, {plusSource, plusPath}} {
		data, err := os.ReadFile(item.source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(item.destination, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spacePool, err := loadSSLRootCAPool(spacePath, now)
	if err != nil {
		t.Fatal(err)
	}
	plusPool, err := loadSSLRootCAPool(plusPath, now)
	if err != nil {
		t.Fatal(err)
	}
	if spacePool.Equal(plusPool) {
		t.Fatal("fixture CA space/plus harus berbeda agar differential dapat dibuktikan")
	}

	// Raw '+' dibaca sebagai spasi oleh QueryUnescape lama, tetapi sebagai plus
	// literal oleh pgx. Kedua file sengaja ada dengan isi berbeda.
	ambiguousQuery := "sslmode=verify-full&sslrootcert=" + plusPath
	direct, err := pgxpool.ParseConfig(effectiveTestDSN("db.example:5432", ambiguousQuery))
	if err != nil {
		t.Fatalf("characterization pgx raw plus: %v", err)
	}
	if direct.ConnConfig.TLSConfig == nil || direct.ConnConfig.TLSConfig.RootCAs == nil || !direct.ConnConfig.TLSConfig.RootCAs.Equal(plusPool) || direct.ConnConfig.TLSConfig.RootCAs.Equal(spacePool) {
		t.Fatal("pgx tidak membuktikan raw plus dimuat sebagai path plus literal")
	}
	if unescaped, err := url.QueryUnescape(plusPath); err != nil || unescaped != spacePath {
		t.Fatalf("characterization QueryUnescape berubah: %q, %v; want %q", unescaped, err, spacePath)
	}
	if _, err := ParseEffectivePostgresConfig(effectiveTestDSN("db.example:5432", ambiguousQuery)); err == nil || !strings.Contains(err.Error(), "+") {
		t.Fatalf("raw plus ambigu diterima FlowCBT: %v", err)
	}

	for _, tc := range []struct {
		name string
		path string
		pool *x509.CertPool
	}{
		{name: "unambiguous percent-encoded space", path: spacePath, pool: spacePool},
		{name: "unambiguous percent-encoded plus", path: plusPath, pool: plusPool},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := effectiveTestDSN("db.example:5432", followupValidTLSQuery(tc.path))
			effective, err := ParseEffectivePostgresConfig(raw)
			if err != nil {
				t.Fatalf("encoding tidak ambigu ditolak: %v", err)
			}
			actual := effective.ConnConfig.TLSConfig.RootCAs
			if actual == nil || !actual.Equal(tc.pool) {
				t.Fatal("RootCAs efektif pgx bukan file CA yang diverifikasi FlowCBT")
			}
			if err := validateRemotePostgresTLS(effective); err != nil {
				t.Fatalf("TLS efektif valid ditolak: %v", err)
			}
		})
	}

	if _, err := ParseEffectivePostgresConfig(effectiveTestDSN("127.0.0.1:5432", "sslmode=disable&application_name=a+b")); err == nil {
		t.Fatal("raw plus pada runtime parameter diterima")
	}
	for rawValue, want := range map[string]string{"a%2Bb": "a+b", "a%20b": "a b"} {
		effective, err := ParseEffectivePostgresConfig(effectiveTestDSN("127.0.0.1:5432", "sslmode=disable&application_name="+rawValue))
		if err != nil {
			t.Errorf("application_name %q ditolak: %v", rawValue, err)
			continue
		}
		if got := effective.ConnConfig.RuntimeParams["application_name"]; got != want {
			t.Errorf("application_name %q = %q; want %q", rawValue, got, want)
		}
	}
}
