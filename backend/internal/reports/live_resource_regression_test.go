package reports

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"flowcbt/backend/internal/config"
)

func TestLiveResourceSingleflightAndSharedCache(t *testing.T) {
	resources := newLiveResource(&config.Config{SSECacheTTL: time.Minute, SSEQueryTimeout: time.Second, SSEMaxConnections: 2})
	key := makeLiveCacheKey("list", "tenant")
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var startedOnce sync.Once
	loader := func(ctx context.Context) (any, error) {
		calls.Add(1)
		startedOnce.Do(func() { close(started) })
		select {
		case <-release:
			return []map[string]any{{"exam_id": "e1", "close_in_seconds": int64(10)}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	const callers = 6
	results := make(chan error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			_, err := resources.get(context.Background(), "list", key, loader)
			results <- err
		}()
	}
	<-started
	// Tahan loader sementara caller lain masuk ke flight yang sama.
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader dipanggil %d kali, want 1", got)
	}
	if _, err := resources.get(context.Background(), "list", key, loader); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cache hit memicu loader lagi: %d", got)
	}
}

func TestLiveLoadContinuesAfterFirstWaiterCancels(t *testing.T) {
	resources := newLiveResource(&config.Config{SSECacheTTL: time.Minute, SSEQueryTimeout: 60 * time.Millisecond, SSEMaxConnections: 2})
	key := makeLiveCacheKey("detail", "tenant", "exam")
	started := make(chan struct{})
	var calls atomic.Int32
	loader := func(ctx context.Context) (any, error) {
		calls.Add(1)
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstResult := make(chan error, 1)
	go func() {
		_, err := resources.get(firstCtx, "detail", key, loader)
		firstResult <- err
	}()
	<-started
	cancelFirst()
	if err := <-firstResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("first waiter error = %v", err)
	}
	secondResult := make(chan error, 1)
	go func() {
		_, err := resources.get(context.Background(), "detail", key, func(ctx context.Context) (any, error) {
			calls.Add(1)
			return map[string]any{}, nil
		})
		secondResult <- err
	}()
	select {
	case err := <-secondResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("shared loader error = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared loader tidak selesai oleh timeout")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cancellation pertama memecah singleflight: calls=%d", got)
	}
}

func TestLiveSnapshotDigestTracksChangesAndSkipsIdenticalPayload(t *testing.T) {
	first, err := makeLiveSnapshot("list", []map[string]any{{"exam_id": "e1", "close_in_seconds": int64(10), "counts": map[string]any{"done": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := makeLiveSnapshot("list", []map[string]any{{"exam_id": "e1", "close_in_seconds": int64(99), "counts": map[string]any{"done": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if first.digest == second.digest {
		t.Fatal("countdown harus tetap memicu pembaruan agar tidak basi di klien")
	}
	third, err := makeLiveSnapshot("list", []map[string]any{{"exam_id": "e1", "close_in_seconds": int64(99), "counts": map[string]any{"done": 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if second.digest == third.digest {
		t.Fatal("perubahan jumlah done harus mengubah digest")
	}
	identical, err := makeLiveSnapshot("list", []map[string]any{{"exam_id": "e1", "close_in_seconds": int64(99), "counts": map[string]any{"done": 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if third.digest != identical.digest {
		t.Fatal("payload identik harus mempunyai digest sama agar event di-skip")
	}
}

func TestSSEConnectionCapAndJitterBounds(t *testing.T) {
	resources := newLiveResource(&config.Config{SSEMaxConnections: 1})
	if !resources.tryAcquireSSE() || resources.tryAcquireSSE() {
		t.Fatal("slot SSE tidak membatasi koneksi")
	}
	resources.releaseSSE()
	if !resources.tryAcquireSSE() {
		t.Fatal("slot SSE tidak dilepaskan")
	}
	resources.releaseSSE()
	base := 5 * time.Second
	if got := sseIntervalWithJitter(base, -time.Minute); got != base/2 {
		t.Fatalf("jitter minimum = %v", got)
	}
	if got := sseIntervalWithJitter(base, time.Minute); got != 2*base {
		t.Fatalf("jitter maximum = %v", got)
	}
	if got := sseIntervalWithJitter(base, 0); got != base {
		t.Fatalf("interval tanpa offset = %v", got)
	}
}

func TestLiveCountQueryHelpersAreShared(t *testing.T) {
	columns := liveCountColumnsSQL()
	if !strings.Contains(liveListSQL, columns) || !strings.Contains(liveSummarySQL, columns) {
		t.Fatal("kolom hitungan live list/detail tidak lagi memakai helper bersama")
	}
	if !strings.Contains(liveListSQL, liveAttemptCountsJoinSQL("e")) ||
		!strings.Contains(liveSummarySQL, liveAttemptCountsJoinSQL("ex")) {
		t.Fatal("join attempts live list/detail tidak lagi memakai helper bersama")
	}
}
