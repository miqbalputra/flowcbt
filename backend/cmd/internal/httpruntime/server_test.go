package httpruntime

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClassifyRoutes(t *testing.T) {
	sse := httptest.NewRequest(http.MethodGet, "/api/v1/reports/live/stream?ticket=x", nil)
	if got := Classify(sse); got != ClassSSE {
		t.Fatalf("SSE class = %v", got)
	}
	postSSEPath := httptest.NewRequest(http.MethodPost, "/api/v1/reports/live/stream", strings.NewReader("x"))
	if got := Classify(postSSEPath); got != ClassDefault {
		t.Fatalf("POST ke path SSE bypass class = %v", got)
	}
	upload := httptest.NewRequest(http.MethodPost, "/api/v1/students/import", strings.NewReader("x"))
	upload.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	if got := Classify(upload); got != ClassUpload {
		t.Fatalf("multipart class = %v", got)
	}
	uploadByPath := httptest.NewRequest(http.MethodPost, "/api/v1/media", strings.NewReader("x"))
	if got := Classify(uploadByPath); got != ClassUpload {
		t.Fatalf("upload path class = %v", got)
	}
	ordinary := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("x"))
	if got := Classify(ordinary); got != ClassDefault {
		t.Fatalf("ordinary class = %v", got)
	}
	export := httptest.NewRequest(http.MethodGet, "/api/v1/reports/exams/exam-id/export", nil)
	if got := Classify(export); got != ClassExtended {
		t.Fatalf("export class = %v", got)
	}
}

func TestBodyLimitHandlesContentLengthAndChunkedBodies(t *testing.T) {
	t.Run("content length", func(t *testing.T) {
		called := false
		handler, _ := New(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }), Options{BodyLimit: 4})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/test", strings.NewReader("12345678"))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if called || recorder.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("Content-Length limit tidak ditegakkan: called=%v status=%d", called, recorder.Code)
		}
	})

	t.Run("chunked", func(t *testing.T) {
		readErr := make(chan error, 1)
		handler, _ := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			readErr <- err
			w.WriteHeader(http.StatusNoContent)
		}), Options{BodyLimit: 4})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/test", strings.NewReader("12345678"))
		req.ContentLength = -1
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		var maxErr *http.MaxBytesError
		if err := <-readErr; !errors.As(err, &maxErr) {
			t.Fatalf("chunked body error = %v, want MaxBytesError", err)
		}
	})
}

func TestSSEHasNoGlobalBodyOrRequestTimeout(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	deadlineSeen := make(chan bool, 1)
	handler, _ := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, ok := r.Context().Deadline()
		deadlineSeen <- ok
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}), Options{RequestTimeout: 10 * time.Millisecond, BodyTimeout: 10 * time.Millisecond, BodyLimit: 1})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/live/stream", strings.NewReader("body yang tidak boleh dipotong"))
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), req)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("SSE handler tidak mulai")
	}
	if ok := <-deadlineSeen; ok {
		t.Fatal("SSE mendapat context deadline global")
	}
	select {
	case <-done:
		t.Fatal("SSE dipotong oleh timeout global")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSE tidak selesai setelah release")
	}
}

func TestOrdinaryRequestGetsContextTimeout(t *testing.T) {
	errCh := make(chan error, 1)
	handler, _ := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		errCh <- r.Context().Err()
	}), Options{RequestTimeout: 20 * time.Millisecond})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/slow", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if err := <-errCh; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("context error = %v, want DeadlineExceeded", err)
	}
}

func TestUploadUsesSeparateLongerBudget(t *testing.T) {
	remaining := make(chan time.Duration, 1)
	handler, _ := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			remaining <- 0
			return
		}
		remaining <- time.Until(deadline)
	}), Options{RequestTimeout: time.Millisecond, UploadRequestTimeout: time.Hour})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload", strings.NewReader("x"))
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if got := <-remaining; got < 30*time.Minute {
		t.Fatalf("upload memakai budget request biasa: %s", got)
	}
}

