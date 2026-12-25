package httpmw

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// LogoutCSRFHeader adalah custom header yang memicu preflight pada browser
	// cross-origin. Cookie SameSite tetap dipakai sebagai lapisan tambahan,
	// bukan pengganti header ini.
	LogoutCSRFHeader = "X-FlowCBT-Logout"
	LogoutCSRFValue  = "1"
	maxAuthBodyBytes = 64 << 10
)

func ValidLogoutCSRF(r *http.Request) bool {
	values := r.Header.Values(LogoutCSRFHeader)
	return len(values) == 1 && values[0] == LogoutCSRFValue
}

func LogoutCSRFError() *httpx.APIError {
	return httpx.NewErr(http.StatusForbidden, "LOGOUT_CSRF_REQUIRED", "Header X-FlowCBT-Logout: 1 wajib pada logout")
}

type refreshCredentialPair struct {
	body   string
	cookie string
}

// readRefreshCredentialPair membaca body dan cookie secara independen. Body
// dibatasi kecil dan token tidak pernah dicatat. Pemanggil refresh lama tetap
// memakai precedence body, sedangkan logout memproses KEDUA credential.
func readRefreshCredentialPair(r *http.Request, cookieName string) (refreshCredentialPair, error) {
	var pair refreshCredentialPair
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if r.Body != nil {
		defer r.Body.Close()
		r.Body = http.MaxBytesReader(nil, r.Body, maxAuthBodyBytes)
		dec := json.NewDecoder(r.Body)
		err := dec.Decode(&body)
		if err != nil && !errors.Is(err, io.EOF) {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return pair, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Body autentikasi terlalu besar")
			}
			return pair, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON tidak valid")
		}
		if err == nil {
			var extra any
			extraErr := dec.Decode(&extra)
			if extraErr == nil {
				return pair, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON harus satu objek")
			}
			if !errors.Is(extraErr, io.EOF) {
				return pair, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON tidak valid")
			}
		}
	}
	pair.body = strings.TrimSpace(body.RefreshToken)
	if cookieName != "" {
		if cookie, err := r.Cookie(cookieName); err == nil {
			pair.cookie = strings.TrimSpace(cookie.Value)
		}
	}
	return pair, nil
}

// RefreshTokenFromRequest mempertahankan kontrak endpoint refresh lama:
// body terlebih dahulu, cookie hanya sebagai fallback.
func RefreshTokenFromRequest(r *http.Request, cookieName string) (string, error) {
	pair, err := readRefreshCredentialPair(r, cookieName)
	if err != nil {
		return "", err
	}
	if pair.body != "" {
		return pair.body, nil
	}
	return pair.cookie, nil
}

// RefreshTokensFromRequest adalah kontrak logout semua-credential. Sort hanya
// menstabilkan urutan baca; lock order canonical ditentukan dari identitas
// tenant/subject di RevokeLogoutCredentialsTx, bukan dari raw token.
func RefreshTokensFromRequest(r *http.Request, cookieName string) ([]string, error) {
	pair, err := readRefreshCredentialPair(r, cookieName)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, 2)
	tokens := make([]string, 0, 2)
	for _, token := range []string{pair.body, pair.cookie} {
		if token == "" {
			continue
		}
		if _, exists := seen[token]; exists {
			continue
		}
		seen[token] = struct{}{}
		tokens = append(tokens, token)
	}
	sort.Strings(tokens)
	return tokens, nil
}

