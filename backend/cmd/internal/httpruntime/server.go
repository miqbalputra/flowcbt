// Package httpruntime berisi transport HTTP yang hanya dipasang oleh cmd.
// Package ini sengaja tidak mengubah router/internal owner lain: klasifikasi
// route, body limit, deadline, dan koordinasi shutdown berada di entrypoint.
package httpruntime

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// RequestClass menentukan budget transport per route. SSE sengaja tidak
// mendapatkan context/body/write deadline global karena koneksinya long-lived.
type RequestClass uint8

const (
	ClassDefault RequestClass = iota
	ClassUpload
	ClassSSE
	ClassExtended
)

// Options adalah budget transport. Nilai <=0 untuk duration menonaktifkan
// deadline terkait; entrypoint selalu mengisi default yang realistis. BodyLimit
// <=0 memakai default aman package.
type Options struct {
	RequestTimeout         time.Duration
	BodyTimeout            time.Duration
	UploadRequestTimeout   time.Duration
	UploadBodyTimeout      time.Duration
	ExtendedRequestTimeout time.Duration
	ExtendedBodyTimeout    time.Duration
	BodyLimit              int64
	UploadBodyLimit        int64
}

const (
	defaultBodyLimit       int64 = 5 << 20
	defaultUploadBodyLimit int64 = 65 << 20 // 64 MiB file + 1 MiB multipart overhead
)

// Classify mengenali SSE laporan dan upload sebelum router/internal handler
// berjalan. Content-Type multipart adalah sinyal utama; marker path melindungi
// endpoint upload yang belum mengirim Content-Type dengan benar.
func Classify(r *http.Request) RequestClass {
	if r == nil || r.URL == nil {
		return ClassDefault
	}
	path := strings.TrimSuffix(strings.ToLower(r.URL.Path), "/")
	if r.Method == http.MethodGet && strings.HasSuffix(path, "/reports/live/stream") {
		return ClassSSE
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		contentType := strings.TrimSpace(r.Header.Get("Content-Type"))
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err == nil && strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
			return ClassUpload
		}
		if strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
			return ClassUpload
		}
		for _, marker := range []string{"/upload", "/import", "/media", "/snapshot", "/photo", "/avatar", "/logo", "/attachment"} {
			if strings.Contains(path, marker) {
				return ClassUpload
			}
		}
	}
	// Ekspor/PDF/analisis dapat sah membutuhkan waktu lebih lama daripada
	// request CRUD biasa, tetapi tetap mempunyai bound dan bukan SSE.
	for _, marker := range []string{"/export", "/pdf", "/cards", "/item-analysis"} {
		if strings.Contains(path, marker) {
			return ClassExtended
		}
	}
	return ClassDefault
}

// Tracker melacak request aktif dan menyediakan transisi shutdown yang dapat
// diuji tanpa menggantung http.Server.Shutdown pada SSE selama 30 menit.
type Tracker struct {
	mu           sync.Mutex
	active       map[*activeRequest]struct{}
	shuttingDown bool
	uploadIdle   chan struct{}
}

type activeRequest struct {
	class  RequestClass
	cancel context.CancelFunc
	writer *trackedResponseWriter
}

func NewTracker() *Tracker {
	idle := make(chan struct{})
	close(idle)
	return &Tracker{active: make(map[*activeRequest]struct{}), uploadIdle: idle}
}

// Handler membungkus handler aplikasi dengan limit/deadline dan tracker.
type Handler struct {
	next    http.Handler
	options Options
	tracker *Tracker
}