func TestExtendedRouteUsesSeparateLongerBudget(t *testing.T) {
	remaining := make(chan time.Duration, 1)
	handler, _ := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			remaining <- 0
			return
		}
		remaining <- time.Until(deadline)
	}), Options{RequestTimeout: time.Millisecond, ExtendedRequestTimeout: time.Hour})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/reports/exams/exam-id/export", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if got := <-remaining; got < 30*time.Minute {
		t.Fatalf("export memakai budget request biasa: %s", got)
	}
}

type runningTestServer struct {
	server  *http.Server
	tracker *Tracker
	addr    string
	done    chan error
}

func startRunningTestServer(t *testing.T, next http.Handler, options Options) *runningTestServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handler, tracker := New(next, options)
	server := &http.Server{Handler: handler}
	running := &runningTestServer{server: server, tracker: tracker, addr: listener.Addr().String(), done: make(chan error, 1)}
	go func() { running.done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		select {
		case <-running.done:
		case <-time.After(time.Second):
		}
	})
	return running
}

func TestShutdownClosesSSEWithReconnect(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	running := startRunningTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "retry: 1000\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(finished)
	}), Options{})
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + running.addr + "/api/v1/reports/live/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("SSE tidak mulai")
	}
	reader := bufio.NewReader(resp.Body)
	// Baca frame awal sebelum shutdown agar reconnect dapat dibedakan.
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(line) == "" {
			break
		}
	}
	if err := Shutdown(running.server, running.tracker, time.Second, 100*time.Millisecond); err != nil {
		t.Fatalf("shutdown SSE: %v", err)
	}
	remaining, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("membaca reconnect: %v", err)
	}
	if !strings.Contains(string(remaining), "event: reconnect") || !strings.Contains(string(remaining), "shutdown") {
		t.Fatalf("reconnect shutdown tidak diterima: %q", remaining)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("handler SSE tidak di-cancel")
	}
}

func TestShutdownDrainsCooperativeUpload(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	running := startRunningTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		close(finished)
		w.WriteHeader(http.StatusNoContent)
	}), Options{UploadRequestTimeout: time.Hour})
	requestDone := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, "http://"+running.addr+"/api/v1/upload", strings.NewReader("payload"))
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("upload tidak mulai")
	}
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- Shutdown(running.server, running.tracker, time.Second, 200*time.Millisecond) }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("upload kooperatif tidak di-drain: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown upload hang")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("upload tidak selesai")
	}
	if err := <-requestDone; err != nil {
		t.Fatalf("request upload setelah drain: %v", err)
	}
}

func TestShutdownBoundsUncooperativeUploadDrain(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	running := startRunningTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(finished)
	}), Options{UploadRequestTimeout: time.Hour})
	requestDone := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, "http://"+running.addr+"/api/v1/upload", strings.NewReader("payload"))
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("upload tidak mulai")
	}
	startedAt := time.Now()
	err := Shutdown(running.server, running.tracker, 500*time.Millisecond, 30*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "drain upload") {
		t.Fatalf("batas drain tidak dilaporkan: %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 400*time.Millisecond {
		t.Fatalf("drain melewati batas konfigurabel: %s", elapsed)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("context upload tidak dibatalkan")
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Fatal("client upload tidak dilepas setelah force close")
	}
}

func TestTrackerRejectsNewRequestsAfterShutdown(t *testing.T) {
	handler, tracker := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), Options{})
	tracker.BeginShutdown()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("request baru setelah shutdown status=%d", recorder.Code)
	}
}

func TestTrackedWriterSerializesConcurrentWrites(t *testing.T) {
	// Regression kecil untuk mutex writer: banyak goroutine menulis frame tidak
	// boleh menghasilkan race pada ResponseWriter yang dibungkus.
	recorder := httptest.NewRecorder()
	writer := &trackedResponseWriter{ResponseWriter: recorder}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = writer.Write([]byte("x"))
		}()
	}
	wg.Wait()
	writer.finish()
	if recorder.Body.Len() != 8 {
		t.Fatalf("jumlah tulisan=%d, want 8", recorder.Body.Len())
	}
}
