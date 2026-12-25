package httpmw

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
)

type fakeStatusRow struct {
	values []any
	err    error
}

func (r fakeStatusRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan destination %d != values %d", len(dest), len(r.values))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			v, ok := r.values[i].(string)
			if !ok {
				return fmt.Errorf("kolom %d bukan string: %T", i, r.values[i])
			}
			*d = v
		case *bool:
			v, ok := r.values[i].(bool)
			if !ok {
				return fmt.Errorf("kolom %d bukan bool: %T", i, r.values[i])
			}
			*d = v
		case **string:
			if r.values[i] == nil {
				*d = nil
				continue
			}
			v, ok := r.values[i].(string)
			if !ok {
				return fmt.Errorf("kolom %d bukan string nullable: %T", i, r.values[i])
			}
			*d = &v
		default:
			return fmt.Errorf("tipe scan kolom %d tidak didukung %T", i, dest[i])
		}
	}
	return nil
}

type fakeStatusQuerier struct {
	mu        sync.Mutex
	calls     int
	queries   []string
	row       fakeStatusRow
	queryFunc func(context.Context, string, ...any) pgx.Row
}

func (f *fakeStatusQuerier) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	f.mu.Lock()
	f.calls++
	f.queries = append(f.queries, query)
	fn := f.queryFunc
	row := f.row
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, query, args...)
	}
	return row
}

func (f *fakeStatusQuerier) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func statusSessionValue(record statusRecord) any {
	if !record.hasActiveSession {
		return nil
	}
	return record.latestSessionID
}

func staffRow(record statusRecord) fakeStatusRow {
	if record.missing {
		return fakeStatusRow{err: pgx.ErrNoRows}
	}
	return fakeStatusRow{values: []any{
		record.subjectStatus, record.subjectRole, record.tenantID, record.tenantStatus, statusSessionValue(record),
	}}
}

func studentRow(record statusRecord) fakeStatusRow {
	if record.missing {
		return fakeStatusRow{err: pgx.ErrNoRows}
	}
	return fakeStatusRow{values: []any{
		record.subjectStatus, record.tenantID, record.tenantStatus, record.merged, statusSessionValue(record),
	}}
}

func makeStatusClaims(typ, role, userID, tenantID string, issued time.Time) *auth.Claims {
	claims := &auth.Claims{UserID: userID, TenantID: tenantID, Role: role, Typ: typ}
	if typ == "student" {
		claims.SID = userID
	}
	claims.RegisteredClaims.ID = "1"
	claims.RegisteredClaims.IssuedAt = jwt.NewNumericDate(issued)
	claims.RegisteredClaims.ExpiresAt = jwt.NewNumericDate(issued.Add(time.Hour))
	return claims
}

func activeStaffRecord(_ time.Time) statusRecord {
	return statusRecord{
		subjectStatus: "active", subjectRole: "owner", tenantID: "tenant-1", tenantStatus: "active",
		hasActiveSession: true, latestSessionID: "1",
	}
}

func activeStudentRecord(_ time.Time) statusRecord {
	return statusRecord{
		subjectStatus: "active", tenantID: "tenant-1", tenantStatus: "active",
		hasActiveSession: true, latestSessionID: "1",
	}
}

func requireStatusCode(t *testing.T, err *httpx.APIError, wantCode string, wantHTTP int) {
	t.Helper()
	if wantCode == "" {
		if err != nil {
			t.Fatalf("status seharusnya diterima, dapat %+v", err)
		}
		return
	}
	if err == nil || err.Code != wantCode || err.Status != wantHTTP {
		t.Fatalf("error=%+v, mau code=%s HTTP=%d", err, wantCode, wantHTTP)
	}
}

