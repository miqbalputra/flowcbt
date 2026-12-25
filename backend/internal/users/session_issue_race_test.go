package users

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type staffRaceRefreshToken struct {
	id        int64
	hash      string
	userID    string
	revoked   bool
	expiresAt time.Time
}

type staffIssueRaceStore struct {
	mu             sync.Mutex
	current        staffCurrentUser
	refreshTokens  map[int64]*staffRaceRefreshToken
	nextSessionID  int64
	activeSessions int
	inserts        int
	staleInsert    bool
	tenantStatus   string
}

type staffIssueRaceExec struct {
	store        *staffIssueRaceStore
	expectedHash string
	locked       bool
	order        []string
}

func newStaffIssueRaceStore(purpose staffIssuePurpose) *staffIssueRaceStore {
	now := time.Now()
	current := activeStaffCurrentUser()
	if purpose == staffIssuePre2FA {
		current.totpEnabled = true
		current.totpSecret = "secret"
		current.confirmedAt = &now
	}
	return &staffIssueRaceStore{current: current, refreshTokens: map[int64]*staffRaceRefreshToken{}, tenantStatus: "active"}
}

func (s *staffIssueRaceStore) runIssue(m *Module, claims *auth.Claims, expected staffIssueExpectation) (map[string]any, error, *staffIssueRaceExec) {
	exec := &staffIssueRaceExec{store: s, expectedHash: expected.PasswordHash}
	resp, err := m.issueTx(context.Background(), exec, claims.UserID, "agent", claims, expected)
	if exec.locked {
		s.mu.Unlock()
	}
	return resp, err, exec
}

func (s *staffIssueRaceStore) resetPassword(newHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current.passwordHash = newHash
	for _, token := range s.refreshTokens {
		token.revoked = true
	}
	s.activeSessions = 0
}

func (f *staffIssueRaceExec) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.ToUpper(query)
	switch {
	case strings.Contains(upper, "FROM REFRESH_TOKENS") && strings.Contains(upper, "WHERE TOKEN_HASH=$1 AND TYP=$2") && !strings.Contains(upper, "FOR UPDATE"):
		f.order = append(f.order, "read_subject")
		hash := args[0].(string)
		for _, token := range f.store.refreshTokens {
			if token.hash == hash {
				return sessionIssuerRow{values: []any{token.userID, f.store.current.tenantID}}
			}
		}
		return sessionIssuerRow{err: pgx.ErrNoRows}
	case strings.Contains(upper, "FROM TENANTS") &&
		((strings.Contains(upper, "SELECT STATUS") && strings.Contains(upper, "FOR SHARE")) ||
			(strings.Contains(upper, "SELECT ID::TEXT") && strings.Contains(upper, "FOR KEY SHARE"))):
		f.store.mu.Lock()
		f.locked = true
		f.order = append(f.order, "lock_tenant")
		return sessionIssuerRow{values: []any{f.store.tenantStatus}}
	case strings.Contains(upper, "SELECT COALESCE(TENANT_ID::TEXT,'') FROM USERS") && strings.Contains(upper, "FOR UPDATE"):
		if !f.locked {
			return sessionIssuerRow{err: fmt.Errorf("logout user lock sebelum tenant")}
		}
		f.order = append(f.order, "lock_user")
		return sessionIssuerRow{values: []any{f.store.current.tenantID}}
	case strings.Contains(upper, "FROM USERS") && strings.Contains(upper, "FOR UPDATE"):
		if !f.locked {
			return sessionIssuerRow{err: fmt.Errorf("user lock sebelum tenant")}
		}
		f.order = append(f.order, "lock_user")
		current := f.store.current
		var confirmed any
		if current.confirmedAt != nil {
			confirmed = *current.confirmedAt
		}
		return sessionIssuerRow{values: []any{
			current.passwordHash, current.status, current.role, current.tenantID,
			current.totpEnabled, current.totpSecret, confirmed,
		}}
	case strings.Contains(upper, "FROM REFRESH_TOKENS RT") && strings.Contains(upper, "FOR UPDATE"):
		f.order = append(f.order, "lock_refresh")
		hash := args[0].(string)
		for _, token := range f.store.refreshTokens {
			if token.hash == hash {
				return sessionIssuerRow{values: []any{token.id, token.userID, f.store.current.tenantID}}
			}
		}
		return sessionIssuerRow{err: pgx.ErrNoRows}
	case strings.Contains(upper, "SELECT USER_ID::TEXT, REVOKED, EXPIRES_AT > NOW() FROM REFRESH_TOKENS"):
		f.order = append(f.order, "lock_refresh")
		id := args[0].(int64)
		hash := args[1].(string)
		token := f.store.refreshTokens[id]
		if token == nil || token.hash != hash {
			return sessionIssuerRow{err: pgx.ErrNoRows}
		}
		return sessionIssuerRow{values: []any{token.userID, token.revoked, token.expiresAt.After(time.Now())}}
	case strings.Contains(upper, "INSERT INTO REFRESH_TOKENS"):
		f.order = append(f.order, "insert")
		if f.store.current.passwordHash != f.expectedHash || f.store.current.status != "active" {
			f.store.staleInsert = true
		}
		f.store.nextSessionID++
		id := f.store.nextSessionID
		f.store.inserts++
		f.store.activeSessions++
		token := &staffRaceRefreshToken{
			id: id, hash: args[1].(string), userID: args[0].(string), expiresAt: args[2].(time.Time),
		}
		f.store.refreshTokens[id] = token
		return sessionIssuerRow{values: []any{id}}
	default:
		return sessionIssuerRow{err: fmt.Errorf("unexpected staff query: %s", query)}
	}
}

