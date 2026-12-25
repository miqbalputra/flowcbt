package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSMTPServer struct {
	listener          net.Listener
	tlsConfig         *tls.Config
	implicitTLS       bool
	advertiseSTARTTLS bool
	failSTARTTLS      bool

	mu        sync.Mutex
	conn      net.Conn
	commands  []string
	mailTLS   bool
	err       error
	done      chan struct{}
	closeOnce sync.Once
}

func newFakeSMTPServer(t *testing.T, implicitTLS, advertiseSTARTTLS, failSTARTTLS bool, tlsConfig *tls.Config) *fakeSMTPServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSMTPServer{
		listener: listener, tlsConfig: tlsConfig, implicitTLS: implicitTLS,
		advertiseSTARTTLS: advertiseSTARTTLS, failSTARTTLS: failSTARTTLS,
		done: make(chan struct{}),
	}
	go s.serve()
	return s
}

func (s *fakeSMTPServer) address(t *testing.T) (string, string) {
	t.Helper()
	host, port, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func (s *fakeSMTPServer) setError(err error) {
	if err == nil || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) {
		return
	}
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
}

func (s *fakeSMTPServer) serve() {
	defer close(s.done)
	conn, err := s.listener.Accept()
	if err != nil {
		s.setError(err)
		return
	}
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
	defer conn.Close()
	if s.implicitTLS {
		tlsConn := tls.Server(conn, s.tlsConfig)
		if err := tlsConn.Handshake(); err != nil {
			s.setError(err)
			return
		}
		conn = tlsConn
	}
	s.serveConn(conn, s.implicitTLS)
}

func (s *fakeSMTPServer) serveConn(conn net.Conn, tlsActive bool) {
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	write := func(format string, args ...any) bool {
		if _, err := fmt.Fprintf(writer, format, args...); err != nil {
			s.setError(err)
			return false
		}
		if err := writer.Flush(); err != nil {
			s.setError(err)
			return false
		}
		return true
	}
	if !write("220 fake ESMTP ready\r\n") {
		return
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if !errors.Is(err, os.ErrClosed) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, context.Canceled) {
				// EOF adalah penutupan normal pada test yang memang menolak klien.
				if !errors.Is(err, context.DeadlineExceeded) && !isClosedNetworkError(err) {
					s.setError(err)
				}
			}
			return
		}
		upper := strings.ToUpper(strings.TrimSpace(line))
		command := upper
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			command = "EHLO"
		case strings.HasPrefix(upper, "HELO"):
			command = "HELO"
		case strings.HasPrefix(upper, "MAIL FROM"):
			command = "MAIL FROM"
		case strings.HasPrefix(upper, "RCPT TO"):
			command = "RCPT TO"
		}
		s.mu.Lock()
		s.commands = append(s.commands, command)
		if command == "MAIL FROM" {
			s.mailTLS = tlsActive
		}
		s.mu.Unlock()

		switch command {
		case "EHLO", "HELO":
			if !write("250-fake\r\n") {
				return
			}
			if s.advertiseSTARTTLS && !tlsActive {
				if !write("250-STARTTLS\r\n") {
					return
				}
			}
			if !write("250 OK\r\n") {
				return
			}
		case "STARTTLS":
			if s.failSTARTTLS {
				write("454 TLS temporarily unavailable\r\n")
				return
			}
			if !write("220 Ready to start TLS\r\n") {
				return
			}
			tlsConn := tls.Server(conn, s.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				s.setError(err)
				return
			}
			conn = tlsConn
			reader = bufio.NewReader(conn)
			writer = bufio.NewWriter(conn)
			tlsActive = true
		case "MAIL FROM", "RCPT TO":
			if !write("250 OK\r\n") {
				return
			}
		case "DATA":
			if !write("354 End data with <CR><LF>.<CR><LF>\r\n") {
				return
			}
			for {
				dataLine, readErr := reader.ReadString('\n')
				if readErr != nil {
					s.setError(readErr)
					return
				}
				if strings.TrimSpace(dataLine) == "." {
					break
				}
			}
			if !write("250 queued\r\n") {
				return
			}
		case "QUIT":
			write("221 bye\r\n")
			return
		default:
			if !write("250 OK\r\n") {
				return
			}
		}
	}
}