// HasLogoutAccessCredential membedakan header kosong dari access token yang
// dipresentasikan tetapi invalid/expired. Access valid/invalid/expired mendapat
// respons generik yang sama; header kosong tetap dianggap missing credential.
func HasLogoutAccessCredential(r *http.Request) bool {
	for _, value := range r.Header.Values("Authorization") {
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

// LogoutTx adalah subset pgx.Tx yang dibutuhkan revokasi. Seluruh fungsi di
// bawah harus dipanggil di dalam SATU transaksi Admin milik caller.
type LogoutTx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LogoutTxRunner adalah WithAdminTx milik caller. Helper retry sengaja tidak
// mengimpor internal/db agar kebijakan logout tetap dapat diuji independen.
type LogoutTxRunner func(context.Context, func(pgx.Tx) error) error

const (
	logoutTxMaxAttempts = 3
	logoutTxRetryBudget = 5 * time.Second
)

func retryableLogoutTxError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

// RunLogoutTxWithRetry mengulang HANYA serialization failure/deadlock yang
// idempoten. Seluruh attempt memakai satu context/budget; error lain langsung
// kembali ke handler sehingga respons tetap unconfirmed dan cookie dipertahankan.
func RunLogoutTxWithRetry(ctx context.Context, runner LogoutTxRunner, fn func(context.Context, pgx.Tx) error) error {
	if runner == nil || fn == nil {
		return errors.New("logout transaction runner dan callback wajib diisi")
	}
	retryCtx, cancel := context.WithTimeout(ctx, logoutTxRetryBudget)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < logoutTxMaxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-retryCtx.Done():
				return retryCtx.Err()
			case <-time.After(time.Duration(25*attempt) * time.Millisecond):
			}
		}
		lastErr = runner(retryCtx, func(tx pgx.Tx) error { return fn(retryCtx, tx) })
		if lastErr == nil {
			return nil
		}
		if !retryableLogoutTxError(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

type LogoutRevocation struct {
	SubjectID string
	TenantID  string
	Revoked   bool
}

func validLogoutType(typ string) bool { return typ == "staff" || typ == "student" }

func lockLogoutTenant(ctx context.Context, tx LogoutTx, tenantID string) error {
	if tenantID == "" {
		return nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM tenants WHERE id=$1 FOR KEY SHARE`, tenantID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Logout tetap berusaha mencabut token yatim; jangan mengubah error
		// credential menjadi oracle atau membiarkan row lock salah urutan.
		return nil
	}
	return err
}

func lockLogoutSubject(ctx context.Context, tx LogoutTx, typ, subjectID string) (string, bool, error) {
	var table string
	switch typ {
	case "staff":
		table = "users"
	case "student":
		table = "students"
	default:
		return "", false, errors.New("tipe logout tidak valid")
	}
	// table berasal dari switch konstanta, bukan input request.
	var currentTenantID string
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(tenant_id::text,'') FROM `+table+` WHERE id=$1 FOR UPDATE`, subjectID).Scan(&currentTenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return currentTenantID, true, nil
}

func revokeLogoutFamily(ctx context.Context, tx LogoutTx, typ, subjectID, tenantID string) error {
	var err error
	if typ == "staff" {
		_, err = tx.Exec(ctx, `
			UPDATE refresh_tokens SET revoked=true
			WHERE user_id=$1 AND typ='staff' AND revoked=false`, subjectID)
		return err
	}
	if typ == "student" && tenantID != "" {
		_, err = tx.Exec(ctx, `
			UPDATE refresh_tokens SET revoked=true
			WHERE user_id=$1 AND tenant_id=$2 AND typ='student' AND revoked=false`, subjectID, tenantID)
		return err
	}
	return errors.New("family logout siswa memerlukan tenant")
}

type logoutCredentialIdentity struct {
	hash       string
	subjectID  string
	tenantID   string
	accessOnly bool
}

// lookupLogoutRefreshIdentity hanya membaca identitas tanpa lock. Fase ini
// dipisahkan agar multi-credential dapat diurutkan sebelum ada FOR UPDATE.
func lookupLogoutRefreshIdentity(ctx context.Context, tx LogoutTx, rawToken, typ string) (logoutCredentialIdentity, error) {
	identity := logoutCredentialIdentity{hash: auth.SHA256Hex(rawToken)}
	err := tx.QueryRow(ctx, `
		SELECT user_id::text, COALESCE(tenant_id::text,'')
		FROM refresh_tokens
		WHERE token_hash=$1 AND typ=$2`, identity.hash, typ).Scan(&identity.subjectID, &identity.tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return logoutCredentialIdentity{}, nil
	}
	if err != nil {
		return logoutCredentialIdentity{}, err
	}
	return identity, nil
}

// revokeResolvedRefreshFamilyTx mengunci identitas yang sudah di-resolve dan
// memvalidasi ulang token row setelah subject lock berhasil diperoleh.
func revokeResolvedRefreshFamilyTx(ctx context.Context, tx LogoutTx, typ string, identity logoutCredentialIdentity) (LogoutRevocation, error) {
	var result LogoutRevocation
	if identity.subjectID == "" || (typ == "student" && identity.tenantID == "") {
		return result, nil
	}
	if err := lockLogoutTenant(ctx, tx, identity.tenantID); err != nil {
		return result, err
	}
	currentTenantID, found, err := lockLogoutSubject(ctx, tx, typ, identity.subjectID)
	if err != nil {
		return result, err
	}
	if !found || currentTenantID != identity.tenantID {
		return result, nil
	}

	var tokenID int64
	var lockedSubjectID, lockedTenantID string
	err = tx.QueryRow(ctx, `
		SELECT rt.id, rt.user_id::text, COALESCE(rt.tenant_id::text,'')
		FROM refresh_tokens rt
		WHERE rt.token_hash=$1 AND rt.typ=$2
		FOR UPDATE`, identity.hash, typ).Scan(&tokenID, &lockedSubjectID, &lockedTenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if tokenID <= 0 || lockedSubjectID != identity.subjectID || lockedTenantID != identity.tenantID {
		return result, nil
	}
	if err := revokeLogoutFamily(ctx, tx, typ, identity.subjectID, identity.tenantID); err != nil {
		return result, err
	}
	result = LogoutRevocation{SubjectID: identity.subjectID, TenantID: identity.tenantID, Revoked: true}
	return result, nil
}

// RevokeRefreshFamilyTx memvalidasi refresh credential berdasarkan hash dan
// mencabut seluruh family dalam transaksi caller. Urutan lock sengaja sama
// dengan issuance/refresh: read subjek tanpa lock -> tenant KEY SHARE ->
// subject FOR UPDATE -> refresh token FOR UPDATE -> family revoke.
// Token revoked/expired tetap dapat dipakai untuk logout idempoten; endpoint
// refresh tetap menolaknya dan tidak pernah menerbitkan sesi dari helper ini.
func RevokeRefreshFamilyTx(ctx context.Context, tx LogoutTx, rawToken, typ string) (LogoutRevocation, error) {
	var result LogoutRevocation
	if tx == nil || strings.TrimSpace(rawToken) == "" || !validLogoutType(typ) {
		return result, nil
	}
	identity, err := lookupLogoutRefreshIdentity(ctx, tx, rawToken, typ)
	if err != nil {
		return result, err
	}
	return revokeResolvedRefreshFamilyTx(ctx, tx, typ, identity)
}

// RevokeSubjectFamilyTx adalah fallback kompatibilitas untuk access token yang
// MASIH valid. Access expired tidak diterima di handler; jalur refresh
// credential di atas adalah mekanisme utama logout tanpa access valid.
func RevokeSubjectFamilyTx(ctx context.Context, tx LogoutTx, typ, subjectID, tenantID string) (LogoutRevocation, error) {
	var result LogoutRevocation
	if tx == nil || subjectID == "" || !validLogoutType(typ) || (typ == "student" && tenantID == "") {
		return result, nil
	}
	if err := lockLogoutTenant(ctx, tx, tenantID); err != nil {
		return result, err
	}
	currentTenantID, found, err := lockLogoutSubject(ctx, tx, typ, subjectID)
	if err != nil {
		return result, err
	}
	if !found || currentTenantID != tenantID {
		return result, nil
	}
	if err := revokeLogoutFamily(ctx, tx, typ, subjectID, tenantID); err != nil {
		return result, err
	}
	result = LogoutRevocation{SubjectID: subjectID, TenantID: tenantID, Revoked: true}
	return result, nil
}

// RevokeLogoutCredentialsTx memproses SELURUH credential yang dipresentasikan
// dalam transaksi caller. Tidak ada precedence cookie/body/access: token stale
// atau invalid menjadi no-op, sementara credential lain tetap diproses. Semua
// error dikembalikan agar transaksi rollback dan cookie dapat dipertahankan.
func RevokeLogoutCredentialsTx(
	ctx context.Context,
	tx LogoutTx,
	typ string,
	rawTokens []string,
	accessClaims *auth.Claims,
) ([]LogoutRevocation, error) {
	if tx == nil || !validLogoutType(typ) {
		return nil, errors.New("logout transaction/tipe credential tidak valid")
	}
	seen := make(map[string]struct{}, len(rawTokens))
	tokens := make([]string, 0, len(rawTokens))
	for _, raw := range rawTokens {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, exists := seen[raw]; exists {
			continue
		}
		seen[raw] = struct{}{}
		tokens = append(tokens, raw)
	}
	sort.Strings(tokens)

	// Fase read tidak mengambil lock. Identitas baru diurutkan SETELAH semua
	// credential dibaca, sehingga raw token order tidak dapat membentuk AB/BA
	// deadlock pada tenant/subject yang berbeda.
	identities := make([]logoutCredentialIdentity, 0, len(tokens)+1)
	for _, raw := range tokens {
		identity, err := lookupLogoutRefreshIdentity(ctx, tx, raw, typ)
		if err != nil {
			return nil, err
		}
		if identity.subjectID != "" {
			identities = append(identities, identity)
		}
	}
	if accessClaims != nil && accessClaims.UserID != "" &&
		(accessClaims.Typ == "" || accessClaims.Typ == typ) {
		identities = append(identities, logoutCredentialIdentity{
			subjectID: accessClaims.UserID, tenantID: accessClaims.TenantID, accessOnly: true,
		})
	}
	sort.Slice(identities, func(i, j int) bool {
		left, right := identities[i], identities[j]
		if left.tenantID != right.tenantID {
			return left.tenantID < right.tenantID
		}
		if left.subjectID != right.subjectID {
			return left.subjectID < right.subjectID
		}
		if left.accessOnly != right.accessOnly {
			return !left.accessOnly
		}
		return left.hash < right.hash
	})

	revocations := make([]LogoutRevocation, 0, len(identities))
	revokedFamilies := make(map[string]struct{}, len(identities))
	for _, identity := range identities {
		familyKey := identity.tenantID + "\x00" + identity.subjectID
		if _, done := revokedFamilies[familyKey]; done {
			continue
		}
		var revocation LogoutRevocation
		var err error
		if identity.accessOnly {
			revocation, err = RevokeSubjectFamilyTx(ctx, tx, typ, identity.subjectID, identity.tenantID)
		} else {
			revocation, err = revokeResolvedRefreshFamilyTx(ctx, tx, typ, identity)
		}
		if err != nil {
			return nil, err
		}
		if revocation.Revoked {
			revocations = append(revocations, revocation)
			revokedFamilies[familyKey] = struct{}{}
		}
	}
	return revocations, nil
}

// InvalidateLogoutRevocations men-deduplikasi invalidasi status setelah commit.
// Respons HTTP tidak memuat daftar ini sehingga bukan oracle credential.
func InvalidateLogoutRevocations(ctx context.Context, typ string, revocations []LogoutRevocation) {
	seen := make(map[string]struct{}, len(revocations))
	for _, revocation := range revocations {
		if !revocation.Revoked || revocation.SubjectID == "" {
			continue
		}
		key := revocation.SubjectID + "\x00" + revocation.TenantID
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		InvalidateCurrentStatus(ctx, revocation.SubjectID, typ)
	}
}