func (f *staffIssueRaceExec) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	upper := strings.ToUpper(query)
	if strings.Contains(upper, "WHERE ID=$1 AND TOKEN_HASH=$2") {
		f.order = append(f.order, "guard_revoke")
		id := args[0].(int64)
		hash := args[1].(string)
		token := f.store.refreshTokens[id]
		if token == nil || token.hash != hash || token.revoked || !token.expiresAt.After(time.Now()) {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		token.revoked = true
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(upper, "UPDATE REFRESH_TOKENS SET REVOKED=TRUE") && strings.Contains(upper, "WHERE USER_ID=$1 AND TYP='STAFF'") {
		f.order = append(f.order, "revoke_family")
		for _, token := range f.store.refreshTokens {
			token.revoked = true
		}
		f.store.activeSessions = 0
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected staff exec: %s", query)
}

func staffRaceExpectation(purpose staffIssuePurpose) staffIssueExpectation {
	expected := staffIssueExpectation{Purpose: purpose, PasswordHash: "hash", Role: "owner", TenantID: "tenant-1"}
	if purpose == staffIssuePre2FA {
		expected.Pre2FASID = pre2FAPasswordBinding("hash")
		expected.TOTPSecret = "secret"
	}
	return expected
}

func TestIssueTxResetBeforeIssuanceRejectsEveryPurpose(t *testing.T) {
	for _, purpose := range []staffIssuePurpose{staffIssuePassword, staffIssueRefresh, staffIssuePre2FA} {
		t.Run(fmt.Sprint(purpose), func(t *testing.T) {
			store := newStaffIssueRaceStore(purpose)
			store.resetPassword("new-hash")
			claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
			_, err, exec := store.runIssue(staffIssueTestModule(), claims, staffRaceExpectation(purpose))
			var apiErr *httpx.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "CREDENTIALS_CHANGED" {
				t.Fatalf("reset lebih dulu harus menolak issuance: %v", err)
			}
			if store.inserts != 0 || store.activeSessions != 0 || store.staleInsert || strings.Join(exec.order, ",") != "lock_tenant,lock_user" {
				t.Fatalf("stale issuance menulis session: inserts=%d active=%d stale=%v order=%#v", store.inserts, store.activeSessions, store.staleInsert, exec.order)
			}
		})
	}
}

func TestIssueTxResetRaceNeverLeavesOldCredentialSession(t *testing.T) {
	for _, purpose := range []staffIssuePurpose{staffIssuePassword, staffIssueRefresh, staffIssuePre2FA} {
		for iteration := 0; iteration < 10; iteration++ {
			store := newStaffIssueRaceStore(purpose)
			claims := &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
			start := make(chan struct{})
			var wg sync.WaitGroup
			var issueErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, issueErr, _ = store.runIssue(staffIssueTestModule(), claims, staffRaceExpectation(purpose))
			}()
			go func() {
				defer wg.Done()
				<-start
				store.resetPassword("new-hash")
			}()
			close(start)
			wg.Wait()

			if issueErr != nil {
				var apiErr *httpx.APIError
				if !errors.As(issueErr, &apiErr) || apiErr.Code != "CREDENTIALS_CHANGED" {
					t.Fatalf("purpose=%d iterasi=%d: error tak terduga: %v", purpose, iteration, issueErr)
				}
			}
			if store.staleInsert || store.activeSessions != 0 {
				t.Fatalf("purpose=%d iterasi=%d: sesi kredensial lama bertahan: stale=%v active=%d inserts=%d", purpose, iteration, store.staleInsert, store.activeSessions, store.inserts)
			}
		}
	}
}

func TestIssueTxStaffRefreshLockOrderAndReuse(t *testing.T) {
	newStore := func() *staffIssueRaceStore {
		store := newStaffIssueRaceStore(staffIssueRefresh)
		store.nextSessionID = 7
		store.refreshTokens[7] = &staffRaceRefreshToken{
			id: 7, hash: "refresh-hash", userID: "user-1", expiresAt: time.Now().Add(time.Hour),
		}
		return store
	}
	newExpectation := func() staffIssueExpectation {
		expected := staffRaceExpectation(staffIssueRefresh)
		expected.RefreshTokenID = 7
		expected.RefreshTokenHash = "refresh-hash"
		return expected
	}
	claims := func() *auth.Claims {
		return &auth.Claims{UserID: "user-1", TenantID: "tenant-1", Role: "owner", Typ: "staff"}
	}

	t.Run("sequential", func(t *testing.T) {
		store := newStore()
		resp, err, exec := store.runIssue(staffIssueTestModule(), claims(), newExpectation())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(exec.order, ",") != "lock_tenant,lock_user,lock_refresh,guard_revoke,revoke_family,insert" {
			t.Fatalf("lock order/guard tidak sesuai: %#v", exec.order)
		}
		parsed, err := auth.VerifyAccessToken("staff-session-generation-test", resp["access_token"].(string))
		if err != nil || parsed.ID != "8" {
			t.Fatalf("jti hasil refresh=%v err=%v, mau 8", parsed.ID, err)
		}
		_, err, reuseExec := store.runIssue(staffIssueTestModule(), claims(), newExpectation())
		var apiErr *httpx.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "TOKEN_INVALID" || store.inserts != 1 || store.activeSessions != 1 {
			t.Fatalf("reuse staf harus ditolak tanpa INSERT/family revoke baru: err=%v inserts=%d active=%d", err, store.inserts, store.activeSessions)
		}
		if strings.Join(reuseExec.order, ",") != "lock_tenant,lock_user,lock_refresh" {
			t.Fatalf("reuse staf memiliki efek tulis: %#v", reuseExec.order)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		for iteration := 0; iteration < 10; iteration++ {
			store := newStore()
			start := make(chan struct{})
			outcomes := make(chan error, 2)
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, err, _ := store.runIssue(staffIssueTestModule(), claims(), newExpectation())
					outcomes <- err
				}()
			}
			close(start)
			wg.Wait()
			close(outcomes)
			success, invalid := 0, 0
			for err := range outcomes {
				if err == nil {
					success++
					continue
				}
				var apiErr *httpx.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "TOKEN_INVALID" {
					invalid++
				} else {
					t.Fatalf("iterasi %d: error tak terduga: %v", iteration, err)
				}
			}
			if success != 1 || invalid != 1 || store.inserts != 1 || store.activeSessions != 1 || store.staleInsert {
				t.Fatalf("iterasi %d: success=%d invalid=%d inserts=%d active=%d stale=%v", iteration, success, invalid, store.inserts, store.activeSessions, store.staleInsert)
			}
		}
	})
}