func isClosedNetworkError(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) || strings.Contains(err.Error(), "use of closed network connection") || strings.Contains(err.Error(), "EOF")
}

func (s *fakeSMTPServer) snapshot() ([]string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...), s.mailTLS, s.err
}

func (s *fakeSMTPServer) close() {
	s.closeOnce.Do(func() {
		_ = s.listener.Close()
		s.mu.Lock()
		if s.conn != nil {
			_ = s.conn.Close()
		}
		s.mu.Unlock()
	})
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
	}
}

func makeSMTPTestTLS(t *testing.T) (*tls.Config, string) {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "FlowCBT SMTP test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true, IsCA: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "smtp.example.test"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"smtp.example.test"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	keyDER, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "smtp-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}, caFile
}

func configureSMTPTest(t *testing.T, s *fakeSMTPServer, mode, caFile string) string {
	t.Helper()
	host, port := s.address(t)
	t.Setenv("SMTP_HOST", host)
	t.Setenv("SMTP_PORT", port)
	t.Setenv("SMTP_TLS_MODE", mode)
	t.Setenv("SMTP_ALLOW_PLAINTEXT", "")
	t.Setenv("SMTP_USER", "")
	t.Setenv("SMTP_PASS", "")
	t.Setenv("SMTP_TIMEOUT", "3s")
	t.Setenv("SMTP_TLS_CA_FILE", caFile)
	t.Setenv("SMTP_TLS_SERVER_NAME", "smtp.example.test")
	return host
}

func requireSMTPCommands(t *testing.T, s *fakeSMTPServer, want ...string) {
	t.Helper()
	commands, _, err := s.snapshot()
	if err != nil {
		t.Fatalf("fake SMTP server: %v", err)
	}
	joined := strings.Join(commands, ",")
	for _, command := range want {
		if !strings.Contains(joined, command) {
			t.Fatalf("commands %q tidak memuat %q", joined, command)
		}
	}
}

func TestSMTPProductionSTARTTLSSucceeds(t *testing.T) {
	tlsConfig, caFile := makeSMTPTestTLS(t)
	server := newFakeSMTPServer(t, false, true, false, tlsConfig)
	defer server.close()
	host := configureSMTPTest(t, server, "starttls", caFile)
	if err := sendViaSMTPContextForEnvironment(context.Background(), host, "siswa@example.test", "uji", "isi", true); err != nil {
		t.Fatalf("STARTTLS production valid ditolak: %v", err)
	}
	requireSMTPCommands(t, server, "EHLO", "STARTTLS", "MAIL FROM", "RCPT TO", "DATA", "QUIT")
	_, mailTLS, err := server.snapshot()
	if err != nil || !mailTLS {
		t.Fatalf("MAIL FROM harus setelah TLS, mailTLS=%v err=%v", mailTLS, err)
	}
}

func TestSMTPProductionRejectsPlaintextWithoutSTARTTLSAndAuth(t *testing.T) {
	server := newFakeSMTPServer(t, false, false, false, nil)
	defer server.close()
	host := configureSMTPTest(t, server, "", "")
	err := sendViaSMTPContextForEnvironment(context.Background(), host, "siswa@example.test", "uji", "isi", true)
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("plaintext production tanpa AUTH harus ditolak, got %v", err)
	}
	commands, _, _ := server.snapshot()
	if strings.Contains(strings.Join(commands, ","), "MAIL FROM") {
		t.Fatalf("plaintext fallback mengirim MAIL FROM: %v", commands)
	}
}

