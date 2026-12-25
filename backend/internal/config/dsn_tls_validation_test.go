package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFollowupTestCertificate(t *testing.T, name string, isCA bool, notBefore, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  isCA,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "root-ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeFollowupValidRootCA(t *testing.T) string {
	t.Helper()
	now := time.Now()
	return writeFollowupTestCertificate(t, "FlowCBT followup test root", true, now.Add(-time.Hour), now.Add(time.Hour))
}

func followupTestDSN(host, rawQuery string) string {
	u := &url.URL{
		Scheme:   "postgresql",
		User:     url.UserPassword("flowcbt_app", "app-secret-123!"),
		Host:     net.JoinHostPort(host, "5432"),
		Path:     "/flowcbt",
		RawQuery: rawQuery,
	}
	return u.String()
}

func followupQueryEscape(value string) string {
	// url.QueryEscape memakai '+' untuk spasi, yang sengaja ditolak parser T8.
	// '%20' dan '%2B' mempunyai decoding yang sama pada FlowCBT dan pgx.
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func followupValidTLSQuery(rootCA string) string {
	return "sslmode=verify-full&sslrootcert=" + followupQueryEscape(rootCA)
}

func TestRemoteDSNRequiresVerifyFullAndVerifiableRootCA(t *testing.T) {
	rootCA := writeFollowupValidRootCA(t)
	validQuery := followupValidTLSQuery(rootCA)
	missingRoot := filepath.Join(t.TempDir(), "missing.pem")
	malformed := filepath.Join(t.TempDir(), "malformed.pem")
	if err := os.WriteFile(malformed, []byte("bukan PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	malformedCertificate := filepath.Join(t.TempDir(), "malformed-cert.pem")
	if err := os.WriteFile(malformedCertificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("bad DER")}), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		host  string
		query string
		want  string
	}{
		{name: "missing sslmode", host: "db.example.com", query: "", want: "sslmode"},
		{name: "disable", host: "db.example.com", query: "sslmode=disable", want: "verify-full"},
		{name: "require", host: "db.example.com", query: "sslmode=require", want: "verify-full"},
		{name: "verify ca is insufficient", host: "db.example.com", query: "sslmode=verify-ca", want: "verify-full"},
		{name: "private IP is still remote", host: "10.0.0.8", query: "sslmode=require", want: "verify-full"},
		{name: "empty sslmode", host: "db.example.com", query: "sslmode=", want: "sslmode"},
		{name: "whitespace sslmode", host: "db.example.com", query: "sslmode=%20verify-full", want: "whitespace"},
		{name: "duplicate sslmode", host: "db.example.com", query: "sslmode=verify-full&sslmode=verify-full&" + validQuery, want: "tepat satu kali"},
		{name: "case variant is ambiguous", host: "db.example.com", query: "SSLmode=disable&" + validQuery, want: "varian case/ambigu"},
		{name: "missing root cert", host: "db.example.com", query: "sslmode=verify-full", want: "sslrootcert"},
		{name: "empty root cert", host: "db.example.com", query: "sslmode=verify-full&sslrootcert=", want: "sslrootcert"},
		{name: "duplicate root cert", host: "db.example.com", query: validQuery + "&sslrootcert=" + url.QueryEscape(rootCA), want: "tepat satu kali"},
		{name: "relative root cert", host: "db.example.com", query: "sslmode=verify-full&sslrootcert=relative%2Fca.pem", want: "absolut"},
		{name: "missing root file", host: "db.example.com", query: "sslmode=verify-full&sslrootcert=" + url.QueryEscape(missingRoot), want: "tidak dapat dibaca"},
		{name: "directory root file", host: "db.example.com", query: "sslmode=verify-full&sslrootcert=" + url.QueryEscape(t.TempDir()), want: "file reguler"},
		{name: "malformed root file", host: "db.example.com", query: "sslmode=verify-full&sslrootcert=" + url.QueryEscape(malformed), want: "PEM CERTIFICATE"},
		{name: "malformed certificate", host: "db.example.com", query: "sslmode=verify-full&sslrootcert=" + url.QueryEscape(malformedCertificate), want: "malformed"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := followupTestDSN(tc.host, tc.query)
			for _, environment := range []string{EnvironmentProduction, EnvironmentStaging} {
				err := validateProductionDSN(raw, environment)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("environment %s: error = %v, want memuat %q", environment, err, tc.want)
				}
			}
		})
	}

	// Pemanggil lama tanpa argumen environment tetap mendapatkan policy production.
	if err := validateProductionDSN(followupTestDSN("db.example.com", "sslmode=require")); err == nil || !strings.Contains(err.Error(), "verify-full") {
		t.Fatalf("validateProductionDSN(raw) harus melindungi remote production: %v", err)
	}
}

func TestRemoteDSNRejectsInvalidCACertificates(t *testing.T) {
	now := time.Now()
	nonCA := writeFollowupTestCertificate(t, "not a root", false, now.Add(-time.Hour), now.Add(time.Hour))
	expiredCA := writeFollowupTestCertificate(t, "expired root", true, now.Add(-2*time.Hour), now.Add(-time.Hour))
	futureCA := writeFollowupTestCertificate(t, "future root", true, now.Add(time.Hour), now.Add(2*time.Hour))
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "non CA", path: nonCA},
		{name: "expired", path: expiredCA},
		{name: "not yet valid", path: futureCA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := followupTestDSN("db.example.com", followupValidTLSQuery(tc.path))
			if err := validateProductionDSN(raw, EnvironmentProduction); err == nil || !strings.Contains(err.Error(), "CA") {
				t.Fatalf("sertifikat invalid harus ditolak: %v", err)
			}
		})
	}
}