func TestCurrentStatusStaffRoleStatusAndTenant(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	tests := []struct {
		name     string
		method   string
		mutate   func(*auth.Claims, *statusRecord)
		wantCode string
		wantHTTP int
	}{
		{name: "active", wantCode: ""},
		{name: "pending", mutate: func(_ *auth.Claims, r *statusRecord) { r.subjectStatus = "pending_verification" }, wantCode: "ACCOUNT_PENDING", wantHTTP: http.StatusForbidden},
		{name: "suspended", mutate: func(_ *auth.Claims, r *statusRecord) { r.subjectStatus = "suspended" }, wantCode: "ACCOUNT_SUSPENDED", wantHTTP: http.StatusForbidden},
		{name: "unknown account status", mutate: func(_ *auth.Claims, r *statusRecord) { r.subjectStatus = "baru" }, wantCode: "ACCOUNT_STATUS_INVALID", wantHTTP: http.StatusForbidden},
		{name: "role changed", mutate: func(_ *auth.Claims, r *statusRecord) { r.subjectRole = "teacher" }, wantCode: "ROLE_CHANGED", wantHTTP: http.StatusForbidden},
		{name: "tenant mismatch", mutate: func(c *auth.Claims, _ *statusRecord) { c.TenantID = "tenant-lain" }, wantCode: "TENANT_MISMATCH", wantHTTP: http.StatusForbidden},
		{name: "tenant missing", mutate: func(_ *auth.Claims, r *statusRecord) { r.tenantID = ""; r.tenantStatus = "" }, wantCode: "TENANT_NOT_FOUND", wantHTTP: http.StatusForbidden},
		{name: "tenant suspended", mutate: func(_ *auth.Claims, r *statusRecord) { r.tenantStatus = "suspended" }, wantCode: "TENANT_SUSPENDED", wantHTTP: http.StatusForbidden},
		{name: "read only GET", mutate: func(_ *auth.Claims, r *statusRecord) { r.tenantStatus = "read_only" }, method: http.MethodGet, wantCode: ""},
		{name: "read only POST", mutate: func(_ *auth.Claims, r *statusRecord) { r.tenantStatus = "read_only" }, method: http.MethodPost, wantCode: "TENANT_READ_ONLY", wantHTTP: http.StatusForbidden},
		{name: "unknown tenant status", mutate: func(_ *auth.Claims, r *statusRecord) { r.tenantStatus = "baru" }, wantCode: "TENANT_STATUS_INVALID", wantHTTP: http.StatusForbidden},
		{name: "session revoked", mutate: func(_ *auth.Claims, r *statusRecord) {
			r.hasActiveSession = false
			r.latestSessionID = ""
		}, wantCode: "SESSION_REVOKED", wantHTTP: http.StatusUnauthorized},
		{name: "old session generation", mutate: func(_ *auth.Claims, r *statusRecord) {
			r.latestSessionID = "2"
		}, wantCode: "SESSION_REVOKED", wantHTTP: http.StatusUnauthorized},
		{name: "legacy access token requires refresh", mutate: func(c *auth.Claims, _ *statusRecord) {
			c.ID = ""
		}, wantCode: "SESSION_LEGACY_REAUTH", wantHTTP: http.StatusUnauthorized},
		{name: "subject missing", mutate: func(_ *auth.Claims, r *statusRecord) { r.missing = true }, wantCode: "SESSION_INVALID", wantHTTP: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued)
			record := activeStaffRecord(issued)
			if tc.mutate != nil {
				tc.mutate(claims, &record)
			}
			querier := &fakeStatusQuerier{row: staffRow(record)}
			checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{DisableCache: true, Now: func() time.Time { return issued }})
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			err := checker.Check(context.Background(), claims, method)
			requireStatusCode(t, err, tc.wantCode, tc.wantHTTP)
		})
	}
}

func TestCurrentStatusSuperadminWithoutTenant(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	record := activeStaffRecord(issued)
	record.subjectRole = "superadmin"
	record.tenantID = ""
	record.tenantStatus = ""
	claims := makeStatusClaims("staff", "superadmin", "root-1", "", issued)
	checker := NewCurrentStatusChecker(&fakeStatusQuerier{row: staffRow(record)}, CurrentStatusOptions{DisableCache: true})
	if err := checker.Check(context.Background(), claims, http.MethodGet); err != nil {
		t.Fatalf("superadmin tanpa tenant harus tetap valid: %+v", err)
	}
	claims.TenantID = "tenant-1"
	requireStatusCode(t, checker.Check(context.Background(), claims, http.MethodGet), "TENANT_MISMATCH", http.StatusForbidden)
}

