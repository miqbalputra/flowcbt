package students

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type studentRefreshRow struct {
	scan func(dest ...any) error
}

func (r studentRefreshRow) Scan(dest ...any) error {
	if r.scan == nil {
		return fmt.Errorf("scan tidak dikonfigurasi")
	}
	return r.scan(dest...)
}

type studentRefreshToken struct {
	id        int64
	hash      string
	userID    string
	sid       string
	tenantID  string
	revoked   bool
	expiresAt time.Time
}

type studentRefreshStore struct {
	mu           sync.Mutex
	tokens       map[string]*studentRefreshToken
	nextID       int64
	inserts      int
	status       string
	tenantStatus string
	merged       bool
}

type studentRefreshExec struct {
	store    *studentRefreshStore
	locked   bool
	tenantID string
	order    []string
	queries  []string
}

func newStudentRefreshStore(rawToken string) *studentRefreshStore {
	return &studentRefreshStore{
		tokens: map[string]*studentRefreshToken{
			auth.SHA256Hex(rawToken): {
				id: 1, hash: auth.SHA256Hex(rawToken), userID: "student-1", sid: "student-1",
				tenantID: "tenant-1", expiresAt: time.Now().Add(time.Hour),
			},
		},
		nextID: 1, status: "active", tenantStatus: "active",
	}
}

func studentRefreshTestModule() *Module {
	return Init(app.New(&config.Config{
		JWTSecret: "student-refresh-transaction-test", AccessTokenTTL: time.Hour, RefreshTokenTTL: time.Hour,
	}, nil))
}

func (s *studentRefreshStore) runRefresh(m *Module, rawToken string) (studentRefreshResult, studentRefreshExec, error) {
	exec := &studentRefreshExec{store: s}
	result, err := m.studentRefreshTx(context.Background(), exec, rawToken, "agent")
	if exec.locked {
		s.mu.Unlock()
	}
	return result, *exec, err
}

