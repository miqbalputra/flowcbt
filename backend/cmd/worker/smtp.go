package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
)

// smtpTLSMode menyatakan mode transport yang dipilih secara eksplisit atau
// diturunkan dari port/environment. auto hanya untuk development: STARTTLS
// dipakai bila di-advertise, tetapi fallback plaintext tetap memerlukan
// SMTP_TLS_MODE=plaintext atau SMTP_ALLOW_PLAINTEXT=true.
type smtpTLSMode uint8

const (
	smtpTLSModeAuto smtpTLSMode = iota
	smtpTLSModeSTARTTLS
	smtpTLSModeImplicit
	smtpTLSModePlaintext
)

type smtpSecurity struct {
	port              int
	mode              smtpTLSMode
	production        bool
	plaintextExplicit bool
}

func smtpPortFromEnv() (int, error) {
	raw := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	if raw == "" {
		raw = "587"
	}
	// Nama service yang umum dipakai operator diterima selain angka. Port
	// submission selalu diperlakukan sebagai 587, bukan sebagai plaintext.
	switch strings.ToLower(raw) {
	case "submission":
		raw = "587"
	case "smtps", "submissions":
		raw = "465"
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("SMTP_PORT tidak valid %q", raw)
	}
	return port, nil
}

func smtpBoolEnv(key string) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s tidak valid %q", key, raw)
	}
	return value, nil
}

func smtpSecurityFromEnv(production bool) (smtpSecurity, error) {
	port, err := smtpPortFromEnv()
	if err != nil {
		return smtpSecurity{}, err
	}
	allowPlaintext, err := smtpBoolEnv("SMTP_ALLOW_PLAINTEXT")
	if err != nil {
		return smtpSecurity{}, err
	}
	rawMode := strings.ToLower(strings.TrimSpace(os.Getenv("SMTP_TLS_MODE")))
	if rawMode == "" {
		switch {
		case allowPlaintext:
			rawMode = "plaintext"
		case port == 465:
			rawMode = "implicit"
		case production:
			rawMode = "starttls"
		default:
			rawMode = "auto"
		}
	}

	security := smtpSecurity{port: port, production: production, plaintextExplicit: allowPlaintext}
	switch rawMode {
	case "auto", "opportunistic":
		security.mode = smtpTLSModeAuto
	case "starttls", "require-starttls", "required", "tls":
		security.mode = smtpTLSModeSTARTTLS
	case "implicit", "implicit-tls", "ssl", "smtps":
		security.mode = smtpTLSModeImplicit
	case "plaintext", "none", "disabled", "off":
		security.mode = smtpTLSModePlaintext
		security.plaintextExplicit = true
	default:
		return smtpSecurity{}, fmt.Errorf("SMTP_TLS_MODE tidak valid %q (auto/starttls/implicit/plaintext)", rawMode)
	}

	if production && security.mode == smtpTLSModeAuto {
		if port == 465 {
			security.mode = smtpTLSModeImplicit
		} else {
			security.mode = smtpTLSModeSTARTTLS
		}
	}
	if production && security.mode == smtpTLSModePlaintext {
		return smtpSecurity{}, errors.New("SMTP plaintext dilarang pada production, termasuk bila SMTP_USER kosong")
	}
	// Submission (587) dan implicit TLS (465) tidak boleh ditukar diam-diam.
	// Mode eksplisit yang bertentangan lebih baik ditolak saat startup daripada
	// mengirim greeting plaintext ke listener TLS atau sebaliknya.
	if production && port == 587 && security.mode != smtpTLSModeSTARTTLS {
		return smtpSecurity{}, errors.New("SMTP port 587/submission production wajib memakai STARTTLS")
	}
	if production && port == 465 && security.mode != smtpTLSModeImplicit {
		return smtpSecurity{}, errors.New("SMTP port 465 production wajib memakai implicit TLS")
	}
	return security, nil
}

func validateSMTPSettings(production bool) error {
	if strings.TrimSpace(os.Getenv("SMTP_HOST")) == "" {
		return nil
	}
	_, err := smtpSecurityFromEnv(production)
	if err != nil {
		return fmt.Errorf("konfigurasi SMTP tidak aman: %w", err)
	}
	return nil
}

// smtpTLSConfig selalu memverifikasi sertifikat. CA private dan nama DNS dapat
// dikonfigurasi untuk test/internal PKI tanpa menambahkan mode insecure.
func smtpTLSConfig(host string) (*tls.Config, error) {
	serverName := strings.TrimSpace(os.Getenv("SMTP_TLS_SERVER_NAME"))
	if serverName == "" {
		serverName = smtpDialHost(host)
	}
	cfg := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if caFile := strings.TrimSpace(os.Getenv("SMTP_TLS_CA_FILE")); caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("membaca SMTP_TLS_CA_FILE: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("SMTP_TLS_CA_FILE tidak memuat sertifikat PEM yang valid")
		}
		cfg.RootCAs = roots
	}
	return cfg, nil
}