func TestCurrentStatusStudentAndClaimShape(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	tests := []struct {
		name      string
		mutate    func(*auth.Claims, *statusRecord)
		wantCode  string
		wantHTTP  int
		wantCalls int
	}{
		{name: "active", wantCode: "", wantCalls: 1},
		{name: "inactive", mutate: func(_ *auth.Claims, r *statusRecord) { r.subjectStatus = "inactive" }, wantCode: "STUDENT_INACTIVE", wantHTTP: http.StatusForbidden, wantCalls: 1},
		{name: "merged", mutate: func(_ *auth.Claims, r *statusRecord) { r.merged = true }, wantCode: "STUDENT_MERGED", wantHTTP: http.StatusForbidden, wantCalls: 1},
		{name: "tenant suspended", mutate: func(_ *auth.Claims, r *statusRecord) { r.tenantStatus = "suspended" }, wantCode: "TENANT_SUSPENDED", wantHTTP: http.StatusForbidden, wantCalls: 1},
		{name: "SID mismatch", mutate: func(c *auth.Claims, _ *statusRecord) { c.SID = "student-lain" }, wantCode: "INVALID_TOKEN_TYPE", wantHTTP: http.StatusUnauthorized, wantCalls: 0},
		{name: "pre2fa", mutate: func(c *auth.Claims, _ *statusRecord) { c.Typ = "pre2fa" }, wantCode: "UNAUTHORIZED", wantHTTP: http.StatusUnauthorized, wantCalls: 0},
		{name: "staff student role", mutate: func(c *auth.Claims, _ *statusRecord) { c.Typ = "staff" }, wantCode: "INVALID_TOKEN_TYPE", wantHTTP: http.StatusUnauthorized, wantCalls: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			claims := makeStatusClaims("student", "student", "student-1", "tenant-1", issued)
			record := activeStudentRecord(issued)
			if tc.mutate != nil {
				tc.mutate(claims, &record)
			}
			querier := &fakeStatusQuerier{row: studentRow(record)}
			checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{DisableCache: true})
			err := checker.Check(context.Background(), claims, http.MethodGet)
			requireStatusCode(t, err, tc.wantCode, tc.wantHTTP)
			if got := querier.callCount(); got != tc.wantCalls {
				t.Fatalf("query calls=%d, mau %d", got, tc.wantCalls)
			}
		})
	}
}

func TestCurrentStatusFailClosedDBErrorAndTimeout(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued)

	t.Run("DB error tidak di-cache", func(t *testing.T) {
		querier := &fakeStatusQuerier{row: fakeStatusRow{err: errors.New("db down")}}
		checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{})
		for i := 0; i < 2; i++ {
			requireStatusCode(t, checker.Check(context.Background(), claims, http.MethodGet), "STATUS_CHECK_UNAVAILABLE", http.StatusServiceUnavailable)
		}
		if querier.callCount() != 2 {
			t.Fatalf("error DB harus selalu fail-closed tanpa cache, calls=%d", querier.callCount())
		}
	})

	t.Run("timeout", func(t *testing.T) {
		querier := &fakeStatusQuerier{queryFunc: func(ctx context.Context, _ string, _ ...any) pgx.Row {
			<-ctx.Done()
			return fakeStatusRow{err: ctx.Err()}
		}}
		checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{DBTimeout: 25 * time.Millisecond})
		started := time.Now()
		requireStatusCode(t, checker.Check(context.Background(), claims, http.MethodGet), "STATUS_CHECK_TIMEOUT", http.StatusServiceUnavailable)
		if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
			t.Fatalf("timeout DB tidak dibatasi: %s", elapsed)
		}
	})

	t.Run("querier nil", func(t *testing.T) {
		checker := NewCurrentStatusChecker(nil, CurrentStatusOptions{})
		requireStatusCode(t, checker.Check(context.Background(), claims, http.MethodGet), "STATUS_CHECK_UNAVAILABLE", http.StatusServiceUnavailable)
	})

}

