package config

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func effectiveTestDSN(authority, query string) string {
	return "postgres://flowcbt_app:app-secret-123!@" + authority + "/flowcbt?" + query
}

func TestPgxCharacterizationAndRejectSSLAliasEveryForm(t *testing.T) {
	trailing := effectiveTestDSN("db.example:5432", "sslmode=verify-full&ssl=true")
	direct, err := pgxpool.ParseConfig(trailing)
	if err != nil {
		t.Fatalf("characterization pgx harus dapat diparse: %v", err)
	}
	if direct.ConnConfig.TLSConfig == nil || !direct.ConnConfig.TLSConfig.InsecureSkipVerify {
		t.Fatal("bukti F2 berubah: trailing ssl=true tidak lagi menonaktifkan verifikasi pada pgx ini")
	}
	if _, err := ParseEffectivePostgresConfig(trailing); err == nil {
		t.Fatal("parser FlowCBT menerima trailing ssl=true")
	}

	validTLS := followupValidTLSQuery(writeFollowupValidRootCA(t))
	for _, query := range []string{
		"ssl=true&" + validTLS,
		validTLS + "&ssl=true",
		validTLS + "&%73%73%6c=true",
		validTLS + "&SSL=true",
		validTLS + "&Ssl=true",
		"ssl=false&ssl=true&" + validTLS,
	} {
		if _, err := ParseEffectivePostgresConfig(effectiveTestDSN("db.example:5432", query)); err == nil {
			t.Errorf("alias/ambigu ssl diterima pada query %q", query)
		}
	}
}

func TestEffectivePostgresConfigRejectsIdentityAndAmbientOverrides(t *testing.T) {
	validTLS := followupValidTLSQuery(writeFollowupValidRootCA(t))
	for _, query := range []string{
		"user=other", "password=other", "host=127.0.0.1", "port=1",
		"dbname=other", "database=other", "%75ser=other", "USER=other",
		"search_path=public", "options=-c%20row_security%3Doff", "row_security=off",
		"service=other", "servicefile=/tmp/other", "passfile=/tmp/other",
		"target_session_attrs=read-write", "application_name=one&application_name=two",
		"unknown_parameter=value",
	} {
		t.Run(query, func(t *testing.T) {
			raw := effectiveTestDSN("db.example:5432", validTLS+"&"+query)
			if _, err := ParseEffectivePostgresConfig(raw); err == nil {
				t.Fatalf("override/ambigu diterima: %q", query)
			}
		})
	}

	loopbackBypass := effectiveTestDSN("127.0.0.1:5432", "sslmode=disable&host=10.0.0.1")
	if _, err := ParseEffectivePostgresConfig(loopbackBypass); err == nil {
		t.Fatal("loopback exception dapat di-bypass dengan query host")
	}
}

func TestEffectivePostgresConfigRejectsEveryFallback(t *testing.T) {
	rootCA := writeFollowupValidRootCA(t)
	validTLS := followupValidTLSQuery(rootCA)

	// Karakterisasi langsung membuktikan bahwa input yang ditolak FlowCBT
	// memang menghasilkan fallback pada pgx; ini bukan fixture yang invalid
	// secara kebetulan sebelum mencapai guard.
	multi := effectiveTestDSN("db1.example:1111,db2.example:2222", validTLS)
	directMulti, err := pgxpool.ParseConfig(multi)
	if err != nil || len(directMulti.ConnConfig.Fallbacks) != 1 {
		t.Fatalf("characterization multi-host pgx berubah: %+v, %v", directMulti, err)
	}
	for _, raw := range []string{
		multi,
		effectiveTestDSN("127.0.0.1:5432,10.0.0.1:5432", validTLS),
		effectiveTestDSN("127.0.0.1:5432,,10.0.0.1:5432", validTLS),
	} {
		if _, err := ParseEffectivePostgresConfig(raw); err == nil {
			t.Errorf("multi-host/mixed/empty element diterima: %q", raw)
		}
	}

	prefer := effectiveTestDSN("db.example:5432", "sslmode=prefer")
	directPrefer, err := pgxpool.ParseConfig(prefer)
	if err != nil || len(directPrefer.ConnConfig.Fallbacks) == 0 || directPrefer.ConnConfig.Fallbacks[0].TLSConfig != nil {
		t.Fatalf("characterization fallback prefer tanpa TLS tidak lagi terlihat: %+v, %v", directPrefer, err)
	}
	if _, err := ParseEffectivePostgresConfig(prefer); err == nil || !strings.Contains(err.Error(), "prefer") {
		t.Fatalf("sslmode prefer/fallback nil diterima: %v", err)
	}

	single := effectiveTestDSN("db1.example:1111", validTLS)
	effective, err := ParseEffectivePostgresConfig(single)
	if err != nil {
		t.Fatalf("single endpoint verify-full valid ditolak: %v", err)
	}
	if err := validateRemotePostgresTLS(effective); err != nil {
		t.Fatalf("single endpoint remote valid ditolak: %v", err)
	}
	if effective.PoolConfig.ConnConfig != effective.ConnConfig {
		t.Fatal("validasi dan pool tidak memakai representasi efektif yang sama")
	}
	if effective.ConnConfig.User != "flowcbt_app" || effective.ConnConfig.Password != "app-secret-123!" || effective.ConnConfig.Database != "flowcbt" {
		t.Fatalf("identitas efektif berubah: user=%q database=%q", effective.ConnConfig.User, effective.ConnConfig.Database)
	}
	if got := effective.ConnConfig.RuntimeParams["search_path"]; got != "public" {
		t.Fatalf("search_path efektif = %q, want public", got)
	}
	endpoints := effective.Endpoints()
	if len(endpoints) != 1 {
		t.Fatalf("endpoint efektif = %d, want satu", len(endpoints))
	}
	endpoint := endpoints[0]
	if endpoint.TLSConfig == nil || endpoint.TLSConfig.InsecureSkipVerify || endpoint.TLSConfig.VerifyPeerCertificate != nil || endpoint.TLSConfig.RootCAs == nil || endpoint.TLSConfig.ServerName != endpoint.Host {
		t.Fatalf("endpoint tidak verify-full efektif: %+v", endpoint)
	}
}

