// stream.go — Server-Sent Events untuk laporan real-time (PRD FR-9.3).
//
// GET /reports/live/stream?exam_id=&class_id=&q=&ticket=
// EventSource memakai tiket sekali-pakai agar JWT tidak muncul di URL/log.
// REST dan SSE berbagi cache/singleflight; event berikutnya hanya dikirim bila
// digest data berubah. Heartbeat comment independen menjaga proxy idle timeout.
package reports

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"flowcbt/backend/internal/httpx"
)

const (
	sseInterval          = 5 * time.Second
	sseHeartbeatInterval = 20 * time.Second
	sseHeartbeatMin      = 15 * time.Second
	sseHeartbeatMax      = 30 * time.Second
	sseMaxSession        = 30 * time.Minute
)

func (m *Module) liveStream(w http.ResponseWriter, r *http.Request) {
	tenantID, err := tenantOf(r)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	examID := strings.TrimSpace(r.URL.Query().Get("exam_id"))
	if examID != "" && !uuidRe.MatchString(examID) {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Parameter exam_id tidak valid"))
		return
	}
	classID := strings.TrimSpace(r.URL.Query().Get("class_id"))
	if classID != "" && !uuidRe.MatchString(classID) {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Parameter class_id tidak valid"))
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Streaming tidak didukung"))
		return
	}
	resources := m.liveResources()
	if !resources.tryAcquireSSE() {
		w.Header().Set("Retry-After", "5")
		httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "SSE_BUSY", "Batas koneksi laporan real-time tercapai"))
		return
	}
	defer resources.releaseSSE()

	ctx := r.Context()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	now := time.Now
	if !writeSSEFrameAt(ctx, w, flusher, resources.writeTimeout, now(), "retry: 5000\n\n") {
		return
	}

	var lastDigest [32]byte
	hasSnapshot := false
	send := func(initial bool, clockNow func() time.Time) bool {
		if ctx.Err() != nil {
			return false
		}
		var snapshot liveSnapshot
		var err error
		if examID != "" {
			snapshot, err = m.liveDetailSnapshot(ctx, tenantID, examID, classID, search)
		} else {
			snapshot, err = m.liveListSnapshot(ctx, tenantID)
		}
		if err != nil {
			return writeSSEErrorAt(ctx, w, flusher, resources.writeTimeout, clockNow(), err)
		}
		if !initial && hasSnapshot && snapshot.digest == lastDigest {
			// Tidak ada frame snapshot untuk digest sama. Timer heartbeat di
			// runSSELoop tetap menulis comment secara independen.
			return true
		}
		frame := fmt.Sprintf("event: snapshot\ndata: %s\n\n", snapshot.json)
		if !writeSSEFrameAt(ctx, w, flusher, resources.writeTimeout, clockNow(), frame) {
			return false
		}
		lastDigest = snapshot.digest
		hasSnapshot = true
		return true
	}

	if !send(true, now) {
		return
	}
	runSSELoop(ctx, w, flusher, resources, send, defaultSSELoopOptions(resources))
}

// sseTimer adalah subset time.Timer yang dapat diganti dengan fake clock pada
// test. Channel() menghindari ketergantungan pada field C yang konkret.
type sseTimer interface {
	Channel() <-chan time.Time
	Stop() bool
	Reset(time.Duration) bool
}

type realSSETimer struct {
	timer *time.Timer
}

func (t *realSSETimer) Channel() <-chan time.Time { return t.timer.C }
func (t *realSSETimer) Stop() bool                { return t.timer.Stop() }
func (t *realSSETimer) Reset(d time.Duration) bool {
	return t.timer.Reset(d)
}

type sseSendFunc func(initial bool, now func() time.Time) bool

type sseLoopOptions struct {
	maxSession        time.Duration
	pollInterval      func() time.Duration
	heartbeatInterval func() time.Duration
	newTimer          func(time.Duration) sseTimer
	now               func() time.Time
}

func defaultSSELoopOptions(resources *liveResource) sseLoopOptions {
	return sseLoopOptions{
		maxSession: sseMaxSession,
		pollInterval: func() time.Duration {
			return nextSSEInterval(resources)
		},
		heartbeatInterval: func() time.Duration {
			return nextSSEHeartbeat(resources)
		},
		newTimer: func(d time.Duration) sseTimer {
			return &realSSETimer{timer: time.NewTimer(d)}
		},
		now: time.Now,
	}
}

