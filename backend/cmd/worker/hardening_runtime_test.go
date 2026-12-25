package main

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestProcessEmailJobHonorsCanceledContext(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := processEmailJob(ctx, nil, jobItem{
		ID:      99,
		Payload: []byte(`{"to":"siswa@example.test","subject":"uji","body":"uji"}`),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("context canceled harus menghentikan job, got %v", err)
	}
}

func TestDurationEnvAcceptsSecondsAndRejectsInvalidValues(t *testing.T) {
	t.Setenv("WORKER_TEST_DURATION", "2")
	if got := durationEnv("WORKER_TEST_DURATION", time.Second); got != 2*time.Second {
		t.Fatalf("angka detik = %s, want 2s", got)
	}
	t.Setenv("WORKER_TEST_DURATION", "-1s")
	if got := durationEnv("WORKER_TEST_DURATION", 3*time.Second); got != 3*time.Second {
		t.Fatalf("nilai negatif harus fallback, got %s", got)
	}
}

func TestSMTPContextTimesOutGreeting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	stopServer := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		// Sengaja tidak mengirim greeting: klien harus dibatasi deadline,
		// bukan menggantung selamanya pada read net/smtp.
		<-stopServer
	}()

	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMTP_HOST", host)
	t.Setenv("SMTP_PORT", strconv.Itoa(port))
	t.Setenv("SMTP_TIMEOUT", "100ms")
	t.Setenv("SMTP_USER", "")
	started := time.Now()
	err = sendViaSMTPContext(context.Background(), host, "siswa@example.test", "uji", "uji")
	close(stopServer)
	<-serverDone
	if err == nil {
		t.Fatal("SMTP tanpa greeting seharusnya gagal")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("timeout SMTP tidak diterapkan: %s (err=%v)", elapsed, err)
	}
}