func TestCurrentStatusCacheTTLBoundAndInvalidate(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	issued := now.Add(-time.Minute)
	claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued)
	record := activeStaffRecord(issued)
	querier := &fakeStatusQuerier{row: staffRow(record)}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{
		CacheTTL: 2 * time.Second,
		Now:      func() time.Time { return now },
	})
	for i := 0; i < 2; i++ {
		if err := checker.Check(context.Background(), claims, http.MethodGet); err != nil {
			t.Fatal(err)
		}
	}
	if querier.callCount() != 1 {
		t.Fatalf("cache hit harus mengurangi query, calls=%d", querier.callCount())
	}
	now = now.Add(3 * time.Second)
	if err := checker.Check(context.Background(), claims, http.MethodGet); err != nil {
		t.Fatal(err)
	}
	if querier.callCount() != 2 {
		t.Fatalf("TTL kedaluwarsa harus query lagi, calls=%d", querier.callCount())
	}
	checker.Invalidate("user-1", "staff")
	if err := checker.Check(context.Background(), claims, http.MethodGet); err != nil {
		t.Fatal(err)
	}
	if querier.callCount() != 3 {
		t.Fatalf("invalidasi harus menghapus cache, calls=%d", querier.callCount())
	}
}

func TestCurrentStatusCacheMaxEntries(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	record := activeStaffRecord(issued)
	querier := &fakeStatusQuerier{row: staffRow(record)}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{CacheMaxEntries: 2})
	for _, userID := range []string{"user-1", "user-2", "user-3"} {
		claims := makeStatusClaims("staff", "owner", userID, "tenant-1", issued)
		if err := checker.Check(context.Background(), claims, http.MethodGet); err != nil {
			t.Fatal(err)
		}
	}
	checker.mu.Lock()
	entries := len(checker.cache)
	checker.mu.Unlock()
	if entries > 2 {
		t.Fatalf("cache melebihi batas: %d", entries)
	}
}

func TestInvalidateRemovesAllSessionGenerationsForSubject(t *testing.T) {
	checker := NewCurrentStatusChecker(nil, CurrentStatusOptions{})
	now := time.Now()
	entry := statusCacheEntry{record: activeStaffRecord(now), stored: now, expires: now.Add(time.Minute)}
	checker.cache["staff:user-1:session:1"] = entry
	checker.cache["staff:user-1:session:2"] = entry
	checker.cache["staff:user-1:legacy"] = entry
	checker.cache["staff:user-2:session:1"] = entry
	checker.flights["staff:user-1:session:3"] = &statusFlight{done: make(chan struct{})}
	checker.flights["staff:user-2:session:1"] = &statusFlight{done: make(chan struct{})}

	checker.Invalidate("user-1", "staff")
	if len(checker.cache) != 1 || checker.cache["staff:user-2:session:1"].expires != entry.expires {
		t.Fatalf("invalidasi harus menghapus semua generasi user-1 saja: %#v", checker.cache)
	}
	if len(checker.flights) != 1 || checker.flights["staff:user-2:session:1"] == nil {
		t.Fatalf("invalidasi flight tidak scoped per subjek: %#v", checker.flights)
	}
}

func TestCurrentStatusSingleflight(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	record := activeStaffRecord(issued)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	querier := &fakeStatusQuerier{queryFunc: func(context.Context, string, ...any) pgx.Row {
		calls.Add(1)
		once.Do(func() { close(started) })
		<-release
		return staffRow(record)
	}}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{DBTimeout: 5 * time.Second})
	claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued)

	const goroutines = 12
	var wg sync.WaitGroup
	errs := make(chan *httpx.APIError, goroutines)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs <- checker.Check(context.Background(), claims, http.MethodGet)
	}()
	<-started
	for i := 1; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- checker.Check(context.Background(), claims, http.MethodGet)
		}()
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		checker.mu.Lock()
		waiters := 0
		for _, flight := range checker.flights {
			waiters += flight.waiters
		}
		checker.mu.Unlock()
		if waiters == goroutines-1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiter singleflight tidak lengkap: %d", waiters)
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("check konkuren gagal: %+v", err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("singleflight query calls=%d, mau 1", got)
	}
}

