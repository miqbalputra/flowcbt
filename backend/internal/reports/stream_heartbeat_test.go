package reports

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type heartbeatTestResponseWriter struct {
	mu          sync.Mutex
	header      http.Header
	body        strings.Builder
	flushes     int
	deadlines   []time.Time
	deadlineErr error
	writeErr    error
}

func newHeartbeatTestResponseWriter() *heartbeatTestResponseWriter {
	return &heartbeatTestResponseWriter{header: make(http.Header)}
}

func (w *heartbeatTestResponseWriter) Header() http.Header { return w.header }
func (w *heartbeatTestResponseWriter) WriteHeader(int)     {}
func (w *heartbeatTestResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.body.Write(p)
}
func (w *heartbeatTestResponseWriter) Flush() {
	w.mu.Lock()
	w.flushes++
	w.mu.Unlock()
}
func (w *heartbeatTestResponseWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadlines = append(w.deadlines, deadline)
	return w.deadlineErr
}
func (w *heartbeatTestResponseWriter) snapshot() (string, int, []time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String(), w.flushes, append([]time.Time(nil), w.deadlines...)
}

type heartbeatTestTimer struct {
	ch      chan time.Time
	mu      sync.Mutex
	resets  []time.Duration
	stopped bool
}

func newHeartbeatTestTimer() *heartbeatTestTimer {
	return &heartbeatTestTimer{ch: make(chan time.Time, 1)}
}
func (t *heartbeatTestTimer) Channel() <-chan time.Time { return t.ch }
func (t *heartbeatTestTimer) Stop() bool {
	t.mu.Lock()
	t.stopped = true
	t.mu.Unlock()
	return true
}
func (t *heartbeatTestTimer) Reset(d time.Duration) bool {
	t.mu.Lock()
	t.resets = append(t.resets, d)
	t.mu.Unlock()
	return true
}
func (t *heartbeatTestTimer) fire() {
	select {
	case t.ch <- time.Time{}:
	default:
	}
}

type heartbeatTestClock struct {
	mu     sync.Mutex
	timers []*heartbeatTestTimer
	now    time.Time
}

func (c *heartbeatTestClock) newTimer(time.Duration) sseTimer {
	timer := newHeartbeatTestTimer()
	c.mu.Lock()
	c.timers = append(c.timers, timer)
	c.mu.Unlock()
	return timer
}
func (c *heartbeatTestClock) timerSnapshot() []*heartbeatTestTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*heartbeatTestTimer(nil), c.timers...)
}

func waitHeartbeatCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("kondisi fake clock/ResponseWriter tidak terpenuhi")
}

func TestSSEHeartbeatIntervalStaysWithinProxyBudget(t *testing.T) {
	resources := &liveResource{jitterOffset: func() time.Duration { return -time.Minute }}
	if got := nextSSEHeartbeat(resources); got != sseHeartbeatMin {
		t.Fatalf("heartbeat minimum = %s, want %s", got, sseHeartbeatMin)
	}
	resources.jitterOffset = func() time.Duration { return time.Minute }
	if got := nextSSEHeartbeat(resources); got != sseHeartbeatMax {
		t.Fatalf("heartbeat maximum = %s, want %s", got, sseHeartbeatMax)
	}
	if got := nextSSEHeartbeat(nil); got < sseHeartbeatMin || got > sseHeartbeatMax {
		t.Fatalf("heartbeat default di luar 15–30 detik: %s", got)
	}
}

func TestSSEHeartbeatIndependentFromUnchangedDigest(t *testing.T) {
	clock := &heartbeatTestClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	writer := newHeartbeatTestResponseWriter()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	polled := make(chan struct{}, 1)
	var sendCalls atomic.Int32
	send := func(bool, func() time.Time) bool {
		sendCalls.Add(1)
		polled <- struct{}{}
		// Digest sama: sender sengaja tidak menulis snapshot.
		return true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSSELoop(ctx, writer, writer, &liveResource{writeTimeout: 15 * time.Second}, send, sseLoopOptions{
			maxSession:        time.Hour,
			pollInterval:      func() time.Duration { return time.Hour },
			heartbeatInterval: func() time.Duration { return 20 * time.Second },
			newTimer:          clock.newTimer,
			now:               func() time.Time { return clock.now },
		})
	}()
	waitHeartbeatCondition(t, func() bool { return len(clock.timerSnapshot()) == 3 })
	timers := clock.timerSnapshot()
	// Deadline, poll, heartbeat dibuat berurutan oleh runSSELoop.
	timers[1].fire()
	select {
	case <-polled:
	case <-time.After(2 * time.Second):
		t.Fatal("polling fake timer tidak diproses")
	}
	if body, _, _ := writer.snapshot(); body != "" {
		t.Fatalf("digest sama seharusnya tidak menulis snapshot: %q", body)
	}
	timers[2].fire()
	waitHeartbeatCondition(t, func() bool {
		body, _, _ := writer.snapshot()
		return strings.Contains(body, ": heartbeat\n\n")
	})
	if got := sendCalls.Load(); got != 1 {
		t.Fatalf("heartbeat tidak boleh memicu query/send digest; calls=%d", got)
	}
	_, flushes, deadlines := writer.snapshot()
	if flushes == 0 || len(deadlines) == 0 {
		t.Fatalf("heartbeat harus flush dan memasang write deadline; flushes=%d deadlines=%v", flushes, deadlines)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE loop tidak berhenti setelah context cancel")
	}
}

func TestSSEFrameHonorsContextClockAndWriteErrors(t *testing.T) {
	fixed := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	writer := newHeartbeatTestResponseWriter()
	if !writeSSEFrameAt(context.Background(), writer, writer, 15*time.Second, fixed, ": heartbeat\n\n") {
		t.Fatal("frame valid ditolak")
	}
	body, flushes, deadlines := writer.snapshot()
	if body != ": heartbeat\n\n" || flushes != 1 || len(deadlines) != 1 || !deadlines[0].Equal(fixed.Add(15*time.Second)) {
		t.Fatalf("frame/deadline salah: body=%q flushes=%d deadlines=%v", body, flushes, deadlines)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	before, _, _ := writer.snapshot()
	if writeSSEFrameAt(canceled, writer, writer, time.Second, fixed, ": canceled\n\n") {
		t.Fatal("frame pada context canceled harus ditolak")
	}
	after, _, _ := writer.snapshot()
	if after != before {
		t.Fatal("context canceled masih menulis frame")
	}

	failing := newHeartbeatTestResponseWriter()
	failing.deadlineErr = errors.New("deadline gagal")
	if writeSSEFrameAt(context.Background(), failing, failing, time.Second, fixed, ": heartbeat\n\n") {
		t.Fatal("error SetWriteDeadline harus menghentikan frame")
	}
	if body, _, _ := failing.snapshot(); body != "" {
		t.Fatalf("frame ditulis setelah deadline gagal: %q", body)
	}

	writeFailing := newHeartbeatTestResponseWriter()
	writeFailing.writeErr = errors.New("write gagal")
	if writeSSEFrameAt(context.Background(), writeFailing, writeFailing, time.Second, fixed, ": heartbeat\n\n") {
		t.Fatal("error write harus menghentikan frame")
	}
}
