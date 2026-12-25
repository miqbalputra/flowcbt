package users

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/config"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type totpConfirmFakeState struct {
	mu           sync.Mutex
	secret       string
	status       string
	enabled      bool
	confirmedAt  *time.Time
	keyHash      string
	requestHash  string
	secretHash   string
	backupHashes []string
	updates      int
}

type totpConfirmFakeTx struct {
	state  *totpConfirmFakeState
	locked bool
}

func newTOTPConfirmFakeState(t *testing.T) *totpConfirmFakeState {
	t.Helper()
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	return &totpConfirmFakeState{secret: secret, status: "active"}
}

func (tx *totpConfirmFakeTx) unlock() {
	if tx.locked {
		tx.locked = false
		tx.state.mu.Unlock()
	}
}

func totpConfirmNullableString(value any) string {
	if value == nil {
		return ""
	}
	text, _ := value.(string)
	return text
}

func (tx *totpConfirmFakeTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	upper := strings.Join(strings.Fields(strings.ToUpper(query)), " ")
	switch {
	case strings.Contains(upper, "FROM USERS WHERE ID=$1 FOR UPDATE"):
		tx.state.mu.Lock()
		tx.locked = true
		var confirmed any
		if tx.state.confirmedAt != nil {
			confirmed = *tx.state.confirmedAt
		}
		return sessionIssuerRow{values: []any{
			tx.state.secret, tx.state.enabled, confirmed, tx.state.status,
			tx.state.keyHash, tx.state.requestHash, tx.state.secretHash,
		}}
	case strings.Contains(upper, "UPDATE USERS SET TOTP_ENABLED=TRUE"):
		if !tx.locked {
			return sessionIssuerRow{err: fmt.Errorf("UPDATE confirm tanpa row lock")}
		}
		if tx.state.enabled || tx.state.status != "active" || len(args) != 6 || args[4] != "user-1" || args[5] != tx.state.secret {
			return sessionIssuerRow{err: pgx.ErrNoRows}
		}
		hashes, ok := args[0].([]string)
		if !ok {
			return sessionIssuerRow{err: fmt.Errorf("backup hashes type=%T", args[0])}
		}
		tx.state.enabled = true
		now := time.Now()
		tx.state.confirmedAt = &now
		tx.state.backupHashes = append([]string(nil), hashes...)
		tx.state.keyHash = totpConfirmNullableString(args[1])
		tx.state.requestHash = totpConfirmNullableString(args[2])
		tx.state.secretHash = totpConfirmNullableString(args[3])
		tx.state.updates++
		return sessionIssuerRow{values: []any{"user-1"}}
	default:
		return sessionIssuerRow{err: fmt.Errorf("query confirm tak terduga: %s", query)}
	}
}

func (tx *totpConfirmFakeTx) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("Exec tidak diharapkan pada confirm: %s", query)
}

func totpConfirmTestModule() *Module {
	return Init(app.New(&config.Config{JWTSecret: "0123456789abcdef0123456789abcdef"}, nil))
}

func runTOTPConfirmTx(m *Module, tx *totpConfirmFakeTx, key, code string) (map[string]any, error) {
	response, err := m.twofaConfirmTx(context.Background(), tx, "user-1", key, code)
	tx.unlock()
	return response, err
}

func requireTOTPConfirmError(t *testing.T, err error, code string, status int) {
	t.Helper()
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != code || apiErr.Status != status {
		t.Fatalf("error=%v, mau %s HTTP %d", err, code, status)
	}
}

