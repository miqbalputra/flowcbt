package students

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---------- Auth siswa (FR-1.3) — publik, tanpa middleware, rate limit ketat ----------

type studentLoginReq struct {
	Username string `json:"username" validate:"required"`
	Password string `json:"password" validate:"required"`
}

const studentRTCookieName = "flowcbt_student_rt"

type studentLoginRow struct {
	ID           string
	TenantID     string
	Name         string
	NIS          string
	Gender       string
	Username     string
	ClassID      string
	ClassName    string
	StudentCode  string
	PasswordHash string
}

func (m *Module) studentRTCookie(value string, maxAge int) *http.Cookie {
	cookie := &http.Cookie{
		Name: studentRTCookieName, Value: value, Path: "/api/v1/student/auth",
		MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(strings.ToLower(m.a.Cfg.PublicBaseURL), "https://"),
	}
	if maxAge < 0 {
		cookie.Expires = time.Unix(1, 0)
	}
	return cookie
}

func (m *Module) setStudentRTCookie(w http.ResponseWriter, value string, ttl time.Duration) {
	http.SetCookie(w, m.studentRTCookie(value, int(ttl.Seconds())))
}

func (m *Module) clearStudentRTCookie(w http.ResponseWriter) {
	http.SetCookie(w, m.studentRTCookie("", -1))
}

// setStudentRefreshCookie menambah cookie httpOnly tanpa menghapus refresh_token
// dari body: client lama tetap kompatibel dan client baru dapat logout saat
// access token sudah expired.
func (m *Module) setStudentRefreshCookie(w http.ResponseWriter, resp map[string]any) {
	raw, _ := resp["refresh_token"].(string)
	if raw == "" {
		return
	}
	m.setStudentRTCookie(w, raw, m.a.Cfg.RefreshTokenTTL)
	resp["refresh_in_cookie"] = true
}

// POST /student/auth/login {username, password}
// username bisa: username ATAU student_code ATAU nis. Dicari lintas tenant via
// pool Admin (identitas unik global), lalu password diverifikasi per kandidat.
func (m *Module) studentLogin(w http.ResponseWriter, r *http.Request) {
	var req studentLoginReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := m.a.V.Struct(req); err != nil {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "Username dan password wajib diisi"))
		return
	}
	ip := httpx.ClientIP(r)
	ident := strings.TrimSpace(req.Username)
	if !m.a.RL.Allow("slogin:"+ip, 15) || !m.a.RL.Allow("slogin:id:"+ident, 10) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}

	candidates, err := m.findStudentCandidates(r.Context(), ident)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var s *studentLoginRow
	for _, c := range candidates {
		if c.PasswordHash != "" && auth.VerifyPassword(req.Password, c.PasswordHash) {
			s = c
			break
		}
	}
	if s == nil {
		httpx.Error(w, httpx.NewErr(401, "INVALID_CREDENTIALS", "Username atau password salah"))
		return
	}

	// Login akun mengikat issuance ke hash yang benar-benar diverifikasi di atas.
	// Hash dibandingkan ulang setelah tenant+student lock, bukan dipercaya dari
	// read pra-transaksi. Guest dan refresh tetap memakai jalur issuance masing-masing.
	resp, err := m.issueStudentSessionForPassword(r.Context(), s.ID, s.TenantID, r.Header.Get("User-Agent"), s.PasswordHash)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	resp["student"] = map[string]any{
		"id": s.ID, "name": s.Name, "student_code": s.StudentCode, "nis": s.NIS,
		"gender": s.Gender, "username": s.Username, "class_id": s.ClassID,
		"class_name": s.ClassName, "is_guest": false, "tenant_id": s.TenantID,
	}
	m.setStudentRefreshCookie(w, resp)
	httpx.OK(w, resp)
}