// runSSELoop menjalankan polling dan heartbeat pada timer terpisah. send hanya
// menulis snapshot bila digest berubah; heartbeat tidak memanggil send sama
// sekali sehingga tidak bergantung pada perubahan data/database.
func runSSELoop(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, resources *liveResource, send sseSendFunc, options sseLoopOptions) {
	if options.maxSession <= 0 {
		options.maxSession = sseMaxSession
	}
	if options.now == nil {
		options.now = time.Now
	}
	if options.newTimer == nil {
		options.newTimer = func(d time.Duration) sseTimer { return &realSSETimer{timer: time.NewTimer(d)} }
	}
	if options.pollInterval == nil {
		options.pollInterval = func() time.Duration { return nextSSEInterval(resources) }
	}
	if options.heartbeatInterval == nil {
		options.heartbeatInterval = func() time.Duration { return nextSSEHeartbeat(resources) }
	}
	writeTimeout := time.Duration(0)
	if resources != nil {
		writeTimeout = resources.writeTimeout
	}

	deadline := options.newTimer(options.maxSession)
	poll := options.newTimer(options.pollInterval())
	heartbeat := options.newTimer(options.heartbeatInterval())
	defer deadline.Stop()
	defer poll.Stop()
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.Channel():
			writeSSEFrameAt(ctx, w, flusher, writeTimeout, options.now(), "event: reconnect\ndata: {\"reason\":\"max_session\"}\n\n")
			return
		case <-heartbeat.Channel():
			if !writeSSEFrameAt(ctx, w, flusher, writeTimeout, options.now(), ": heartbeat\n\n") {
				return
			}
			heartbeat.Reset(options.heartbeatInterval())
		case <-poll.Channel():
			if !send(false, options.now) {
				return
			}
			poll.Reset(options.pollInterval())
		}
	}
}

func setSSEWriteDeadline(w http.ResponseWriter, timeout time.Duration) {
	_ = setSSEWriteDeadlineAt(w, timeout, time.Now())
}

func setSSEWriteDeadlineAt(w http.ResponseWriter, timeout time.Duration, now time.Time) error {
	if timeout <= 0 {
		return nil
	}
	// Server WriteTimeout global tetap 0 untuk SSE; deadline diperbarui per
	// frame agar client yang berhenti membaca tidak menahan goroutine tanpa batas.
	return http.NewResponseController(w).SetWriteDeadline(now.Add(timeout))
}

// writeSSEFrameAt adalah satu-satunya jalur tulis frame SSE. Ia memeriksa
// cancellation sebelum/sesudah tulis, deadline tulis, dan error flush. Fake
// ResponseWriter tanpa dukungan deadline tetap kompatibel via ErrNotSupported.
func writeSSEFrameAt(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, timeout time.Duration, now time.Time, frame string) bool {
	if flusher == nil || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	if err := setSSEWriteDeadlineAt(w, timeout, now); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if _, err := fmt.Fprint(w, frame); err != nil {
		return false
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		return false
	}
	return ctx == nil || ctx.Err() == nil
}

func nextSSEInterval(resources *liveResource) time.Duration {
	var offset time.Duration
	if resources != nil && resources.jitterOffset != nil {
		offset = resources.jitterOffset()
	}
	return sseIntervalWithJitter(sseInterval, offset)
}

func nextSSEHeartbeat(resources *liveResource) time.Duration {
	var offset time.Duration
	if resources != nil && resources.jitterOffset != nil {
		offset = resources.jitterOffset()
	}
	return sseHeartbeatWithJitter(sseHeartbeatInterval, offset)
}

func sseIntervalWithJitter(base, offset time.Duration) time.Duration {
	if base <= 0 {
		base = sseInterval
	}
	interval := base + offset
	if minimum := base / 2; interval < minimum {
		interval = minimum
	}
	if maximum := base * 2; interval > maximum {
		interval = maximum
	}
	return interval
}

func sseHeartbeatWithJitter(base, offset time.Duration) time.Duration {
	if base <= 0 {
		base = sseHeartbeatInterval
	}
	interval := base + offset
	if interval < sseHeartbeatMin {
		return sseHeartbeatMin
	}
	if interval > sseHeartbeatMax {
		return sseHeartbeatMax
	}
	return interval
}

// writeSSEError mempertahankan helper lama untuk caller/test yang sudah ada.
func writeSSEError(w http.ResponseWriter, flusher http.Flusher, err error) bool {
	return writeSSEErrorAt(context.Background(), w, flusher, 0, time.Now(), err)
}

func writeSSEErrorAt(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, timeout time.Duration, now time.Time, err error) bool {
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "context canceled")) {
		return false
	}
	msg := "Gagal memuat data laporan"
	if err != nil {
		msg = sanitizeSSEMessage(err.Error())
	}
	frame := fmt.Sprintf("event: error\ndata: {\"message\":%q}\n\n", msg)
	return writeSSEFrameAt(ctx, w, flusher, timeout, now, frame)
}

// sanitizeSSEMessage hilangkan carriage/newline agar format SSE tetap valid.
func sanitizeSSEMessage(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' || c == '\r' {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}