func TestStatusFlightBoundFailClosedAndRecovers(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	record := activeStaffRecord(issued)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	querier := &fakeStatusQuerier{queryFunc: func(context.Context, string, ...any) pgx.Row {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return staffRow(record)
	}}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{MaxFlights: 1, DBTimeout: 5 * time.Second})
	firstClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued)
	secondClaims := makeStatusClaims("staff", "owner", "user-2", "tenant-1", issued)
	firstDone := make(chan *httpx.APIError, 1)
	go func() { firstDone <- checker.Check(context.Background(), firstClaims, http.MethodGet) }()
	<-started

	requireStatusCode(t, checker.Check(context.Background(), secondClaims, http.MethodGet), "STATUS_CHECK_BUSY", http.StatusServiceUnavailable)
	if got := calls.Load(); got != 1 {
		t.Fatalf("flight penuh tidak boleh memicu query baru: %d", got)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := checker.Check(context.Background(), secondClaims, http.MethodGet); err != nil {
		t.Fatalf("checker harus pulih setelah slot kosong: %+v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("query setelah pemulihan=%d, mau 2", got)
	}
}

func TestInvalidateDuringFlightPreventsStaleCacheWrite(t *testing.T) {
	base := time.Now().Truncate(time.Second).Add(-time.Minute)
	oldRecord := activeStaffRecord(base)
	newRecord := activeStaffRecord(base)
	newRecord.subjectStatus = "suspended"
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	querier := &fakeStatusQuerier{queryFunc: func(context.Context, string, ...any) pgx.Row {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			return staffRow(oldRecord)
		}
		return staffRow(newRecord)
	}}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{DBTimeout: 5 * time.Second})
	claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", base)

	firstDone := make(chan *httpx.APIError, 1)
	go func() { firstDone <- checker.Check(context.Background(), claims, http.MethodGet) }()
	<-firstStarted
	checker.Invalidate("user-1", "staff")

	// Request baru tidak boleh joins flight lama dan harus melihat status baru.
	requireStatusCode(t, checker.Check(context.Background(), claims, http.MethodGet), "ACCOUNT_SUSPENDED", http.StatusForbidden)
	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatalf("waiter yang telanjur joins flight lama: %+v", err)
	}

	// Flight lama tidak boleh menimpa record baru di cache; request ketiga
	// tetap ditolak tanpa query ketiga.
	requireStatusCode(t, checker.Check(context.Background(), claims, http.MethodGet), "ACCOUNT_SUSPENDED", http.StatusForbidden)
	if got := calls.Load(); got != 2 {
		t.Fatalf("cache terkontaminasi flight lama atau query berlebih: calls=%d", got)
	}
}

func TestSessionGenerationLoginRefreshLogoutAndReset(t *testing.T) {
	base := time.Now().Truncate(time.Second).Add(-time.Minute)
	record := activeStaffRecord(base)
	querier := &fakeStatusQuerier{queryFunc: func(context.Context, string, ...any) pgx.Row {
		return staffRow(record)
	}}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{})
	loginClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", base)
	if err := checker.Check(context.Background(), loginClaims, http.MethodGet); err != nil {
		t.Fatalf("request setelah login harus valid: %+v", err)
	}

	// Refresh menerbitkan id generasi baru. IssuedAt sengaja sama untuk
	// membuktikan bahwa validasi tidak lagi bergantung pada timestamp.
	record.latestSessionID = "2"
	checker.Invalidate("user-1", "staff")
	refreshedClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", base)
	refreshedClaims.ID = "2"
	requireStatusCode(t, checker.Check(context.Background(), loginClaims, http.MethodGet), "SESSION_REVOKED", http.StatusUnauthorized)
	if err := checker.Check(context.Background(), refreshedClaims, http.MethodGet); err != nil {
		t.Fatalf("access token baru setelah refresh harus valid: %+v", err)
	}

	// Logout mencabut row aktif; token lama dan token hasil refresh ditolak.
	record.hasActiveSession = false
	record.latestSessionID = ""
	checker.Invalidate("user-1", "staff")
	requireStatusCode(t, checker.Check(context.Background(), loginClaims, http.MethodGet), "SESSION_REVOKED", http.StatusUnauthorized)
	requireStatusCode(t, checker.Check(context.Background(), refreshedClaims, http.MethodGet), "SESSION_REVOKED", http.StatusUnauthorized)

	// Login lagi lalu reset password: reset juga mencabut access token stateless
	// melalui generasi DB, bukan hanya menghapus refresh token.
	record.hasActiveSession = true
	record.latestSessionID = "3"
	checker.Invalidate("user-1", "staff")
	afterLoginClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", base)
	afterLoginClaims.ID = "3"
	if err := checker.Check(context.Background(), afterLoginClaims, http.MethodGet); err != nil {
		t.Fatalf("sesi sebelum reset harus valid: %+v", err)
	}
	record.hasActiveSession = false
	record.latestSessionID = ""
	checker.Invalidate("user-1", "staff")
	requireStatusCode(t, checker.Check(context.Background(), afterLoginClaims, http.MethodGet), "SESSION_REVOKED", http.StatusUnauthorized)

	// Legacy dibedakan dari revokasi eksplisit. Dengan row aktif ia diarahkan
	// ke refresh; tanpa row aktif ia benar-benar dianggap revoked.
	record.hasActiveSession = true
	record.latestSessionID = "4"
	checker.Invalidate("user-1", "staff")
	legacyClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", base)
	legacyClaims.ID = ""
	requireStatusCode(t, checker.Check(context.Background(), legacyClaims, http.MethodGet), "SESSION_LEGACY_REAUTH", http.StatusUnauthorized)
	record.hasActiveSession = false
	record.latestSessionID = ""
	checker.Invalidate("user-1", "staff")
	requireStatusCode(t, checker.Check(context.Background(), legacyClaims, http.MethodGet), "SESSION_REVOKED", http.StatusUnauthorized)
}