// findStudentCandidates: kandidat siswa aktif by username / student_code / nis.
func (m *Module) findStudentCandidates(ctx context.Context, ident string) ([]*studentLoginRow, error) {
	rows, err := m.a.DB.Admin.Query(ctx, `
		SELECT s.id::text, s.tenant_id::text, s.name, COALESCE(s.nis,''), s.gender,
		  COALESCE(s.username,''), COALESCE(s.class_id::text,''), s.student_code, s.password_hash,
		  COALESCE((SELECT c.name FROM classes c WHERE c.id = s.class_id),'')
		FROM students s
		WHERE (s.username = lower($1) OR upper(s.student_code) = upper($1) OR (s.nis IS NOT NULL AND s.nis = $1))
		  AND s.status='active' AND s.is_guest=false AND s.merged_into_id IS NULL
		  AND s.password_hash IS NOT NULL
		ORDER BY CASE WHEN s.username = lower($1) THEN 0
		              WHEN upper(s.student_code) = upper($1) THEN 1
		              ELSE 2 END, s.created_at
		LIMIT 10`, ident)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*studentLoginRow{}
	for rows.Next() {
		var s studentLoginRow
		if err := rows.Scan(&s.ID, &s.TenantID, &s.Name, &s.NIS, &s.Gender,
			&s.Username, &s.ClassID, &s.StudentCode, &s.PasswordHash, &s.ClassName); err != nil {
			return nil, err
		}
		out = append(out, &s)
	}
	return out, rows.Err()
}

type guestLoginReq struct {
	ExamCode   string  `json:"exam_code" validate:"required"`
	Token      string  `json:"token" validate:"required"`
	Name       *string `json:"name"`
	Gender     *string `json:"gender"`
	ClassID    *string `json:"class_id"`    // deprecated: tidak dipakai untuk otorisasi tamu.
	ClassName  *string `json:"class_name"`  // snapshot tampilan saja, bukan bukti keanggotaan kelas.
	NIS        *string `json:"nis"`         // deprecated: linking akun melalui NIS ditolak.
	CardNumber *string `json:"card_number"` // deprecated: linking akun melalui kartu ditolak.
}