// New mengembalikan handler dan tracker yang harus dipakai saat shutdown.
func New(next http.Handler, options Options) (*Handler, *Tracker) {
	if next == nil {
		next = http.NotFoundHandler()
	}
	tracker := NewTracker()
	return &Handler{next: next, options: options, tracker: tracker}, tracker
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	class := Classify(r)
	ctx, cancel := context.WithCancel(r.Context())
	state := &activeRequest{class: class, cancel: cancel}
	writer := &trackedResponseWriter{ResponseWriter: w}
	state.writer = writer
	if !h.tracker.add(state) {
		cancel()
		w.Header().Set("Connection", "close")
		w.Header().Set("Retry-After", "1")
		http.Error(w, "server shutting down", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		cancel()
		writer.finish()
		h.tracker.remove(state)
	}()

	timeout, bodyTimeout := h.options.RequestTimeout, h.options.BodyTimeout
	bodyLimit := h.options.BodyLimit
	if class == ClassUpload {
		timeout, bodyTimeout = h.options.UploadRequestTimeout, h.options.UploadBodyTimeout
		bodyLimit = h.options.UploadBodyLimit
	} else if class == ClassExtended {
		timeout, bodyTimeout = h.options.ExtendedRequestTimeout, h.options.ExtendedBodyTimeout
	}
	if bodyLimit <= 0 {
		bodyLimit = defaultBodyLimit
		if class == ClassUpload {
			bodyLimit = defaultUploadBodyLimit
		}
	}

	// SSE hanya memakai cancellation dari client/server dan deadline tulis per
	// event di internal/reports. Jangan memasang body limit atau timeout global.
	if class == ClassSSE {
		h.next.ServeHTTP(writer, r.WithContext(ctx))
		return
	}

	if timeout > 0 {
		var timeoutCancel context.CancelFunc
		ctx, timeoutCancel = context.WithTimeout(ctx, timeout)
		defer timeoutCancel()
	}
	controller := http.NewResponseController(writer)
	if bodyTimeout > 0 && r.Body != nil && r.Body != http.NoBody {
		_ = controller.SetReadDeadline(time.Now().Add(bodyTimeout))
		defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	}
	if timeout > 0 {
		_ = controller.SetWriteDeadline(time.Now().Add(timeout))
		defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
	}

	if r.Body != nil && r.Body != http.NoBody {
		if r.ContentLength > bodyLimit {
			_ = r.Body.Close()
			w.Header().Set("Connection", "close")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = io.WriteString(w, "{\"code\":\"BODY_TOO_LARGE\",\"message\":\"Request body terlalu besar\"}\n")
			return
		}
		r.Body = http.MaxBytesReader(writer, r.Body, bodyLimit)
	}
	h.next.ServeHTTP(writer, r.WithContext(ctx))
}

func (t *Tracker) add(state *activeRequest) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.shuttingDown {
		return false
	}
	if state.class == ClassUpload {
		if t.countUploadsLocked() == 0 {
			t.uploadIdle = make(chan struct{})
		}
	}
	t.active[state] = struct{}{}
	return true
}

func (t *Tracker) remove(state *activeRequest) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.active[state]; !ok {
		return
	}
	delete(t.active, state)
	if state.class == ClassUpload && t.countUploadsLocked() == 0 {
		close(t.uploadIdle)
	}
}

func (t *Tracker) countUploadsLocked() int {
	count := 0
	for state := range t.active {
		if state.class == ClassUpload {
			count++
		}
	}
	return count
}

// HasUploads melaporkan apakah masih ada upload yang perlu di-drain.
func (t *Tracker) HasUploads() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.countUploadsLocked() > 0
}