func TestSessionCacheAdmitsNewGenerationAndBoundsOldTokenTTL(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	record := activeStaffRecord(now)
	querier := &fakeStatusQuerier{queryFunc: func(context.Context, string, ...any) pgx.Row {
		return staffRow(record)
	}}
	checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{
		CacheTTL: 2 * time.Second,
		Now:      func() time.Time { return now },
	})
	oldClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", now)
	if err := checker.Check(context.Background(), oldClaims, http.MethodGet); err != nil {
		t.Fatal(err)
	}

	// Simulasikan rotasi pada instance lain: cache lama sengaja tidak
	// diinvalidasi. Key session baru tetap miss dan token baru tidak terkunci.
	record.latestSessionID = "2"
	newClaims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", now)
	newClaims.ID = "2"
	if err := checker.Check(context.Background(), newClaims, http.MethodGet); err != nil {
		t.Fatalf("token generasi baru tertahan cache lama: %+v", err)
	}
	// Token lama boleh bertahan hanya selama TTL pada instance tersebut.
	if err := checker.Check(context.Background(), oldClaims, http.MethodGet); err != nil {
		t.Fatalf("batas TTL cache tidak sesuai: %+v", err)
	}
	now = now.Add(3 * time.Second)
	requireStatusCode(t, checker.Check(context.Background(), oldClaims, http.MethodGet), "SESSION_REVOKED", http.StatusUnauthorized)
	if err := checker.Check(context.Background(), newClaims, http.MethodGet); err != nil {
		t.Fatalf("token generasi aktif harus tetap valid setelah TTL: %+v", err)
	}
}