// normalizeCardNumber dipertahankan agar klien lama yang menormalisasi nomor
// kartu tetap kompatibel. Nomor kartu tidak lagi dipakai untuk login/linking.
func normalizeCardNumber(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// POST /student/auth/guest — membuat identitas tamu anonim. Retry dengan
// Idempotency-Key UUID yang sama kembali ke student+participant yang sama;
// client legacy tanpa header tetap memakai jalur non-idempotent.
// Jalan ini TIDAK pernah mencari atau menerbitkan sesi untuk students.is_guest=false.
// NIS/nomor kartu yang mengidentifikasi akun terdaftar ditolak secara eksplisit.
func (m *Module) studentGuest(w http.ResponseWriter, r *http.Request) {
	var req guestLoginReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := m.a.V.Struct(req); err != nil {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "Kode ujian dan token wajib diisi"))
		return
	}
	ip := httpx.ClientIP(r)
	examCode := strings.TrimSpace(req.ExamCode)
	if !m.a.RL.Allow("sguest:"+ip+":"+examCode, 20) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	if req.CardNumber != nil && normalizeCardNumber(*req.CardNumber) != "" {
		httpx.Error(w, httpx.NewErr(http.StatusForbidden, "ACCOUNT_LINKING_DISABLED",
			"Login tamu tidak dapat memakai nomor kartu akun. Gunakan login akun dengan password atau masuk sebagai tamu tanpa nomor kartu"))
		return
	}
	if req.NIS != nil && strings.TrimSpace(*req.NIS) != "" {
		httpx.Error(w, httpx.NewErr(http.StatusForbidden, "ACCOUNT_LINKING_DISABLED",
			"Login tamu tidak dapat memakai NIS akun. Gunakan login akun dengan password atau masuk sebagai tamu tanpa NIS"))
		return
	}

	name := ""
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
	}
	genderStr := ""
	if req.Gender != nil {
		genderStr = strings.TrimSpace(*req.Gender)
	}
	if len([]rune(name)) < 2 || len([]rune(name)) > 120 || genderStr == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Nama (2–120 karakter), kode ujian, token, dan jenis kelamin wajib diisi"))
		return
	}
	gender, ok := normalizeGender(genderStr)
	if !ok {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Jenis kelamin harus L atau P"))
		return
	}

	classLabel := ""
	if req.ClassName != nil {
		classLabel = normalizeGuestClassLabel(*req.ClassName)
	}
	keyValues := r.Header.Values("Idempotency-Key")
	if len(keyValues) > 1 {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "Hanya satu Idempotency-Key yang diizinkan"))
		return
	}
	hasIdempotencyKey := len(keyValues) == 1
	key := ""
	var err error
	if hasIdempotencyKey {
		key, err = normalizeGuestIdempotencyKey(keyValues[0])
		if err != nil {
			httpx.Error(w, err)
			return
		}
	}

	var enrollment guestEnrollment
	if hasIdempotencyKey {
		// Validasi tenant/exam/assignment tetap berjalan pada setiap retry.
		// Enrollment commit lebih dulu agar kegagalan session/cookie dapat
		// di-retry dengan key yang sama tanpa identitas baru.
		enrollment, err = m.createIdempotentGuestStudent(r.Context(), guestEnrollmentRequest{
			Key: key, ExamCode: examCode, Token: strings.TrimSpace(req.Token),
			Name: name, Gender: gender, ClassLabel: classLabel,
		})
	} else {
		// Kompatibilitas client lama: tanpa header perilaku tetap non-idempotent.
		enrollment, err = m.createGuestStudent(r.Context(), examCode, strings.TrimSpace(req.Token), name, gender)
		if err == nil {
			enrollment = withLegacyGuestIdentity(enrollment, name, gender, classLabel)
		}
	}
	if err != nil {
		httpx.Error(w, guestCreationHTTPError(err))
		return
	}
	resp, err := m.issueStudentSession(r.Context(), enrollment.StudentID, enrollment.TenantID, r.Header.Get("User-Agent"))
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Field lama dipertahankan agar klien tidak rusak, tetapi nilainya selalu
	// false karena tidak pernah ada matching ke akun terdaftar.
	resp["is_guest_matched"] = false
	resp["student"] = guestStudentResponse(enrollment)
	if hasIdempotencyKey {
		w.Header().Set("Idempotency-Key", key)
		w.Header().Set("Idempotency-Replayed", strconv.FormatBool(enrollment.Replayed))
	}

	// Cookie perangkat hanya untuk pengalaman offline; bukan kredensial akun.
	device := ""
	if c, err := r.Cookie("fdev"); err == nil {
		device = c.Value
	}
	if device == "" || len(device) > 64 {
		if device, err = uuidV4(); err != nil {
			httpx.Error(w, err)
			return
		}
	}
	cookie := &http.Cookie{
		Name:     "fdev",
		Value:    device,
		Path:     "/",
		MaxAge:   365 * 24 * 3600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(strings.ToLower(m.a.Cfg.PublicBaseURL), "https://"),
	}
	http.SetCookie(w, cookie)
	m.setStudentRefreshCookie(w, resp)
	httpx.OK(w, resp)
}

type cardLookupReq struct {
	ExamCode   string `json:"exam_code" validate:"required"`
	Token      string `json:"token" validate:"required"`
	CardNumber string `json:"card_number" validate:"required"`
}

// POST /student/auth/card-lookup dipertahankan sebagai endpoint compat yang
// ditutup. Respons lama membocorkan nama/NIS/kelas sebelum autentikasi dan
// memungkinkan linking ke akun hanya dengan data pada kartu.
func (m *Module) cardLookup(w http.ResponseWriter, r *http.Request) {
	var req cardLookupReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := m.a.V.Struct(req); err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Kode ujian, token, dan nomor peserta wajib diisi"))
		return
	}
	if !m.a.RL.Allow("slookup:"+httpx.ClientIP(r)+":"+strings.TrimSpace(req.ExamCode), 30) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	httpx.Error(w, httpx.NewErr(http.StatusGone, "CARD_LOOKUP_DISABLED",
		"Lookup identitas kartu dinonaktifkan. Gunakan login akun dengan password atau mode tamu tanpa nomor kartu"))
}