// WaitUploads menunggu upload selesai atau context batas drain berakhir.
func (t *Tracker) WaitUploads(ctx context.Context) error {
	t.mu.Lock()
	idle := t.uploadIdle
	t.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BeginShutdown menolak request baru dan menutup SSE dengan event reconnect.
// Upload/request biasa tidak dibatalkan pada tahap ini agar dapat di-drain.
func (t *Tracker) BeginShutdown() {
	t.mu.Lock()
	if t.shuttingDown {
		t.mu.Unlock()
		return
	}
	t.shuttingDown = true
	states := make([]*activeRequest, 0, len(t.active))
	for state := range t.active {
		states = append(states, state)
	}
	t.mu.Unlock()
	// Tulis reconnect secara paralel per koneksi. Satu client yang tidak membaca
	// tidak boleh menunda cancel/reconnect seluruh SSE lain secara serial.
	var wg sync.WaitGroup
	for _, state := range states {
		if state.class != ClassSSE {
			continue
		}
		wg.Add(1)
		go func(state *activeRequest) {
			defer wg.Done()
			state.writer.closeReconnect()
			state.cancel()
		}(state)
	}
	wg.Wait()
}

// CancelUploads membatalkan context dan membuat deadline socket segera kedaluwarsa
// setelah budget drain habis. Server.Close tetap menjadi backstop untuk handler
// yang tidak kooperatif.
func (t *Tracker) CancelUploads() {
	t.mu.Lock()
	states := make([]*activeRequest, 0)
	for state := range t.active {
		if state.class == ClassUpload {
			states = append(states, state)
		}
	}
	t.mu.Unlock()
	for _, state := range states {
		state.writer.abort()
		state.cancel()
	}
}

// Shutdown menjalankan controlled SSE close dan bounded upload drain. Overall
// timeout tetap menjadi backstop; uploadDrainTimeout dapat lebih pendek untuk
// memutus upload yang lambat tanpa menunggu seluruh budget shutdown.
func Shutdown(server *http.Server, tracker *Tracker, timeout, uploadDrainTimeout time.Duration) error {
	if server == nil {
		return errors.New("http server nil")
	}
	if tracker == nil {
		tracker = NewTracker()
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Mulai budget sebelum reconnect; BeginShutdown berjalan async agar tulis
	// socket yang macet tetap dapat dipotong oleh ctx.Done di bawah.
	beginDone := make(chan struct{})
	go func() {
		tracker.BeginShutdown()
		close(beginDone)
	}()
	done := make(chan error, 1)
	go func() { done <- server.Shutdown(ctx) }()

	var drainTimer *time.Timer
	var drain <-chan time.Time
	if uploadDrainTimeout > 0 && uploadDrainTimeout < timeout {
		drainTimer = time.NewTimer(uploadDrainTimeout)
		drain = drainTimer.C
		defer drainTimer.Stop()
	}
	for {
		select {
		case err := <-done:
			// Biasanya BeginShutdown sudah selesai sebelum server quiescent.
			// Tetap bounded bila implementasi ResponseWriter tidak kooperatif.
			select {
			case <-beginDone:
			case <-ctx.Done():
				_ = server.Close()
				return fmt.Errorf("graceful shutdown: %w", ctx.Err())
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				tracker.CancelUploads()
				_ = server.Close()
				return fmt.Errorf("graceful shutdown: %w", err)
			}
			return nil
		case <-drain:
			drain = nil
			if !tracker.HasUploads() {
				continue
			}
			tracker.CancelUploads()
			_ = server.Close()
			<-done
			return fmt.Errorf("batas drain upload %s terlampaui", uploadDrainTimeout)
		case <-ctx.Done():
			tracker.CancelUploads()
			_ = server.Close()
			<-done
			return fmt.Errorf("graceful shutdown: %w", ctx.Err())
		}
	}
}

var errServerShuttingDown = errors.New("http: server shutting down")

// trackedResponseWriter serialize write handler dengan reconnect shutdown.
// Unwrap dan method controller menjaga ResponseController, Flusher, dan
// ReverseProxy tetap berfungsi; ReadFrom sengaja tidak diteruskan agar semua
// tulisan tetap melewati mutex.
type trackedResponseWriter struct {
	ResponseWriter http.ResponseWriter
	mu             sync.Mutex
	wroteHeader    bool
	closing        bool
	finished       bool
}

func (w *trackedResponseWriter) Header() http.Header {
	return w.ResponseWriter.Header()
}

func (w *trackedResponseWriter) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *trackedResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return 0, errServerShuttingDown
	}
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

func (w *trackedResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *trackedResponseWriter) FlushError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return errServerShuttingDown
	}
	w.wroteHeader = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *trackedResponseWriter) Flush() {
	_ = w.FlushError()
}

func (w *trackedResponseWriter) SetReadDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return errServerShuttingDown
	}
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(deadline)
}

func (w *trackedResponseWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return errServerShuttingDown
	}
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}

func (w *trackedResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return nil, nil, errServerShuttingDown
	}
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.finished = true
	}
	return conn, rw, err
}

func (w *trackedResponseWriter) Push(target string, options *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, options)
	}
	return http.ErrNotSupported
}

func (w *trackedResponseWriter) finish() {
	w.mu.Lock()
	w.finished = true
	w.mu.Unlock()
}

func (w *trackedResponseWriter) abort() {
	w.mu.Lock()
	defer w.mu.Unlock()
	// finish() memakai mutex yang sama. Jika handler sudah selesai, jangan
	// mengubah deadline socket yang mungkin sudah dipakai request keep-alive baru.
	if w.closing || w.finished {
		return
	}
	w.closing = true
	controller := http.NewResponseController(w.ResponseWriter)
	_ = controller.SetReadDeadline(time.Now())
	_ = controller.SetWriteDeadline(time.Now())
}

func (w *trackedResponseWriter) closeReconnect() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing || w.finished {
		return
	}
	// Jangan menunggu client yang tidak membaca lebih dari dua detik saat deploy.
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(2 * time.Second))
	if !w.wroteHeader {
		w.ResponseWriter.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.ResponseWriter.Header().Set("Cache-Control", "no-cache")
		w.ResponseWriter.WriteHeader(http.StatusOK)
		w.wroteHeader = true
	}
	_, _ = io.WriteString(w.ResponseWriter, "event: reconnect\ndata: {\"reason\":\"shutdown\"}\n\n")
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	} else {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
	w.closing = true
}