func TestSMTPProductionSTARTTLSFailureNeverFallsBack(t *testing.T) {
	tlsConfig, caFile := makeSMTPTestTLS(t)
	server := newFakeSMTPServer(t, false, true, true, tlsConfig)
	defer server.close()
	host := configureSMTPTest(t, server, "starttls", caFile)
	err := sendViaSMTPContextForEnvironment(context.Background(), host, "siswa@example.test", "uji", "isi", true)
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("STARTTLS gagal harus menjadi error, got %v", err)
	}
	commands, _, _ := server.snapshot()
	joined := strings.Join(commands, ",")
	if !strings.Contains(joined, "STARTTLS") || strings.Contains(joined, "MAIL FROM") {
		t.Fatalf("STARTTLS gagal jatuh ke plaintext: %v", commands)
	}
}

func TestSMTPProductionImplicitTLSSucceeds(t *testing.T) {
	tlsConfig, caFile := makeSMTPTestTLS(t)
	server := newFakeSMTPServer(t, true, false, false, tlsConfig)
	defer server.close()
	host := configureSMTPTest(t, server, "implicit", caFile)
	if err := sendViaSMTPContextForEnvironment(context.Background(), host, "siswa@example.test", "uji", "isi", true); err != nil {
		t.Fatalf("implicit TLS production valid ditolak: %v", err)
	}
	requireSMTPCommands(t, server, "EHLO", "MAIL FROM", "DATA", "QUIT")
	_, mailTLS, err := server.snapshot()
	if err != nil || !mailTLS {
		t.Fatalf("implicit TLS tidak dipakai untuk MAIL FROM, mailTLS=%v err=%v", mailTLS, err)
	}
}

func TestSMTPDevelopmentPlaintextMustBeExplicit(t *testing.T) {
	server := newFakeSMTPServer(t, false, false, false, nil)
	defer server.close()
	host := configureSMTPTest(t, server, "plaintext", "")
	if err := sendViaSMTPContextForEnvironment(context.Background(), host, "siswa@example.test", "uji", "isi", false); err != nil {
		t.Fatalf("plaintext development eksplisit ditolak: %v", err)
	}
	requireSMTPCommands(t, server, "MAIL FROM", "DATA", "QUIT")
}

func TestSMTPPortPolicy(t *testing.T) {
	for _, tc := range []struct {
		port, mode string
		production bool
		want       smtpTLSMode
		wantError  bool
	}{
		{port: "587", production: true, want: smtpTLSModeSTARTTLS},
		{port: "submission", production: true, want: smtpTLSModeSTARTTLS},
		{port: "465", production: true, want: smtpTLSModeImplicit},
		{port: "587", mode: "plaintext", production: true, wantError: true},
		{port: "465", mode: "starttls", production: true, wantError: true},
		{port: "2525", mode: "plaintext", production: false, want: smtpTLSModePlaintext},
	} {
		t.Setenv("SMTP_PORT", tc.port)
		t.Setenv("SMTP_TLS_MODE", tc.mode)
		t.Setenv("SMTP_ALLOW_PLAINTEXT", "")
		got, err := smtpSecurityFromEnv(tc.production)
		if tc.wantError {
			if err == nil {
				t.Errorf("port=%s mode=%s production=%v harus ditolak", tc.port, tc.mode, tc.production)
			}
			continue
		}
		if err != nil || got.mode != tc.want {
			t.Errorf("port=%s mode=%s production=%v: got mode=%v err=%v, want %v", tc.port, tc.mode, tc.production, got.mode, err, tc.want)
		}
	}
}

func TestSMTPPortRejectsInvalidValue(t *testing.T) {
	t.Setenv("SMTP_PORT", "not-a-port")
	if _, err := smtpPortFromEnv(); err == nil {
		t.Fatal("port invalid harus ditolak")
	}
	t.Setenv("SMTP_PORT", strconv.Itoa(65536))
	if _, err := smtpPortFromEnv(); err == nil {
		t.Fatal("port di luar range harus ditolak")
	}
}