var errGuestAssignmentRequired = errors.New("exam assignment requires an account session")

func guestCreationHTTPError(err error) error {
	if errors.Is(err, errGuestAssignmentRequired) {
		return httpx.NewErr(http.StatusForbidden, "ACCOUNT_LOGIN_REQUIRED",
			"Ujian dengan penugasan kelas/siswa memerlukan login akun sekolah; sesi tamu tidak dibuat")
	}
	return err
}

// ensureGuestAssignmentOpen menegakkan kontrak bahwa assignment tetap membatasi.
// Login tamu selalu membuat student ID baru sehingga tidak mungkin telah mempunyai
// direct assignment. LOCK SHARE menahan INSERT/DELETE assignment hingga transaksi
// selesai, menutup race antara pemeriksaan dan pembuatan student+enrollment.
func ensureGuestAssignmentOpen(ctx context.Context, tx pgx.Tx, examID string) error {
	if strings.TrimSpace(examID) == "" {
		return errors.New("exam ID wajib ada untuk enrollment tamu")
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE exam_assignments IN SHARE MODE`); err != nil {
		return err
	}
	var restricted bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM exam_assignments WHERE exam_id=$1)`, examID).
		Scan(&restricted); err != nil {
		return err
	}
	if restricted {
		return errGuestAssignmentRequired
	}
	return nil
}

// createGuestStudentTx membuat student+participant hanya setelah gate assignment
// dalam transaksi yang sama. Dipisah agar test dapat membuktikan jalur ditolak
// tidak menjalankan INSERT student/participant sama sekali.
func createGuestStudentTx(ctx context.Context, tx pgx.Tx, tenantID, examID, name, gender string) (string, error) {
	if err := ensureGuestAssignmentOpen(ctx, tx, examID); err != nil {
		return "", err
	}
	suf, err := randomFrom(codeAlphabet, 6)
	if err != nil {
		return "", err
	}
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO students(tenant_id, student_code, name, gender, is_guest, status)
		VALUES ($1,$2,$3,$4,true,'active')
		RETURNING id::text`, tenantID, "G-"+suf, name, gender).Scan(&id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO exam_participants(tenant_id, exam_id, student_id)
		VALUES ($1,$2,$3)
		ON CONFLICT (exam_id,student_id) DO NOTHING`, tenantID, examID, id); err != nil {
		return "", err
	}
	return id, nil
}

type studentTokenExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type studentSessionTokenExecer interface {
	studentTokenExecer
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func lockTenantForStudentIssue(ctx context.Context, exec studentSessionTokenExecer, tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant sesi siswa tidak ditemukan")
	}
	var status string
	// SHARE konflik dengan UPDATE status/NO KEY UPDATE, tetapi kompatibel dengan
	// sesama issuance SHARE dan FK KEY SHARE pada INSERT refresh_tokens.
	err := exec.QueryRow(ctx, `SELECT status FROM tenants WHERE id=$1 FOR SHARE`, tenantID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant sesi siswa tidak ditemukan")
	}
	if err != nil {
		return err
	}
	switch status {
	case "active", "read_only":
		// Issuance/rotasi tetap diperlukan agar GET read-only dan replay tamu
		// dapat berjalan. SHARE tidak menserialisasi issuance antar session,
		// tetapi menahan UPDATE status sampai transaksi outer selesai.
		return nil
	case "suspended":
		return httpx.NewErr(http.StatusForbidden, "TENANT_SUSPENDED", "Tenant ditangguhkan; sesi siswa tidak dapat diterbitkan")
	default:
		return httpx.NewErr(http.StatusForbidden, "TENANT_STATUS_INVALID", "Status tenant tidak valid")
	}
}