func smtpDialHost(host string) string {
	host = strings.TrimSpace(host)
	if len(host) >= 2 && strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	return host
}

// openSMTPClient membuka dialog sampai transport aman siap dipakai. cleanup
// menutup client/socket dan membatalkan AfterFunc; seluruh error path juga
// membersihkan socket agar fake server/test tidak kebocoran koneksi.
func openSMTPClient(ctx context.Context, host string, security smtpSecurity, timeout time.Duration) (client *smtp.Client, cleanup func(), err error) {
	dialHost := smtpDialHost(host)
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(dialHost, strconv.Itoa(security.port)))
	if err != nil {
		return nil, nil, fmt.Errorf("dial SMTP: %w", err)
	}
	rawConn := conn
	stopClose := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	cleanup = func() {
		stopClose()
		if client != nil {
			_ = client.Close()
		}
		_ = conn.Close()
		_ = rawConn.Close()
	}
	cleanupOnError := cleanup
	defer func() {
		if err != nil {
			cleanupOnError()
		}
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if deadlineErr := conn.SetDeadline(deadline); deadlineErr != nil {
			return nil, nil, fmt.Errorf("SMTP deadline: %w", deadlineErr)
		}
	}

	if security.mode == smtpTLSModeImplicit {
		tlsConfig, configErr := smtpTLSConfig(host)
		if configErr != nil {
			return nil, nil, configErr
		}
		tlsConn := tls.Client(conn, tlsConfig)
		if handshakeErr := tlsConn.HandshakeContext(ctx); handshakeErr != nil {
			return nil, nil, fmt.Errorf("SMTP implicit TLS handshake: %w", handshakeErr)
		}
		conn = tlsConn
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
	}

	client, err = smtp.NewClient(conn, host)
	if err != nil {
		return nil, nil, fmt.Errorf("SMTP greeting: %w", err)
	}
	if security.mode == smtpTLSModeAuto || security.mode == smtpTLSModeSTARTTLS {
		advertised, _ := client.Extension("STARTTLS")
		if advertised {
			tlsConfig, configErr := smtpTLSConfig(host)
			if configErr != nil {
				return nil, nil, configErr
			}
			// Sekali STARTTLS di-advertise, kegagalan handshake adalah error.
			// Jangan pernah retry/fallback ke dialog plaintext.
			if startTLSErr := client.StartTLS(tlsConfig); startTLSErr != nil {
				return nil, nil, fmt.Errorf("SMTP STARTTLS: %w", startTLSErr)
			}
		} else if security.mode == smtpTLSModeSTARTTLS || security.production || !security.plaintextExplicit {
			return nil, nil, errors.New("server SMTP tidak meng-advertise STARTTLS; plaintext memerlukan mode development eksplisit")
		}
	}
	return client, cleanup, nil
}

// sendViaSMTPContext mempertahankan helper lama. Environment dibaca melalui
// semantic ternormalisasi; processEmailJob meneruskan semantic Config App
// secara eksplisit agar nilai APP_ENV yang berubah tidak melemahkan guard.
func sendViaSMTPContext(ctx context.Context, host, to, subject, body string) error {
	return sendViaSMTPContextForEnvironment(ctx, host, to, subject, body, isProductionEnvironment(nil))
}

func sendViaSMTPContextForEnvironment(ctx context.Context, host, to, subject, body string, production bool) error {
	host = smtpDialHost(strings.TrimSpace(host))
	if host == "" {
		return errors.New("SMTP_HOST kosong")
	}
	security, err := smtpSecurityFromEnv(production)
	if err != nil {
		return fmt.Errorf("konfigurasi SMTP: %w", err)
	}
	timeout := durationEnv("SMTP_TIMEOUT", defaultSMTPTimeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	from := sanitizeHeader(os.Getenv("SMTP_FROM"))
	if from == "" {
		from = "no-reply@flowcbt.local"
	}
	var auth smtp.Auth
	if user := os.Getenv("SMTP_USER"); user != "" {
		auth = smtp.PlainAuth("", user, os.Getenv("SMTP_PASS"), host)
	}
	msg := bytes.Join([][]byte{
		[]byte("From: " + from),
		[]byte("To: " + to),
		[]byte("Subject: " + subject),
		[]byte("MIME-Version: 1.0"),
		[]byte("Content-Type: text/plain; charset=UTF-8"),
		[]byte("Date: " + time.Now().Format(time.RFC1123Z)),
		[]byte(""),
		[]byte(body),
	}, []byte("\r\n"))

	client, cleanup, err := openSMTPClient(ctx, host, security, timeout)
	if err != nil {
		return err
	}
	defer cleanup()
	if auth != nil {
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("server SMTP tidak mendukung AUTH")
		}
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP auth: %w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP RCPT TO: %w", err)
	}
	data, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	if _, err := data.Write(msg); err != nil {
		_ = data.Close()
		return fmt.Errorf("SMTP body: %w", err)
	}
	if err := data.Close(); err != nil {
		return fmt.Errorf("SMTP finalisasi DATA: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("SMTP QUIT: %w", err)
	}
	return nil
}
