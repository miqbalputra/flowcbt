package reports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowcbt/backend/internal/config"
)

const (
	maxLiveCacheEntries    = 64
	maxLiveCacheBytes      = 8 << 20
	maxLiveCacheEntryBytes = 1 << 20
)

type liveCacheKey [sha256.Size]byte

type liveSnapshot struct {
	payload any
	json    []byte
	digest  [sha256.Size]byte
}

type liveCacheEntry struct {
	snapshot liveSnapshot
	expires  time.Time
	created  time.Time
	size     int
}

type liveCall struct {
	done     chan struct{}
	snapshot liveSnapshot
	err      error
}

type liveResource struct {
	mu         sync.Mutex
	cache      map[liveCacheKey]liveCacheEntry
	cacheBytes int
	flights    map[liveCacheKey]*liveCall

	cacheTTL     time.Duration
	queryTimeout time.Duration
	writeTimeout time.Duration
	sseSlots     chan struct{}
	now          func() time.Time
	jitterOffset func() time.Duration
}

func newLiveResource(cfg *config.Config) *liveResource {
	cacheTTL := 2 * time.Second
	queryTimeout := 15 * time.Second
	writeTimeout := 15 * time.Second
	maxConnections := 32
	if cfg != nil {
		if cfg.SSECacheTTL > 0 {
			cacheTTL = cfg.SSECacheTTL
		}
		if cfg.SSEQueryTimeout > 0 {
			queryTimeout = cfg.SSEQueryTimeout
		}
		if cfg.SSEWriteTimeout > 0 {
			writeTimeout = cfg.SSEWriteTimeout
		}
		if cfg.SSEMaxConnections > 0 {
			maxConnections = cfg.SSEMaxConnections
			if maxConnections > 1024 {
				maxConnections = 1024
			}
		}
	}
	return &liveResource{
		cache: make(map[liveCacheKey]liveCacheEntry), flights: make(map[liveCacheKey]*liveCall),
		cacheTTL: cacheTTL, queryTimeout: queryTimeout, writeTimeout: writeTimeout,
		sseSlots: make(chan struct{}, maxConnections), now: time.Now,
		jitterOffset: func() time.Duration {
			// Offset [-1s, +1s] mencegah seluruh EventSource melakukan query pada tick sama.
			return time.Duration(rand.Int63n(2001)-1000) * time.Millisecond
		},
	}
}

func (m *Module) liveResources() *liveResource {
	m.liveOnce.Do(func() {
		var cfg *config.Config
		if m.a != nil {
			cfg = m.a.Cfg
		}
		m.liveState = newLiveResource(cfg)
	})
	return m.liveState
}

func makeLiveCacheKey(parts ...string) liveCacheKey {
	var input strings.Builder
	for _, part := range parts {
		input.WriteString(strconv.Itoa(len(part)))
		input.WriteByte(':')
		input.WriteString(part)
		input.WriteByte('|')
	}
	return sha256.Sum256([]byte(input.String()))
}

func makeLiveSnapshot(kind string, payload any) (liveSnapshot, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return liveSnapshot{}, err
	}
	// Digest mencakup seluruh payload agar countdown dan perubahan status tidak
	// pernah disembunyikan. Snapshot yang benar-benar identik tetap di-skip SSE.
	switch kind {
	case "list":
		if _, ok := payload.([]map[string]any); !ok {
			return liveSnapshot{}, fmt.Errorf("payload live list tidak valid")
		}
	case "detail":
		if _, ok := payload.(map[string]any); !ok {
			return liveSnapshot{}, fmt.Errorf("payload live detail tidak valid")
		}
	default:
		return liveSnapshot{}, fmt.Errorf("jenis payload live tidak valid")
	}
	return liveSnapshot{payload: payload, json: encoded, digest: sha256.Sum256(encoded)}, nil
}

// get memakai cache bersama REST/SSE dan satu flight per key. Loader berjalan
// dengan context independen+timeout agar disconnect satu caller tidak membatalkan
// query untuk caller lain; setiap waiter tetap dapat meninggalkan wait lebih awal.
func (r *liveResource) get(ctx context.Context, kind string, key liveCacheKey, loader func(context.Context) (any, error)) (liveSnapshot, error) {
	r.mu.Lock()
	now := r.now()
	if entry, ok := r.cache[key]; ok && now.Before(entry.expires) {
		liveCacheHits.Add(1)
		snapshot := entry.snapshot
		r.mu.Unlock()
		return snapshot, nil
	}
	liveCacheMisses.Add(1)
	if call, ok := r.flights[key]; ok {
		r.mu.Unlock()
		return waitLiveCall(ctx, call)
	}
	call := &liveCall{done: make(chan struct{})}
	r.flights[key] = call
	r.mu.Unlock()

	go r.executeLiveLoad(ctx, kind, key, call, loader)
	return waitLiveCall(ctx, call)
}