func studentInvalidCredentialsError() *httpx.APIError {
	return httpx.NewErr(http.StatusUnauthorized, "INVALID_CREDENTIALS", "Username atau password salah")
}

// lockStudentForIssueExpected menegakkan lock order tenant SHARE -> student
// FOR UPDATE -> refresh token. expectedPasswordHash kosong dipakai guest/refresh;
// login akun mengisinya agar hash pra-transaksi tidak dapat menjadi stale.
func lockStudentForIssueExpected(ctx context.Context, exec studentSessionTokenExecer, studentID, tenantID, expectedPasswordHash string) error {
	if err := lockTenantForStudentIssue(ctx, exec, tenantID); err != nil {
		return err
	}
	var status, currentTenantID, currentPasswordHash string
	var merged bool
	var err error
	if expectedPasswordHash != "" {
		err = exec.QueryRow(ctx, `
			SELECT status, (merged_into_id IS NOT NULL), COALESCE(tenant_id::text,''),
			       COALESCE(password_hash,'')
			FROM students WHERE id=$1 FOR UPDATE`, studentID).
			Scan(&status, &merged, &currentTenantID, &currentPasswordHash)
	} else {
		err = exec.QueryRow(ctx, `
			SELECT status, (merged_into_id IS NOT NULL), COALESCE(tenant_id::text,'')
			FROM students WHERE id=$1 FOR UPDATE`, studentID).Scan(&status, &merged, &currentTenantID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if expectedPasswordHash != "" {
			return studentInvalidCredentialsError()
		}
		return httpx.NewErr(http.StatusUnauthorized, "TOKEN_INVALID", "Sesi siswa tidak valid")
	}
	if err != nil {
		return err
	}
	if status != "active" || merged {
		return httpx.NewErr(http.StatusForbidden, "STUDENT_INACTIVE", "Siswa tidak aktif")
	}
	if currentTenantID != tenantID {
		return httpx.NewErr(http.StatusForbidden, "TENANT_MISMATCH", "Tenant sesi siswa tidak sesuai")
	}
	if expectedPasswordHash != "" && (currentPasswordHash == "" ||
		subtle.ConstantTimeCompare([]byte(currentPasswordHash), []byte(expectedPasswordHash)) != 1) {
		return studentInvalidCredentialsError()
	}
	return nil
}

func lockStudentForIssue(ctx context.Context, exec studentSessionTokenExecer, studentID, tenantID string) error {
	return lockStudentForIssueExpected(ctx, exec, studentID, tenantID, "")
}

func lockStudentForPasswordIssue(ctx context.Context, exec studentSessionTokenExecer, studentID, tenantID, expectedPasswordHash string) error {
	if expectedPasswordHash == "" {
		return studentInvalidCredentialsError()
	}
	return lockStudentForIssueExpected(ctx, exec, studentID, tenantID, expectedPasswordHash)
}

func revokeStudentRefreshTokens(ctx context.Context, ex studentTokenExecer, studentID, tenantID string) error {
	if ex == nil || studentID == "" || tenantID == "" {
		return errors.New("revokasi sesi siswa memerlukan eksekutor, student ID, dan tenant ID")
	}
	_, err := ex.Exec(ctx, `
		UPDATE refresh_tokens SET revoked=true
		WHERE user_id=$1 AND tenant_id=$2 AND typ='student' AND revoked=false`,
		studentID, tenantID)
	return err
}

func (m *Module) issueStudentSessionTx(ctx context.Context, exec studentSessionTokenExecer, claims *auth.Claims, ua, raw string, exp time.Time) (string, error) {
	if claims == nil || claims.UserID == "" || claims.TenantID == "" {
		return "", errors.New("claims sesi siswa tidak lengkap")
	}
	if err := lockStudentForIssue(ctx, exec, claims.UserID, claims.TenantID); err != nil {
		return "", err
	}
	return m.insertStudentSessionTx(ctx, exec, claims, ua, raw, exp)
}

// issueStudentSessionForPasswordTx adalah jalur khusus login akun. Revoke dan
// INSERT hanya terjadi setelah hash expected terbukti masih current di bawah
// students FOR UPDATE yang sama.
func (m *Module) issueStudentSessionForPasswordTx(ctx context.Context, exec studentSessionTokenExecer, claims *auth.Claims, ua, raw string, exp time.Time, expectedPasswordHash string) (string, error) {
	if claims == nil || claims.UserID == "" || claims.TenantID == "" {
		return "", errors.New("claims sesi siswa tidak lengkap")
	}
	if err := lockStudentForPasswordIssue(ctx, exec, claims.UserID, claims.TenantID, expectedPasswordHash); err != nil {
		return "", err
	}
	return m.insertStudentSessionTx(ctx, exec, claims, ua, raw, exp)
}

// insertStudentSessionTx dipanggil setelah tenant+student lock dipegang.
// Refresh memakai helper ini agar tidak mengunci ulang subjek setelah token.
func (m *Module) insertStudentSessionTx(ctx context.Context, exec studentSessionTokenExecer, claims *auth.Claims, ua, raw string, exp time.Time) (string, error) {
	if claims == nil || claims.UserID == "" || claims.TenantID == "" {
		return "", errors.New("claims sesi siswa tidak lengkap")
	}
	studentID, tenantID := claims.UserID, claims.TenantID
	// Satu sesi aktif per siswa (FR-1.6): cabut sesi student sebelumnya.
	if err := revokeStudentRefreshTokens(ctx, exec, studentID, tenantID); err != nil {
		return "", err
	}
	var sessionID int64
	if err := exec.QueryRow(ctx, `
		INSERT INTO refresh_tokens(tenant_id, user_id, token_hash, typ, sid, user_agent, expires_at)
		VALUES ($1,$2,$3,'student',$4,$5,$6)
		RETURNING id`,
		tenantID, studentID, auth.SHA256Hex(raw), studentID, ua, exp).Scan(&sessionID); err != nil {
		return "", err
	}
	// Sign di dalam transaksi setelah RETURNING id. jti mengikat token ke
	// generasi DB secara eksak; CreatedAt/IssuedAt tidak lagi dibandingkan.
	return httpmw.SignSessionAccessToken(m.a.Cfg.JWTSecret, claims, m.a.Cfg.AccessTokenTTL, strconv.FormatInt(sessionID, 10))
}

// issueStudentSession: one active session per siswa + pasangan token (typ='student').
// Dipakai guest dan caller non-password; refresh mempunyai transaksi rotasi sendiri.
func (m *Module) issueStudentSession(ctx context.Context, studentID, tenantID, ua string) (map[string]any, error) {
	return m.issueStudentSessionExpected(ctx, studentID, tenantID, ua, "")
}

// issueStudentSessionForPassword khusus login akun dan wajib mempunyai hash
// expected yang diverifikasi ulang di dalam transaksi issuance.
func (m *Module) issueStudentSessionForPassword(ctx context.Context, studentID, tenantID, ua, expectedPasswordHash string) (map[string]any, error) {
	if expectedPasswordHash == "" {
		return nil, studentInvalidCredentialsError()
	}
	return m.issueStudentSessionExpected(ctx, studentID, tenantID, ua, expectedPasswordHash)
}

func (m *Module) issueStudentSessionExpected(ctx context.Context, studentID, tenantID, ua, expectedPasswordHash string) (map[string]any, error) {
	claims := &auth.Claims{
		UserID: studentID, TenantID: tenantID, Role: "student", Typ: "student", SID: studentID,
	}
	var accessStr, raw string
	var exp time.Time
	err := m.a.DB.WithAdminTx(ctx, func(tx pgx.Tx) error {
		var err error
		raw, err = auth.RandomToken(32)
		if err != nil {
			return err
		}
		exp = time.Now().Add(m.a.Cfg.RefreshTokenTTL)
		if expectedPasswordHash != "" {
			accessStr, err = m.issueStudentSessionForPasswordTx(ctx, tx, claims, ua, raw, exp, expectedPasswordHash)
		} else {
			accessStr, err = m.issueStudentSessionTx(ctx, tx, claims, ua, raw, exp)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	httpmw.InvalidateCurrentStatus(ctx, studentID, "student")
	return map[string]any{
		"access_token": accessStr, "refresh_token": raw, "expires_at": exp, "token_type": "Bearer",
	}, nil
}

// POST /student/auth/refresh — rotasi refresh token siswa (typ='student').
func (m *Module) studentRefresh(w http.ResponseWriter, r *http.Request) {
	rawToken, err := httpmw.RefreshTokenFromRequest(r, studentRTCookieName)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if rawToken == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Refresh token wajib diisi"))
		return
	}
	if !m.a.RL.Allow("srefresh:"+httpx.ClientIP(r), 30) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	result, err := m.refreshStudentSession(r.Context(), rawToken, r.Header.Get("User-Agent"))
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if result.apiErr != nil {
		httpx.Error(w, result.apiErr)
		return
	}
	m.setStudentRefreshCookie(w, result.response)
	httpx.OK(w, result.response)
}

func studentLogoutAccessClaims(secret string, r *http.Request) *auth.Claims {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return nil
	}
	claims, err := auth.VerifyAccessToken(secret, strings.TrimPrefix(header, "Bearer "))
	if err != nil || claims == nil || claims.Typ != "student" || claims.Role != "student" ||
		claims.UserID == "" || claims.TenantID == "" || claims.SID != claims.UserID {
		return nil
	}
	return claims
}

func (m *Module) clearStudentLogoutCookies(w http.ResponseWriter) {
	m.clearStudentRTCookie(w)
	http.SetCookie(w, &http.Cookie{
		Name: "fdev", Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(1, 0),
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(strings.ToLower(m.a.Cfg.PublicBaseURL), "https://"),
	})
}

// POST /student/auth/logout — publik tetapi wajib X-FlowCBT-Logout: 1.
// Refresh cookie/body adalah kredensial utama sehingga access expired tidak
// menghalangi revokasi. Access valid hanya fallback untuk client legacy.
func (m *Module) studentLogout(w http.ResponseWriter, r *http.Request) {
	if !httpmw.ValidLogoutCSRF(r) {
		httpx.Error(w, httpmw.LogoutCSRFError())
		return
	}
	if !m.a.RL.Allow("logout:student:"+httpx.ClientIP(r), 30) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	refreshTokens, err := httpmw.RefreshTokensFromRequest(r, studentRTCookieName)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	accessClaims := studentLogoutAccessClaims(m.a.Cfg.JWTSecret, r)
	if len(refreshTokens) == 0 && !httpmw.HasLogoutAccessCredential(r) {
		m.clearStudentLogoutCookies(w)
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "LOGOUT_CREDENTIAL_REQUIRED", "Credential logout wajib melalui cookie, body, atau Authorization"))
		return
	}
	if m.a.DB == nil || m.a.DB.Admin == nil {
		httpx.Error(w, httpx.NewErr(http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "Logout belum dapat diproses; coba lagi"))
		return
	}
	var revocations []httpmw.LogoutRevocation
	err = httpmw.RunLogoutTxWithRetry(r.Context(), m.a.DB.WithAdminTx, func(ctx context.Context, tx pgx.Tx) error {
		revocations = nil
		var txErr error
		revocations, txErr = httpmw.RevokeLogoutCredentialsTx(ctx, tx, "student", refreshTokens, accessClaims)
		return txErr
	})
	if err != nil {
		// Cookie refresh dipertahankan pada error DB agar retry dapat
		// mencabut family; respons error bukan konfirmasi logout.
		httpx.Error(w, err)
		return
	}
	m.clearStudentLogoutCookies(w)
	httpmw.InvalidateLogoutRevocations(r.Context(), "student", revocations)
	// Respons seragam untuk credential valid/invalid/expired yang dipresentasikan.
	httpx.OK(w, map[string]string{"message": "Logout berhasil"})
}