func TestFailFastRejectsFallbackAndValidatesSingleEffectiveTLS(t *testing.T) {
	validTLS := followupValidTLSQuery(writeFollowupValidRootCA(t))
	cfg := hardenedValidProductionConfig()
	cfg.DatabaseURL = effectiveTestDSN("db1.example:1111", validTLS)
	cfg.DatabaseAppURL = effectiveTestDSN("db1.example:1111", validTLS)
	if err := cfg.FailFast(); err != nil {
		t.Fatalf("FailFast menolak single-endpoint verify-full yang valid: %v", err)
	}
	cfg.DatabaseURL = effectiveTestDSN("db1.example:1111,db2.example:2222", validTLS)
	cfg.DatabaseAppURL = cfg.DatabaseURL
	if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), "host") {
		t.Fatalf("FailFast tidak menolak multi-host/fallback: %v", err)
	}
	cfg.DatabaseURL = effectiveTestDSN("db1.example:1111", validTLS)
	cfg.DatabaseAppURL = effectiveTestDSN("db1.example:1111", "sslmode=disable")
	if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), "verify-full") {
		t.Fatalf("FailFast tidak memeriksa TLS efektif endpoint tunggal: %v", err)
	}
}

func TestEffectivePostgresConfigLoopbackUnixSocketAndAmbientGuard(t *testing.T) {
	for _, raw := range []string{
		effectiveTestDSN("127.0.0.1:5432", "sslmode=disable"),
		"postgres://flowcbt_app:app-secret-123!@%2Ftmp%2Fflowcbt.sock:5432/flowcbt?sslmode=disable",
	} {
		effective, err := ParseEffectivePostgresConfig(raw)
		if err != nil {
			t.Fatalf("endpoint lokal valid ditolak: %v", err)
		}
		if err := validateRemotePostgresTLS(effective); err != nil {
			t.Fatalf("pengecualian lokal tidak berlaku: %v", err)
		}
	}
	socket := "postgres://flowcbt_app:app-secret-123!@%2Ftmp%2Fflowcbt.sock:5432/flowcbt?sslmode=disable&host=%2Ftmp%2Fevil.sock"
	if _, err := ParseEffectivePostgresConfig(socket); err == nil {
		t.Fatal("Unix socket local exception dapat di-override query host")
	}

	t.Run("PGOPTIONS", func(t *testing.T) {
		t.Setenv("PGOPTIONS", "-c row_security=off")
		if _, err := ParseEffectivePostgresConfig(effectiveTestDSN("127.0.0.1:5432", "sslmode=disable")); err == nil || !strings.Contains(err.Error(), "options") {
			t.Fatalf("PGOPTIONS ambient harus ditolak: %v", err)
		}
	})
	t.Run("target session attrs", func(t *testing.T) {
		t.Setenv("PGTARGETSESSIONATTRS", "read-write")
		if _, err := ParseEffectivePostgresConfig(effectiveTestDSN("127.0.0.1:5432", "sslmode=disable")); err == nil {
			t.Fatal("target_session_attrs ambient harus ditolak")
		}
	})
}