func waitLiveCall(ctx context.Context, call *liveCall) (liveSnapshot, error) {
	select {
	case <-call.done:
		return call.snapshot, call.err
	case <-ctx.Done():
		return liveSnapshot{}, ctx.Err()
	}
}

func (r *liveResource) executeLiveLoad(ctx context.Context, kind string, key liveCacheKey, call *liveCall, loader func(context.Context) (any, error)) {
	var snapshot liveSnapshot
	var err error
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("live loader panic: %v", recovered)
			snapshot = liveSnapshot{}
		}
		r.mu.Lock()
		call.snapshot = snapshot
		call.err = err
		if err == nil {
			r.storeLiveCacheLocked(key, snapshot)
		}
		delete(r.flights, key)
		close(call.done)
		r.mu.Unlock()
	}()
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.queryTimeout)
	defer cancel()
	payload, err := loader(loadCtx)
	if err == nil {
		snapshot, err = makeLiveSnapshot(kind, payload)
	}
}

func (r *liveResource) storeLiveCacheLocked(key liveCacheKey, snapshot liveSnapshot) {
	if r.cacheTTL <= 0 || len(snapshot.json) > maxLiveCacheEntryBytes || len(snapshot.json) > maxLiveCacheBytes {
		return
	}
	now := r.now()
	for cachedKey, entry := range r.cache {
		if !now.Before(entry.expires) {
			r.cacheBytes -= entry.size
			delete(r.cache, cachedKey)
		}
	}
	if previous, ok := r.cache[key]; ok {
		r.cacheBytes -= previous.size
		delete(r.cache, key)
	}
	for len(r.cache) > 0 && (len(r.cache) >= maxLiveCacheEntries || r.cacheBytes+len(snapshot.json) > maxLiveCacheBytes) {
		var oldestKey liveCacheKey
		var oldest time.Time
		first := true
		for cachedKey, entry := range r.cache {
			if first || entry.created.Before(oldest) {
				oldestKey, oldest, first = cachedKey, entry.created, false
			}
		}
		r.cacheBytes -= r.cache[oldestKey].size
		delete(r.cache, oldestKey)
	}
	r.cache[key] = liveCacheEntry{snapshot: snapshot, expires: now.Add(r.cacheTTL), created: now, size: len(snapshot.json)}
	r.cacheBytes += len(snapshot.json)
	liveCacheEntries.Store(int64(len(r.cache)))
	liveCacheBytes.Store(int64(r.cacheBytes))
}

func (r *liveResource) tryAcquireSSE() bool {
	select {
	case r.sseSlots <- struct{}{}:
		liveSSEActive.Add(1)
		return true
	default:
		liveSSERejected.Add(1)
		return false
	}
}

func (r *liveResource) releaseSSE() {
	select {
	case <-r.sseSlots:
		liveSSEActive.Add(-1)
	default:
	}
}

func (m *Module) liveListSnapshot(ctx context.Context, tenantID string) (liveSnapshot, error) {
	key := makeLiveCacheKey("list", tenantID)
	return m.liveResources().get(ctx, "list", key, func(loadCtx context.Context) (any, error) {
		return m.loadLiveListData(loadCtx, tenantID)
	})
}

func (m *Module) liveDetailSnapshot(ctx context.Context, tenantID, examID, classID, search string) (liveSnapshot, error) {
	key := makeLiveCacheKey("detail", tenantID, examID, classID, search)
	return m.liveResources().get(ctx, "detail", key, func(loadCtx context.Context) (any, error) {
		return m.loadLiveDetailData(loadCtx, tenantID, examID, classID, search)
	})
}

// Wrapper lama mempertahankan signature REST handler; payload snapshot bersifat
// immutable setelah dipublikasikan ke cache.
func (m *Module) liveListData(ctx context.Context, tenantID string) ([]map[string]any, error) {
	snapshot, err := m.liveListSnapshot(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	items, ok := snapshot.payload.([]map[string]any)
	if !ok {
		return nil, fmt.Errorf("payload live list tidak valid")
	}
	return items, nil
}

func (m *Module) liveDetailData(ctx context.Context, tenantID, examID, classID, search string) (map[string]any, error) {
	snapshot, err := m.liveDetailSnapshot(ctx, tenantID, examID, classID, search)
	if err != nil {
		return nil, err
	}
	out, ok := snapshot.payload.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("payload live detail tidak valid")
	}
	return out, nil
}