func (f *studentRefreshExec) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.ToUpper(query)
	f.queries = append(f.queries, query)
	hash, _ := args[0].(string)
	if strings.Contains(upper, "INSERT INTO REFRESH_TOKENS") {
		f.order = append(f.order, "insert")
		f.store.nextID++
		id := f.store.nextID
		token := &studentRefreshToken{
			id: id, hash: args[2].(string), userID: args[1].(string), sid: args[3].(string),
			tenantID: args[0].(string), expiresAt: args[5].(time.Time),
		}
		f.store.tokens[token.hash] = token
		f.store.inserts++
		return studentRefreshRow{scan: func(dest ...any) error {
			*(dest[0].(*int64)) = id
			return nil
		}}
	}
	if strings.Contains(upper, "FROM TENANTS") && (strings.Contains(upper, "FOR KEY SHARE") || strings.Contains(upper, "FOR SHARE")) {
		if f.locked {
			return studentRefreshRow{scan: func(...any) error { return fmt.Errorf("tenant lock ganda") }}
		}
		f.store.mu.Lock()
		f.locked = true
		f.order = append(f.order, "lock_tenant")
		status := f.store.tenantStatus
		if status == "missing" {
			return studentRefreshRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return studentRefreshRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = status
			return nil
		}}
	}
	if strings.Contains(upper, "SELECT COALESCE(TENANT_ID::TEXT,'') FROM STUDENTS") && strings.Contains(upper, "FOR UPDATE") {
		if !f.locked {
			return studentRefreshRow{scan: func(...any) error { return fmt.Errorf("logout student lock sebelum tenant") }}
		}
		f.order = append(f.order, "lock_student")
		return studentRefreshRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = f.tenantID
			return nil
		}}
	}
	if strings.Contains(upper, "FROM STUDENTS") && strings.Contains(upper, "FOR UPDATE") {
		if !f.locked {
			return studentRefreshRow{scan: func(...any) error { return fmt.Errorf("student lock sebelum tenant lock") }}
		}
		f.order = append(f.order, "lock_student")
		return studentRefreshRow{scan: func(dest ...any) error {
			if len(dest) != 3 {
				return fmt.Errorf("student lock scan destination=%d", len(dest))
			}
			*(dest[0].(*string)) = f.store.status
			*(dest[1].(*bool)) = f.store.merged
			*(dest[2].(*string)) = f.tenantID
			return nil
		}}
	}
	if strings.Contains(upper, "FROM REFRESH_TOKENS RT") && strings.Contains(upper, "FOR UPDATE") {
		if !f.locked {
			return studentRefreshRow{scan: func(...any) error { return fmt.Errorf("token lock sebelum student lock") }}
		}
		f.order = append(f.order, "lock_refresh")
		token := f.store.tokens[hash]
		if token == nil {
			return studentRefreshRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		if !strings.Contains(upper, "COALESCE(RT.SID") {
			return studentRefreshRow{scan: func(dest ...any) error {
				if len(dest) != 3 {
					return fmt.Errorf("logout refresh scan destination=%d", len(dest))
				}
				*(dest[0].(*int64)) = token.id
				*(dest[1].(*string)) = token.userID
				*(dest[2].(*string)) = token.tenantID
				return nil
			}}
		}
		return studentRefreshRow{scan: func(dest ...any) error {
			if len(dest) != 6 {
				return fmt.Errorf("refresh scan destination=%d", len(dest))
			}
			*(dest[0].(*int64)) = token.id
			*(dest[1].(*string)) = token.userID
			*(dest[2].(*string)) = token.sid
			*(dest[3].(*string)) = token.tenantID
			*(dest[4].(*bool)) = token.revoked
			*(dest[5].(*bool)) = token.expiresAt.After(time.Now())
			return nil
		}}
	}
	if strings.Contains(upper, "FROM REFRESH_TOKENS") && strings.Contains(upper, "WHERE TOKEN_HASH=$1") && !strings.Contains(upper, "FOR UPDATE") {
		f.order = append(f.order, "read_subject")
		f.store.mu.Lock()
		token := f.store.tokens[hash]
		if token != nil {
			copy := *token
			token = &copy
			f.tenantID = token.tenantID
		}
		f.store.mu.Unlock()
		if token == nil {
			return studentRefreshRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return studentRefreshRow{scan: func(dest ...any) error {
			*(dest[0].(*string)) = token.userID
			*(dest[1].(*string)) = token.tenantID
			return nil
		}}
	}
	return studentRefreshRow{scan: func(...any) error { return fmt.Errorf("unexpected query: %s", query) }}
}

func (f *studentRefreshExec) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	upper := strings.ToUpper(query)
	if strings.Contains(upper, "WHERE ID=$1 AND TOKEN_HASH=$2") {
		f.order = append(f.order, "guard_revoke")
		id := args[0].(int64)
		hash := args[1].(string)
		token := f.store.tokens[hash]
		if token == nil || token.id != id || token.revoked || !token.expiresAt.After(time.Now()) {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		token.revoked = true
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(upper, "WHERE USER_ID=$1 AND TENANT_ID=$2") {
		f.order = append(f.order, "family_revoke")
		userID, tenantID := args[0].(string), args[1].(string)
		count := 0
		for _, token := range f.store.tokens {
			if token.userID == userID && token.tenantID == tenantID && !token.revoked {
				token.revoked = true
				count++
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", count)), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
}

func TestStudentRefreshSequentialRotationThenReuseRevokesFamily(t *testing.T) {
	const rawToken = "student-refresh-old"
	store := newStudentRefreshStore(rawToken)
	m := studentRefreshTestModule()
	result, exec, err := store.runRefresh(m, rawToken)
	if err != nil || result.apiErr != nil {
		t.Fatalf("refresh valid gagal: result=%+v err=%v", result, err)
	}
	if result.invalidateUserID != "student-1" || store.inserts != 1 {
		t.Fatalf("invalidasi/INSERT tidak sesuai: result=%+v inserts=%d", result, store.inserts)
	}
	joinedQuery := strings.Join(exec.queries, "\n")
	for _, fragment := range []string{"FROM tenants WHERE id=$1 FOR SHARE", "FROM students WHERE id=$1 FOR UPDATE", "FROM refresh_tokens rt", "rt.expires_at > now()"} {
		if !strings.Contains(joinedQuery, fragment) {
			t.Errorf("query refresh tidak memuat %s: %s", fragment, joinedQuery)
		}
	}
	if strings.Contains(joinedQuery, "FOR KEY SHARE") {
		t.Errorf("issuance/refresh siswa tidak boleh kembali ke KEY SHARE: %s", joinedQuery)
	}
	newRaw := result.response["refresh_token"].(string)
	newToken := store.tokens[auth.SHA256Hex(newRaw)]
	if newToken == nil || newToken.revoked {
		t.Fatalf("token hasil rotasi tidak aktif: %+v", newToken)
	}
	parsed, err := auth.VerifyAccessToken("student-refresh-transaction-test", result.response["access_token"].(string))
	if err != nil || parsed.ID != fmt.Sprint(newToken.id) {
		t.Fatalf("jti=%q, mau id=%d err=%v", parsed.ID, newToken.id, err)
	}

	reused, reuseExec, err := store.runRefresh(m, rawToken)
	if err != nil || reused.apiErr == nil || reused.apiErr.Code != "TOKEN_REUSE_DETECTED" {
		t.Fatalf("reuse lama harus terdeteksi: result=%+v err=%v", reused, err)
	}
	if reused.invalidateUserID != "student-1" || store.inserts != 1 || newToken.revoked == false {
		t.Fatalf("reuse harus revoke family tanpa INSERT baru: result=%+v inserts=%d token=%+v", reused, store.inserts, newToken)
	}
	if strings.Join(reuseExec.order, ",") != "read_subject,lock_tenant,lock_student,lock_refresh,family_revoke" {
		t.Fatalf("jalur reuse tidak terguard: %#v", reuseExec.order)
	}
}

func TestStudentRefreshExpiredAndUnknownDoNotWrite(t *testing.T) {
	const rawToken = "student-refresh-expired"
	store := newStudentRefreshStore(rawToken)
	store.tokens[auth.SHA256Hex(rawToken)].expiresAt = time.Now().Add(-time.Minute)
	result, exec, err := store.runRefresh(studentRefreshTestModule(), rawToken)
	if err != nil || result.apiErr == nil || result.apiErr.Code != "TOKEN_INVALID" || store.inserts != 0 {
		t.Fatalf("token expired harus ditolak tanpa write: result=%+v err=%v inserts=%d", result, err, store.inserts)
	}
	if strings.Join(exec.order, ",") != "read_subject,lock_tenant,lock_student,lock_refresh" {
		t.Fatalf("expired tidak boleh revoke family/INSERT: %#v", exec.order)
	}

	unknown, _, err := store.runRefresh(studentRefreshTestModule(), "unknown")
	if err != nil || unknown.apiErr == nil || unknown.apiErr.Code != "TOKEN_INVALID" || store.inserts != 0 {
		t.Fatalf("token unknown harus ditolak tanpa write: result=%+v err=%v", unknown, err)
	}
}

func TestStudentRefreshConcurrentSameTokenDetectsReuse(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		rawToken := fmt.Sprintf("student-refresh-race-%d", iteration)
		store := newStudentRefreshStore(rawToken)
		m := studentRefreshTestModule()
		start := make(chan struct{})
		type outcome struct {
			result studentRefreshResult
			err    error
		}
		outcomes := make(chan outcome, 2)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				result, _, err := store.runRefresh(m, rawToken)
				outcomes <- outcome{result: result, err: err}
			}()
		}
		close(start)
		wg.Wait()
		close(outcomes)

		success, reuse := 0, 0
		for outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("iterasi %d: error tak terduga: %v", iteration, outcome.err)
			}
			switch {
			case outcome.result.apiErr == nil:
				success++
			case outcome.result.apiErr.Code == "TOKEN_REUSE_DETECTED":
				reuse++
			default:
				t.Fatalf("iterasi %d: API error tak terduga: %+v", iteration, outcome.result.apiErr)
			}
		}
		if success != 1 || reuse != 1 || store.inserts != 1 {
			t.Fatalf("iterasi %d: success=%d reuse=%d inserts=%d", iteration, success, reuse, store.inserts)
		}
		for hash, token := range store.tokens {
			if !token.revoked {
				t.Fatalf("iterasi %d: family tidak tercabut pada token %s: %+v", iteration, hash, token)
			}
		}
	}
}