func TestRemoteDSNAcceptsValidRootCAAndExplicitLocalExceptions(t *testing.T) {
	rootCA := writeFollowupValidRootCA(t)
	remote := followupTestDSN("db.example.com", followupValidTLSQuery(rootCA))
	for _, environment := range []string{EnvironmentProduction, EnvironmentStaging} {
		if err := validateProductionDSN(remote, environment); err != nil {
			t.Errorf("remote %s dengan verify-full/root CA valid ditolak: %v", environment, err)
		}
	}
	if err := validateProductionDSN(remote); err != nil {
		t.Fatalf("default production dengan TLS valid ditolak: %v", err)
	}

	for _, host := range []string{"127.0.0.1", "127.0.0.2", "::1"} {
		raw := followupTestDSN(host, "sslmode=disable")
		for _, environment := range []string{EnvironmentProduction, EnvironmentStaging} {
			if err := validateProductionDSN(raw, environment); err != nil {
				t.Errorf("literal loopback %s pada %s harus dikecualikan: %v", host, environment, err)
			}
		}
	}
	for _, host := range []string{"localhost", "db.localhost"} {
		insecure := followupTestDSN(host, "sslmode=disable")
		secure := followupTestDSN(host, followupValidTLSQuery(rootCA))
		for _, environment := range []string{EnvironmentProduction, EnvironmentStaging} {
			if err := validateProductionDSN(insecure, environment); err == nil || !strings.Contains(err.Error(), "verify-full") {
				t.Errorf("DNS %s pada %s tidak boleh dianggap bukti loopback: %v", host, environment, err)
			}
			if err := validateProductionDSN(secure, environment); err != nil {
				t.Errorf("DNS %s sebagai remote verify-full valid pada %s ditolak: %v", host, environment, err)
			}
		}
	}
	for _, environment := range []string{EnvironmentDevelopment, EnvironmentTest} {
		for _, host := range []string{"db.example.com", "localhost", "db.localhost"} {
			remoteInsecure := followupTestDSN(host, "sslmode=disable")
			if err := validateProductionDSN(remoteInsecure, environment); err != nil {
				t.Errorf("pengecualian eksplisit %s untuk %s terputus: %v", environment, host, err)
			}
		}
	}
}

func TestFailFastWiresTLSValidationForProductionAndStaging(t *testing.T) {
	rootCA := writeFollowupValidRootCA(t)
	for _, environment := range []string{EnvironmentProduction, EnvironmentStaging} {
		t.Run(environment+" remote rejected", func(t *testing.T) {
			cfg := hardenedValidProductionConfig()
			cfg.Env = environment
			cfg.DatabaseURL = followupTestDSN("127.0.0.1", "sslmode=disable")
			cfg.DatabaseAppURL = followupTestDSN("db.example.com", "sslmode=require")
			err := cfg.FailFast()
			if err == nil || !strings.Contains(err.Error(), "DATABASE_APP_URL") || !strings.Contains(err.Error(), "verify-full") {
				t.Fatalf("FailFast %s tidak menegakkan TLS remote: %v", environment, err)
			}
		})
		t.Run(environment+" remote valid", func(t *testing.T) {
			cfg := hardenedValidProductionConfig()
			cfg.Env = environment
			cfg.DatabaseURL = followupTestDSN("admin.db.example.com", followupValidTLSQuery(rootCA))
			cfg.DatabaseAppURL = followupTestDSN("app.db.example.com", followupValidTLSQuery(rootCA))
			if err := cfg.FailFast(); err != nil {
				t.Fatalf("FailFast %s dengan TLS valid ditolak: %v", environment, err)
			}
		})
	}
}

func TestStagingEmptyDSNCompatibilityDoesNotBypassRemoteTLS(t *testing.T) {
	cfg := &Config{Env: EnvironmentStaging}
	if err := cfg.FailFast(); err != nil {
		t.Fatalf("kompatibilitas staging dengan DSN kosong terputus: %v", err)
	}
	cfg.DatabaseAppURL = followupTestDSN("db.example.com", "sslmode=require")
	if err := cfg.FailFast(); err == nil || !strings.Contains(err.Error(), "verify-full") {
		t.Fatalf("DSN kosong tidak boleh menjadi bypass untuk endpoint remote yang diisi: %v", err)
	}
}

func TestStagingLoopbackDoesNotRequireProductionSecrets(t *testing.T) {
	cfg := &Config{
		Env:            " StAgIng ",
		DatabaseURL:    "postgres://flowcbt:admin-secret-123@127.0.0.1:5432/flowcbt?sslmode=disable",
		DatabaseAppURL: "postgres://flowcbt_app:app-secret-123@127.0.0.1:5432/flowcbt?sslmode=disable",
	}
	if err := cfg.FailFast(); err != nil {
		t.Fatalf("staging loopback tidak boleh meminta secret production/TLS remote: %v", err)
	}
	if cfg.Env != EnvironmentStaging {
		t.Fatalf("environment staging tidak dinormalisasi: %q", cfg.Env)
	}
}