func TestTOTPConfirmSequentialReplayNeverReturnsOrStoresPlaintextAgain(t *testing.T) {
	state := newTOTPConfirmFakeState(t)
	tx := &totpConfirmFakeTx{state: state}
	m := totpConfirmTestModule()
	code, err := auth.TOTPCode(state.secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const key = "11111111-1111-4111-8111-111111111111"
	first, err := runTOTPConfirmTx(m, tx, key, code)
	if err != nil || first["replay"] != false || first["backup_codes_status"] != "returned_once" {
		t.Fatalf("first confirm gagal: response=%#v err=%v", first, err)
	}
	codes, ok := first["backup_codes"].([]string)
	if !ok || len(codes) != 10 || state.updates != 1 || len(state.backupHashes) != 10 {
		t.Fatalf("first confirm harus Return 10 codes sekali: codes=%#v updates=%d hashes=%d", first["backup_codes"], state.updates, len(state.backupHashes))
	}
	for _, plain := range codes {
		for _, stored := range state.backupHashes {
			if plain == stored {
				t.Fatalf("plaintext backup code tersimpan: %q", plain)
			}
		}
	}
	if state.keyHash == key || state.requestHash == code || state.secretHash == state.secret ||
		len(state.keyHash) != 64 || len(state.requestHash) != 64 || len(state.secretHash) != 64 {
		t.Fatalf("metadata replay bukan HMAC yang aman: key=%q request=%q secret=%q", state.keyHash, state.requestHash, state.secretHash)
	}
	hashesBefore := append([]string(nil), state.backupHashes...)

	// Simulasikan response pertama hilang setelah commit. Retry body+key sama
	// tidak boleh generate code baru atau mengembalikan plaintext.
	replay, err := runTOTPConfirmTx(m, tx, key, code)
	if err != nil || replay["replay"] != true || replay["confirm_status"] != "already_confirmed" || replay["backup_codes_status"] != "not_recoverable" {
		t.Fatalf("replay contract tidak eksplisit: response=%#v err=%v", replay, err)
	}
	replayCodes, ok := replay["backup_codes"].([]string)
	if !ok || len(replayCodes) != 0 || state.updates != 1 || strings.Join(state.backupHashes, ",") != strings.Join(hashesBefore, ",") {
		t.Fatalf("replay mengubah/mengembalikan backup codes: response=%#v updates=%d", replay, state.updates)
	}

	otherCode := "000000"
	if otherCode == code {
		otherCode = "000001"
	}
	_, err = runTOTPConfirmTx(m, tx, key, otherCode)
	requireTOTPConfirmError(t, err, "IDEMPOTENCY_CONFLICT", http.StatusConflict)
	_, err = runTOTPConfirmTx(m, tx, "22222222-2222-4222-8222-222222222222", code)
	requireTOTPConfirmError(t, err, "TOTP_ALREADY_ENABLED", http.StatusConflict)
	if state.updates != 1 {
		t.Fatalf("conflict mengulang UPDATE: %d", state.updates)
	}
}

func TestTOTPConfirmLegacyWithoutKeyRemainingOneTime(t *testing.T) {
	state := newTOTPConfirmFakeState(t)
	tx := &totpConfirmFakeTx{state: state}
	m := totpConfirmTestModule()
	code, _ := auth.TOTPCode(state.secret, time.Now())
	first, err := runTOTPConfirmTx(m, tx, "", code)
	if err != nil || len(first["backup_codes"].([]string)) != 10 || state.keyHash != "" || state.requestHash != "" || state.secretHash != "" {
		t.Fatalf("legacy confirm tidak kompatibel: response=%#v err=%v metadata=%q/%q/%q", first, err, state.keyHash, state.requestHash, state.secretHash)
	}
	_, err = runTOTPConfirmTx(m, tx, "", code)
	requireTOTPConfirmError(t, err, "TOTP_ALREADY_ENABLED", http.StatusConflict)
	if state.updates != 1 {
		t.Fatalf("legacy retry mengulang UPDATE: %d", state.updates)
	}
}

func TestTOTPConfirmConcurrentSameKeyHasOneWinnerAndSafeReplays(t *testing.T) {
	for iteration := 0; iteration < 5; iteration++ {
		state := newTOTPConfirmFakeState(t)
		m := totpConfirmTestModule()
		code, _ := auth.TOTPCode(state.secret, time.Now())
		const key = "33333333-3333-4333-8333-333333333333"
		start := make(chan struct{})
		type outcome struct {
			response map[string]any
			err      error
		}
		outcomes := make(chan outcome, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				tx := &totpConfirmFakeTx{state: state}
				response, err := runTOTPConfirmTx(m, tx, key, code)
				outcomes <- outcome{response: response, err: err}
			}()
		}
		close(start)
		wg.Wait()
		close(outcomes)
		winners, replays := 0, 0
		for outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("iterasi %d: concurrent confirm error: %v", iteration, outcome.err)
			}
			if outcome.response["replay"] == true {
				replays++
				if len(outcome.response["backup_codes"].([]string)) != 0 {
					t.Fatalf("iterasi %d: replay mengembalikan plaintext", iteration)
				}
			} else {
				winners++
				if len(outcome.response["backup_codes"].([]string)) != 10 {
					t.Fatalf("iterasi %d: winner tanpa 10 codes", iteration)
				}
			}
		}
		if winners != 1 || replays != 7 || state.updates != 1 || len(state.backupHashes) != 10 {
			t.Fatalf("iterasi %d: winners=%d replays=%d updates=%d hashes=%d", iteration, winners, replays, state.updates, len(state.backupHashes))
		}
	}
}

func TestTOTPConfirmKeyValidationAndMigration(t *testing.T) {
	key, err := normalizeTOTPConfirmKey("AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA")
	if err != nil || key != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("normalisasi key salah: %q err=%v", key, err)
	}
	for _, invalid := range []string{"", "bad", totpConfirmNilUUID} {
		_, err := normalizeTOTPConfirmKey(invalid)
		requireTOTPConfirmError(t, err, "IDEMPOTENCY_KEY_INVALID", http.StatusBadRequest)
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/2fa/confirm", nil)
	req.Header.Add("Idempotency-Key", "11111111-1111-4111-8111-111111111111")
	req.Header.Add("Idempotency-Key", "11111111-1111-4111-8111-111111111111")
	_, err = totpConfirmKeyFromRequest(req)
	requireTOTPConfirmError(t, err, "IDEMPOTENCY_KEY_INVALID", http.StatusBadRequest)
	_, err = makeTOTPConfirmMetadata("short", "user-1", "11111111-1111-4111-8111-111111111111", "123456", "secret")
	requireTOTPConfirmError(t, err, "IDEMPOTENCY_SECRET_INVALID", http.StatusServiceUnavailable)

	migration := db.EmbeddedMigrations()["0018_totp_confirm_replay.up.sql"]
	upper := strings.ToUpper(migration)
	for _, fragment := range []string{
		"TOTP_CONFIRM_KEY_HASH", "TOTP_CONFIRM_REQUEST_HASH", "TOTP_CONFIRM_SECRET_HASH",
		"USERS_TOTP_CONFIRM_REPLAY_METADATA", "PREFLIGHT 0018",
	} {
		if !strings.Contains(upper, fragment) {
			t.Errorf("migration 0018 kehilangan %s", fragment)
		}
	}
	if strings.Contains(upper, "ADD COLUMN IF NOT EXISTS TOTP_BACKUP_CODES") || strings.Contains(upper, "RESPONSE_JSON") {
		t.Fatalf("migration tidak boleh menyimpan plaintext/response backup codes: %s", migration)
	}
}
