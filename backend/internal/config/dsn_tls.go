package config

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const maximumSSLRootCAFileBytes = 4 << 20

func localPostgresEndpoint(host string) bool {
	// Production/staging tidak mempercayai nama DNS sebagai bukti loopback.
	// Hanya literal IP loopback yang dikecualikan; Unix socket ditangani dari
	// Network efektif pgx, bukan dari string host yang menyerupai path.
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func singlePostgresTLSQueryValue(query url.Values, key string) (string, error) {
	values := []string{}
	for candidate, entries := range query {
		if !strings.EqualFold(candidate, key) {
			continue
		}
		if candidate != key {
			return "", fmt.Errorf("parameter %s mempunyai varian case/ambigu %q; gunakan hanya %s", key, candidate, key)
		}
		values = append(values, entries...)
	}
	if len(values) != 1 {
		return "", fmt.Errorf("%s harus muncul tepat satu kali", key)
	}
	value := values[0]
	if !utf8.ValidString(value) || value == "" || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s kosong atau mempunyai encoding tidak valid", key)
	}
	if value != strings.TrimSpace(value) {
		return "", fmt.Errorf("%s tidak boleh mempunyai whitespace tepi", key)
	}
	return value, nil
}

func loadSSLRootCAPool(path string, now time.Time) (*x509.CertPool, error) {
	if !utf8.ValidString(path) || strings.ContainsRune(path, '\x00') {
		return nil, errors.New("path mengandung encoding/NUL tidak valid")
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("path root CA harus absolut agar tidak bergantung pada working directory")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("root CA tidak dapat dibaca: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("root CA harus berupa file reguler, bukan direktori/device")
	}
	if info.Size() > maximumSSLRootCAFileBytes {
		return nil, fmt.Errorf("root CA melebihi batas %d byte", maximumSSLRootCAFileBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("root CA tidak dapat dibuka: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maximumSSLRootCAFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("membaca root CA: %w", err)
	}
	if len(data) > maximumSSLRootCAFileBytes {
		return nil, fmt.Errorf("root CA melebihi batas %d byte", maximumSSLRootCAFileBytes)
	}

	remaining := data
	certificateBlocks := 0
	validCA := false
	for {
		block, rest := pem.Decode(remaining)
		if block == nil {
			break
		}
		remaining = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		certificateBlocks++
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("blok CERTIFICATE %d malformed: %w", certificateBlocks, err)
		}
		if !certificate.IsCA || now.Before(certificate.NotBefore) || now.After(certificate.NotAfter) {
			continue
		}
		if bytes.Equal(certificate.RawSubject, certificate.RawIssuer) {
			if err := certificate.CheckSignatureFrom(certificate); err != nil {
				return nil, fmt.Errorf("self-signature root CA tidak valid: %w", err)
			}
		}
		validCA = true
	}
	if certificateBlocks == 0 {
		return nil, errors.New("file tidak memuat blok PEM CERTIFICATE")
	}
	if !validCA {
		return nil, errors.New("file tidak memuat sertifikat CA yang masih berlaku dengan constraints/signature valid")
	}
	pool := x509.NewCertPool()
	// AppendCertsFromPEM memakai semantik yang sama seperti pgx ketika memuat
	// sslrootcert. ParseEffectivePostgresConfig membandingkan pool ini dengan
	// RootCAs efektif pgx, sehingga validasi path tidak dapat menunjuk file lain.
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("root CA tidak dapat dimuat ke x509.CertPool")
	}
	return pool, nil
}

func verifySSLRootCAFile(path string, now time.Time) error {
	_, err := loadSSLRootCAPool(path, now)
	return err
}

func validateRemotePostgresTLS(effective *EffectivePostgresConfig) error {
	endpoints := effective.Endpoints()
	if len(endpoints) == 0 {
		return errors.New("konfigurasi efektif pgx tidak mempunyai endpoint")
	}
	if len(endpoints) != 1 {
		// Parser produksi sudah menolaknya. Pertahankan defense in depth untuk
		// caller internal yang membentuk EffectivePostgresConfig secara manual:
		// mixed local/remote maupun fallback homogen tidak dapat dibuktikan.
		return errors.New("multi-endpoint/mixed local-remote/fallback ditolak; tepat satu endpoint wajib dipakai")
	}
	endpoint := endpoints[0]
	if endpoint.Network == "unix" || localPostgresEndpoint(endpoint.Host) {
		return nil
	}
	// localhost dan *.localhost sengaja jatuh ke jalur remote ini. Nama DNS
	// bukan bukti loopback dan tidak boleh mem-bypass verify-full/root CA.
	query := effective.rawQueryValues()
	sslMode, err := singlePostgresTLSQueryValue(query, "sslmode")
	if err != nil {
		return err
	}
	if sslMode != "verify-full" {
		return fmt.Errorf("sslmode=%q ditolak untuk host remote production/staging; wajib verify-full", sslMode)
	}
	if _, err := singlePostgresTLSQueryValue(query, "sslrootcert"); err != nil {
		return err
	}
	tlsConfig := endpoint.TLSConfig
	if tlsConfig == nil {
		return fmt.Errorf("endpoint remote %s:%d tidak mempunyai TLS efektif", endpoint.Host, endpoint.Port)
	}
	if tlsConfig.InsecureSkipVerify || tlsConfig.VerifyPeerCertificate != nil {
		return fmt.Errorf("endpoint remote %s:%d tidak melakukan verifikasi certificate/hostname penuh", endpoint.Host, endpoint.Port)
	}
	if tlsConfig.ServerName != endpoint.Host {
		return fmt.Errorf("endpoint remote mempunyai ServerName %q, want host efektif %q", tlsConfig.ServerName, endpoint.Host)
	}
	if tlsConfig.RootCAs == nil {
		return fmt.Errorf("endpoint remote %s:%d tidak mempunyai RootCAs eksplisit", endpoint.Host, endpoint.Port)
	}
	return nil
}