func signStatusTestToken(t *testing.T, secret string, claims *auth.Claims) string {
	t.Helper()
	var token string
	var err error
	if claims.Typ == "pre2fa" || claims.ID == "" {
		token, err = auth.SignAccessToken(secret, claims, time.Hour)
	} else {
		token, err = SignSessionAccessToken(secret, claims, time.Hour, claims.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestRequireAuthRoleBeforeStatusAndPre2FA(t *testing.T) {
	const secret = "status-middleware-secret"
	issued := time.Now().Truncate(time.Second)
	newHandler := func(checker *CurrentStatusChecker, called *bool) http.Handler {
		return WithCurrentStatusChecker(checker)(RequireAuth(secret, "owner")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*called = true
			if ctxinfo.Claims(r.Context()) == nil {
				t.Error("claims tidak diteruskan")
			}
			w.WriteHeader(http.StatusOK)
		})))
	}

	t.Run("role ditolak sebelum query", func(t *testing.T) {
		querier := &fakeStatusQuerier{row: staffRow(activeStaffRecord(issued))}
		checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{})
		called := false
		h := newHandler(checker, &called)
		token := signStatusTestToken(t, secret, makeStatusClaims("student", "student", "student-1", "tenant-1", issued))
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden || called || querier.callCount() != 0 {
			t.Fatalf("role harus ditolak tanpa query: code=%d called=%v calls=%d", rr.Code, called, querier.callCount())
		}
	})

	t.Run("pre2fa ditolak sebelum query", func(t *testing.T) {
		querier := &fakeStatusQuerier{row: staffRow(activeStaffRecord(issued))}
		checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{})
		called := false
		h := newHandler(checker, &called)
		claims := makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued)
		claims.Typ = "pre2fa"
		token := signStatusTestToken(t, secret, claims)
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized || called || querier.callCount() != 0 {
			t.Fatalf("pre2fa harus ditolak tanpa query: code=%d called=%v calls=%d", rr.Code, called, querier.callCount())
		}
	})

	t.Run("active staff diteruskan", func(t *testing.T) {
		record := activeStaffRecord(time.Now())
		querier := &fakeStatusQuerier{row: staffRow(record)}
		checker := NewCurrentStatusChecker(querier, CurrentStatusOptions{})
		called := false
		h := newHandler(checker, &called)
		token := signStatusTestToken(t, secret, makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued))
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || !called {
			t.Fatalf("staff aktif harus diteruskan: code=%d body=%s", rr.Code, rr.Body.String())
		}
	})

	t.Run("suspended staff ditolak", func(t *testing.T) {
		record := activeStaffRecord(time.Now())
		record.subjectStatus = "suspended"
		checker := NewCurrentStatusChecker(&fakeStatusQuerier{row: staffRow(record)}, CurrentStatusOptions{})
		called := false
		h := newHandler(checker, &called)
		token := signStatusTestToken(t, secret, makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued))
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden || called || !strings.Contains(rr.Body.String(), "ACCOUNT_SUSPENDED") {
			t.Fatalf("suspended harus fail-closed: code=%d body=%s", rr.Code, rr.Body.String())
		}
	})
}

func TestRequireAuthQueryAndOptionalAuthUseCurrentStatus(t *testing.T) {
	const secret = "status-query-secret"
	issued := time.Now().Truncate(time.Second)
	record := activeStaffRecord(time.Now())
	checker := NewCurrentStatusChecker(&fakeStatusQuerier{row: staffRow(record)}, CurrentStatusOptions{})
	called := false
	h := WithCurrentStatusChecker(checker)(RequireAuthQueryOrHeader(secret, "owner")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})))
	token := signStatusTestToken(t, secret, makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued))
	req := httptest.NewRequest(http.MethodGet, "/x?token="+token, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !called {
		t.Fatalf("query token aktif harus diteruskan: %d %s", rr.Code, rr.Body.String())
	}

	optionalCalled := false
	optional := WithCurrentStatusChecker(checker)(OptionalAuth(secret)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		optionalCalled = true
		w.WriteHeader(http.StatusOK)
	})))
	rr = httptest.NewRecorder()
	optional.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/public", nil))
	if rr.Code != http.StatusOK || !optionalCalled {
		t.Fatalf("optional auth anonim harus tetap publik: %d", rr.Code)
	}
}

func TestStatusQueriesIncludeCurrentStatusAndActiveSession(t *testing.T) {
	issued := time.Now().Truncate(time.Second)
	staffQuerier := &fakeStatusQuerier{row: staffRow(activeStaffRecord(issued))}
	staffChecker := NewCurrentStatusChecker(staffQuerier, CurrentStatusOptions{DisableCache: true})
	_ = staffChecker.Check(context.Background(), makeStatusClaims("staff", "owner", "user-1", "tenant-1", issued), http.MethodGet)
	studentQuerier := &fakeStatusQuerier{row: studentRow(activeStudentRecord(issued))}
	studentChecker := NewCurrentStatusChecker(studentQuerier, CurrentStatusOptions{DisableCache: true})
	_ = studentChecker.Check(context.Background(), makeStatusClaims("student", "student", "student-1", "tenant-1", issued), http.MethodGet)

	joined := strings.Join(append(staffQuerier.queries, studentQuerier.queries...), "\n")
	for _, fragment := range []string{"u.status", "s.status", "t.status", "s.merged_into_id", "rt.revoked=false", "rt.expires_at > now()", "rt.id::text", "ORDER BY rt.id DESC", "latest_session_id"} {
		if !strings.Contains(joined, fragment) {
			t.Errorf("query status tidak memuat %s", fragment)
		}
	}
}
