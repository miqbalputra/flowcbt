package students

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---------- Siswa (FR-3.2, FR-3.3b, FR-3.5, FR-3.7) ----------

// classAccess adalah batas kelas efektif untuk claims saat ini. Owner tidak
// dibatasi; teacher dengan array kosong mengikuti perilaku legacy (tanpa batas).
type classAccess struct {
	restricted bool
	allowed    map[string]struct{}
	ids        []string
}

func (a classAccess) idList() []string { return a.ids }

func (a classAccess) allows(classID string) bool {
	if !a.restricted {
		return true
	}
	if classID == "" {
		return false
	}
	_, ok := a.allowed[classID]
	return ok
}

func (a classAccess) require(classID string) error {
	if a.allows(classID) {
		return nil
	}
	return httpx.NewErr(403, "CLASS_RESTRICTED", "Siswa/kelas di luar batasan akun guru")
}

func classAccessFromUser(role string, raw []byte) (classAccess, error) {
	if role == "owner" {
		return classAccess{}, nil
	}
	if role != "teacher" {
		return classAccess{}, httpx.ErrForbidden
	}
	ids := []string{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &ids); err != nil {
			return classAccess{}, fmt.Errorf("class_restriction guru tidak valid: %w", err)
		}
	}
	if len(ids) == 0 {
		return classAccess{}, nil
	}
	access := classAccess{restricted: true, allowed: make(map[string]struct{}, len(ids)), ids: make([]string, 0, len(ids))}
	seen := map[string]struct{}{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !isUUID(id) {
			continue // legacy invalid ID tidak boleh memperluas akses
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		access.allowed[id] = struct{}{}
		access.ids = append(access.ids, id)
	}
	if len(access.ids) == 0 {
		// Semua ID legacy invalid: fail closed, bukan berarti unrestricted.
		access.ids = []string{""}
	}
	return access, nil
}

func (m *Module) classAccess(ctx context.Context, tenantID string) (classAccess, error) {
	claims := ctxinfo.Claims(ctx)
	if claims == nil {
		return classAccess{}, httpx.ErrUnauthorized
	}
	if claims.Role == "owner" {
		return classAccess{}, nil
	}
	if claims.Role != "teacher" {
		return classAccess{}, httpx.ErrForbidden
	}
	var raw []byte
	err := m.a.DB.Admin.QueryRow(ctx, `SELECT class_restriction FROM users
		WHERE id=$1 AND tenant_id=$2 AND role='teacher' AND status='active'`, claims.UserID, tenantID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return classAccess{}, httpx.ErrForbidden
	}
	if err != nil {
		return classAccess{}, err
	}
	return classAccessFromUser(claims.Role, raw)
}

func (m *Module) requireWritable(ctx context.Context, tenantID string) error {
	quota, err := m.billing.Quota(ctx, tenantID)
	if err != nil {
		return err
	}
	if quota.ReadOnly {
		return httpx.NewErr(403, "READ_ONLY", "Sekolah sedang dalam mode baca-saja")
	}
	return nil
}

// studentWriteAuthorizationTx adalah subset pgx.Tx yang dibutuhkan guard final.
// Seluruh query harus memakai transaksi App/RLS milik caller, bukan pool Admin.
type studentWriteAuthorizationTx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type studentWriteAuthorization struct {
	tenantStatus    string
	actorRole       string
	access          classAccess
	maxStudents     int
	currentStudents int
}

// lockStudentWriteAuthorization menserialisasi operasi tulis siswa per tenant.
// Lock order wajib tenant FOR UPDATE -> actor/user FOR UPDATE -> plan/count;
// caller kemudian mengunci target student sebelum refresh token bila ada.
// Jangan memakai helper ini pada guest/login hotspot. Plan dibaca dengan SQL yang
// setara billing.Quota karena Quota memakai pool Admin di luar transaksi ini;
// memakainya di sini akan mengembalikan snapshot yang tidak dilindungi lock.
func lockStudentWriteAuthorization(
	ctx context.Context,
	tx studentWriteAuthorizationTx,
	tenantID, actorID string,
) (studentWriteAuthorization, error) {
	var out studentWriteAuthorization
	if tx == nil || strings.TrimSpace(tenantID) == "" {
		return out, httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant penulisan siswa tidak ditemukan")
	}
	if strings.TrimSpace(actorID) == "" {
		return out, httpx.NewErr(http.StatusForbidden, "ACCOUNT_INACTIVE", "Akun staf penulisan siswa tidak ditemukan")
	}
	// Claims adalah root identitas untuk helper ini, termasuk saat dipakai
	// reset password. Tolak identitas yang tidak terikat sebelum mengambil lock;
	// role tetap diverifikasi terhadap row DB setelah actor lock di bawah.
	claims := ctxinfo.Claims(ctx)
	if claims == nil {
		return out, httpx.ErrUnauthorized
	}
	if claims.UserID != actorID {
		return out, httpx.ErrForbidden
	}
	if claims.TenantID != tenantID {
		return out, httpx.NewErr(http.StatusForbidden, "TENANT_MISMATCH", "Tenant klaim tidak sesuai tenant penulisan")
	}

	// Statement terpisah disengaja: plan/count baru dibaca SETELAH wait pada
	// FOR UPDATE selesai, sehingga tidak memakai snapshot sebelum lock.
	err := tx.QueryRow(ctx, `SELECT status FROM tenants WHERE id=$1 FOR UPDATE`, tenantID).Scan(&out.tenantStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, httpx.NewErr(http.StatusForbidden, "TENANT_NOT_FOUND", "Tenant penulisan siswa tidak ditemukan")
	}
	if err != nil {
		return out, err
	}
	switch out.tenantStatus {
	case "active":
	case "read_only":
		return out, httpx.NewErr(http.StatusForbidden, "READ_ONLY", "Sekolah sedang dalam mode baca-saja")
	case "suspended":
		return out, httpx.NewErr(http.StatusForbidden, "TENANT_SUSPENDED", "Tenant ditangguhkan; penulisan siswa ditolak")
	default:
		return out, httpx.NewErr(http.StatusForbidden, "TENANT_STATUS_INVALID", "Status tenant tidak valid")
	}

	var actorStatus, currentTenantID string
	var rawRestriction []byte
	err = tx.QueryRow(ctx, `
		SELECT role, status, class_restriction, COALESCE(tenant_id::text,'')
		FROM users WHERE id=$1 FOR UPDATE`, actorID).Scan(
		&out.actorRole, &actorStatus, &rawRestriction, &currentTenantID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, httpx.NewErr(http.StatusForbidden, "ACCOUNT_INACTIVE", "Akun staf tidak lagi tersedia untuk tenant ini")
	}
	if err != nil {
		return out, err
	}
	if currentTenantID != tenantID {
		return out, httpx.NewErr(http.StatusForbidden, "TENANT_MISMATCH", "Tenant akun staf tidak sesuai")
	}
	switch actorStatus {
	case "active":
	case "suspended":
		return out, httpx.NewErr(http.StatusForbidden, "ACCOUNT_SUSPENDED", "Akun ditangguhkan")
	case "pending_verification":
		return out, httpx.NewErr(http.StatusForbidden, "ACCOUNT_PENDING", "Akun belum aktif")
	default:
		return out, httpx.NewErr(http.StatusForbidden, "ACCOUNT_STATUS_INVALID", "Status akun tidak valid")
	}
	if (out.actorRole != "owner" && out.actorRole != "teacher") || claims.Role != out.actorRole {
		return out, httpx.NewErr(http.StatusForbidden, "ROLE_CHANGED", "Role akun berubah; silakan login kembali")
	}
	out.access, err = classAccessFromUser(out.actorRole, rawRestriction)
	if err != nil {
		return out, err
	}

	var monthlyActive bool
	err = tx.QueryRow(ctx, `
		SELECT
			COALESCE((SELECT MAX(p.max_students)
				FROM subscriptions s JOIN plans p ON p.id=s.plan_id
				WHERE s.tenant_id=$1 AND s.status='active'
				  AND (s.ends_at IS NULL OR s.ends_at>now())), 10),
			EXISTS(SELECT 1 FROM subscriptions s
				WHERE s.tenant_id=$1 AND s.kind='monthly' AND s.status='active'
				  AND (s.ends_at IS NULL OR s.ends_at>now()))`, tenantID).Scan(&out.maxStudents, &monthlyActive)
	if err != nil {
		return out, err
	}
	if monthlyActive && out.maxStudents == 0 {
		out.maxStudents = 100
	}
	err = tx.QueryRow(ctx, `
		SELECT COUNT(1) FROM students
		WHERE tenant_id=$1 AND status='active' AND is_guest=false AND merged_into_id IS NULL`, tenantID).Scan(&out.currentStudents)
	if err != nil {
		return out, err
	}
	return out, nil
}

type studentRow struct {
	ID          string `json:"id"`
	StudentCode string `json:"student_code"`
	NIS         string `json:"nis"`
	Name        string `json:"name"`
	Gender      string `json:"gender"`
	ClassID     string `json:"class_id"`
	ClassName   string `json:"class_name"`
	Username    string `json:"username"`
	Status      string `json:"status"`
	IsGuest     bool   `json:"is_guest"`
}

type studentDetail struct {
	studentRow
	Email       string `json:"email"`
	ParentPhone string `json:"parent_phone"`
	Phone       string `json:"phone"`
	BirthPlace  string `json:"birth_place"`
	BirthDate   string `json:"birth_date"` // YYYY-MM-DD / kosong
}

const studentSelect = `
SELECT s.id::text, s.student_code, COALESCE(s.nis,''), s.name, s.gender,
  COALESCE(s.class_id::text,''), COALESCE(c.name,''), COALESCE(s.username,''), s.status, s.is_guest
FROM students s LEFT JOIN classes c ON c.id = s.class_id`

func scanStudent(row pgx.Row) (*studentRow, error) {
	var s studentRow
	err := row.Scan(&s.ID, &s.StudentCode, &s.NIS, &s.Name, &s.Gender,
		&s.ClassID, &s.ClassName, &s.Username, &s.Status, &s.IsGuest)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// GET /students/{id} — detail (404 bila milik tenant lain, AC-9).
func (m *Module) getStudent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	id := chi.URLParam(r, "id")
	if id == "" || !isUUID(id) {
		// ID tak-valid diperlakukan seperti milik tenant lain (AC-9: 404).
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var s *studentDetail
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		// studentDetailByID memakai WHERE — jangan menambahkan `AND s.id=$1`
		// pada studentDetailSelect karena klausa itu akan menempel ke ON milik
		// JOIN dan tidak menyaring apa pun.
		s, err = scanStudentDetail(tx.QueryRow(ctx, studentDetailByID, id))
		if err == pgx.ErrNoRows {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		return access.require(s.ClassID)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	out := map[string]any{
		"id": s.ID, "student_code": s.StudentCode, "nis": s.NIS, "name": s.Name,
		"gender": s.Gender, "class_id": s.ClassID, "class_name": s.ClassName,
		"username": s.Username, "status": s.Status, "is_guest": s.IsGuest,
		"email": s.Email, "parent_phone": s.ParentPhone, "phone": s.Phone,
		"birth_place": s.BirthPlace, "birth_date": s.BirthDate,
	}
	httpx.OK(w, map[string]any{"data": out})
}

// GET /students?class_id=&q=&guest=&limit=30&cursor=<keyset>
// guest: "true" -> hanya tamu, "" / "false" -> sembunyikan tamu, "all" -> semua.
// Cursor baru berupa keyset (name, id) yang terikat filter. Cursor angka lama
// tetap diterima sebagai offset demi kompatibilitas klien lama.
func (m *Module) listStudents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	q := r.URL.Query()

	classID := strings.TrimSpace(q.Get("class_id"))
	if classID != "" && !isUUID(classID) {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "class_id tidak valid"))
		return
	}
	search := strings.TrimSpace(q.Get("q"))
	guestParam := strings.TrimSpace(q.Get("guest"))
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if classID != "" && !access.allows(classID) {
		httpx.Error(w, httpx.NewErr(403, "CLASS_RESTRICTED", "Kelas di luar batasan akun guru"))
		return
	}

	limit := parseIntDefault(q.Get("limit"), 30, 1, 200)
	rawCursor := strings.TrimSpace(q.Get("cursor"))
	legacyOffset := 0
	useLegacyOffset := false
	cursorName, cursorID := "", ""
	if rawCursor != "" {
		if offset, err := strconv.Atoi(rawCursor); err == nil && offset >= 0 {
			useLegacyOffset = true
			legacyOffset = offset
		} else {
			cursorName, cursorID, err = decodeStudentCursor(rawCursor, classID, search, guestParam)
			if err != nil {
				httpx.Error(w, err)
				return
			}
		}
	}

	where := " WHERE s.merged_into_id IS NULL"
	args := []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		where += " AND " + cond + " $" + itoa(len(args))
	}
	switch guestParam {
	case "true", "1":
		add("s.is_guest =", true)
	case "all":
		// tanpa filter
	default: // "", "false", "0"
		add("s.is_guest =", false)
	}
	if classID != "" {
		add("s.class_id =", classID)
	}
	if search != "" {
		args = append(args, "%"+search+"%")
		n := len(args)
		where += fmt.Sprintf(" AND (s.name ILIKE $%d OR s.nis ILIKE $%d OR s.student_code ILIKE $%d OR s.username ILIKE $%d)", n, n, n, n)
	}
	if access.restricted {
		args = append(args, access.idList())
		where += " AND s.class_id::text = ANY($" + itoa(len(args)) + "::text[])"
	}
	if cursorID != "" {
		args = append(args, cursorName, cursorID)
		where += fmt.Sprintf(" AND (s.name, s.id) > ($%d, $%d::uuid)", len(args)-1, len(args))
	}
	if useLegacyOffset {
		args = append(args, limit, legacyOffset)
		where += " ORDER BY s.name, s.id LIMIT $" + itoa(len(args)-1) + " OFFSET $" + itoa(len(args))
	} else {
		// limit+1 untuk mengetahui apakah masih ada halaman berikutnya.
		args = append(args, limit+1)
		where += " ORDER BY s.name, s.id LIMIT $" + itoa(len(args))
	}

	items := []*studentRow{}
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, studentSelect+where, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, err := scanStudent(rows)
			if err != nil {
				return err
			}
			items = append(items, s)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	resp := map[string]any{"data": items}
	if useLegacyOffset {
		if len(items) == limit {
			resp["next_cursor"] = legacyOffset + len(items)
		}
	} else {
		hasMore := len(items) > limit
		if hasMore {
			items = items[:limit]
			resp["data"] = items
		}
		if hasMore && len(items) > 0 {
			last := items[len(items)-1]
			resp["next_cursor"] = encodeStudentCursor(last.Name, last.ID, classID, search, guestParam)
		}
	}
	httpx.OK(w, resp)
}

type createStudentReq struct {
	Name        string  `json:"name" validate:"required,min=2,max=120"`
	Gender      string  `json:"gender" validate:"required"`
	ClassID     string  `json:"class_id" validate:"required,uuid"`
	NIS         *string `json:"nis"`
	Email       *string `json:"email"`
	ParentPhone *string `json:"parent_phone"`
	Phone       *string `json:"phone" validate:"omitempty,max=30"`
	BirthPlace  *string `json:"birth_place" validate:"omitempty,max=80"`
	BirthDate   *string `json:"birth_date" validate:"omitempty,datetime=2006-01-02"`
}

// POST /students — cek kuota (billing.Quota), buat kode siswa + username + password awal.
func (m *Module) createStudent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	var req createStudentReq
	if err := m.validateReq(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	gender, ok := normalizeGender(req.Gender)
	if !ok {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "Jenis kelamin harus L atau P"))
		return
	}
	name := strings.TrimSpace(req.Name)
	nis, email, phone := trimPtr(req.NIS), trimPtr(req.Email), trimPtr(req.ParentPhone)
	phoneSelf, birthPlace, birthDate := trimPtr(req.Phone), trimPtr(req.BirthPlace), trimPtr(req.BirthDate)

	// Kuota siswa (pool admin via billing) — cek sebelum menulis.
	q, err := m.billing.Quota(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if q.ReadOnly {
		httpx.Error(w, httpx.NewErr(403, "READ_ONLY", "Sekolah sedang dalam mode baca-saja"))
		return
	}
	if q.StudentsCount >= q.MaxStudents {
		httpx.Error(w, quotaExceededErr(q.MaxStudents-q.StudentsCount, 1))
		return
	}

	classID := req.ClassID
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if err := access.require(classID); err != nil {
		httpx.Error(w, err)
		return
	}
	// Password hash dihitung sebelum transaksi; retry unique hanya mengulang
	// kode/username dan memakai credential yang sama.
	tempPwd, err := randomPassword()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	passwordHash, err := auth.HashPasswordContext(ctx, tempPwd)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var created *studentDetail
	// Coba beberapa kali: kode siswa & username dijaga idx unik (kode unik global).
	for attempt := 0; attempt < 5; attempt++ {
		created, tempPwd, err = m.insertStudentTx(ctx, tenantID, actorID, &insertStudentArgs{
			name: name, gender: gender, classID: classID, nis: nis, email: email, phone: phone,
			phoneSelf: phoneSelf, birthPlace: birthPlace, birthDate: birthDate,
			tempPassword: tempPwd, passwordHash: passwordHash,
		})
		if err == nil {
			break
		}
		if !isUniqueViolation(err) {
			httpx.Error(w, err)
			return
		}
	}
	if err != nil {
		httpx.Error(w, httpx.NewErr(500, "CONFLICT", "Gagal menghasilkan kode/username unik, coba lagi"))
		return
	}
	httpx.Created(w, map[string]any{"data": created.withPassword(tempPwd)})
}

type insertStudentArgs struct {
	name, gender, classID, nis, email, phone string
	phoneSelf, birthPlace, birthDate         string
	tempPassword, passwordHash               string
}

// insertStudentTx: insert siswa + baris awal student_class_history (dalam satu trx tenant).
func (m *Module) insertStudentTx(ctx context.Context, tenantID, actorID string, a *insertStudentArgs) (*studentDetail, string, error) {
	// Wrapper lama tetap aman: credential dilengkapi sebelum WithTenant dimulai.
	if a.tempPassword == "" || a.passwordHash == "" {
		tempPassword, err := randomPassword()
		if err != nil {
			return nil, "", err
		}
		passwordHash, err := auth.HashPasswordContext(ctx, tempPassword)
		if err != nil {
			return nil, "", err
		}
		clone := *a
		clone.tempPassword = tempPassword
		clone.passwordHash = passwordHash
		a = &clone
	}
	var out *studentDetail
	tempPwd := a.tempPassword
	err := m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		// Guard final berjalan pada SETIAP attempt/retry transaksi. Snapshot kuota
		// dan classAccess sebelum Argon2 hanya fail-fast, bukan otorisasi insert.
		authorization, err := lockStudentWriteAuthorization(ctx, tx, tenantID, actorID)
		if err != nil {
			return err
		}
		if authorization.currentStudents >= authorization.maxStudents {
			return quotaExceededErr(authorization.maxStudents-authorization.currentStudents, 1)
		}
		if err := authorization.access.require(a.classID); err != nil {
			return err
		}
		// Kelas harus milik tenant ini.
		if a.classID != "" {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT true FROM classes WHERE id=$1`, a.classID).Scan(&ok); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return httpx.NewErr(400, "VALIDATION", "Kelas tidak ditemukan")
				}
				return err
			}
		}
		code, err := m.newStudentCode()
		if err != nil {
			return err
		}
		username, err := m.newUsername(a.name)
		if err != nil {
			return err
		}
		out = &studentDetail{}
		err = tx.QueryRow(ctx, `
			INSERT INTO students(tenant_id, student_code, nis, name, gender, class_id, username, password_hash,
			  email, parent_phone, phone, birth_place, birth_date)
			VALUES ($1,$2,NULLIF($3,''),$4,$5,NULLIF($6,'')::uuid,$7,$8,NULLIF($9,''),NULLIF($10,''),
			  NULLIF($11,''),$12,NULLIF($13,'')::date)
			RETURNING `+studentDetailColumns,
			tenantID, code, a.nis, a.name, a.gender, a.classID, username, a.passwordHash, a.email, a.phone,
			a.phoneSelf, a.birthPlace, a.birthDate).
			Scan(&out.ID, &out.StudentCode, &out.NIS, &out.Name, &out.Gender,
				&out.ClassID, &out.ClassName, &out.Username, &out.Status, &out.IsGuest,
				&out.Email, &out.ParentPhone, &out.Phone, &out.BirthPlace, &out.BirthDate)
		if err != nil {
			return err
		}
		if a.classID != "" {
			if _, err := tx.Exec(ctx,
				`INSERT INTO student_class_history(tenant_id, student_id, class_id) VALUES ($1,$2,$3)`,
				tenantID, out.ID, a.classID); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, tenantID, actorID, "student.create", "student", out.ID,
			map[string]any{"name": a.name, "class_id": a.classID})
	})
	if err != nil {
		return nil, "", err
	}
	return out, tempPwd, nil
}

type updateStudentReq struct {
	Name        *string `json:"name" validate:"omitempty,min=2,max=120"`
	Gender      *string `json:"gender"`
	ClassID     *string `json:"class_id"` // "" = keluarkan dari kelas
	NIS         *string `json:"nis"`
	Email       *string `json:"email"`
	ParentPhone *string `json:"parent_phone"`
	Phone       *string `json:"phone" validate:"omitempty,max=30"`
	BirthPlace  *string `json:"birth_place" validate:"omitempty,max=80"`
	BirthDate   *string `json:"birth_date" validate:"omitempty,datetime=2006-01-02"`
}

// PUT /students/{id} — perubahan kelas menulis riwayat student_class_history (FR-3.5).
func (m *Module) updateStudent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	id := chi.URLParam(r, "id")
	if !isUUID(id) {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	var req updateStudentReq
	if err := m.validateReq(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if req.Gender != nil {
		g, ok := normalizeGender(*req.Gender)
		if !ok {
			httpx.Error(w, httpx.NewErr(400, "VALIDATION", "Jenis kelamin harus L atau P"))
			return
		}
		req.Gender = &g
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		req.Name = &n
	}
	newClassID := ""
	hasClass := false
	if req.ClassID != nil {
		newClassID = strings.TrimSpace(*req.ClassID)
		if newClassID != "" && !isUUID(newClassID) {
			httpx.Error(w, httpx.NewErr(400, "VALIDATION", "class_id tidak valid"))
			return
		}
		hasClass = true
	}

	if err := m.requireWritable(ctx, tenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	updated := &studentDetail{}
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		cur, err := scanStudentDetail(tx.QueryRow(ctx, studentDetailByID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := access.require(cur.ClassID); err != nil {
			return err
		}
		name, gender := cur.Name, cur.Gender
		if req.Name != nil {
			name = *req.Name
		}
		if req.Gender != nil {
			gender = *req.Gender
		}
		nis, email, phone := cur.NIS, cur.Email, cur.ParentPhone
		phoneSelf, birthPlace, birthDate := cur.Phone, cur.BirthPlace, cur.BirthDate
		if req.NIS != nil {
			nis = *req.NIS
		}
		if req.Email != nil {
			email = *req.Email
		}
		if req.ParentPhone != nil {
			phone = *req.ParentPhone
		}
		if req.Phone != nil {
			phoneSelf = strings.TrimSpace(*req.Phone)
		}
		if req.BirthPlace != nil {
			birthPlace = strings.TrimSpace(*req.BirthPlace)
		}
		if req.BirthDate != nil {
			birthDate = strings.TrimSpace(*req.BirthDate)
		}
		classID := cur.ClassID
		if hasClass {
			// Kelas berubah? -> validasi + tulis riwayat (tutup lama, buka baru).
			if newClassID != cur.ClassID {
				if err := access.require(newClassID); err != nil {
					return err
				}
				if newClassID != "" {
					var ok bool
					if err := tx.QueryRow(ctx, `SELECT true FROM classes WHERE id=$1`, newClassID).Scan(&ok); err != nil {
						if errors.Is(err, pgx.ErrNoRows) {
							return httpx.NewErr(400, "VALIDATION", "Kelas tidak ditemukan")
						}
						return err
					}
				}
				if cur.ClassID != "" {
					if _, err := tx.Exec(ctx,
						`UPDATE student_class_history SET to_date=now() WHERE student_id=$1 AND to_date IS NULL`, id); err != nil {
						return err
					}
				}
				if newClassID != "" {
					if _, err := tx.Exec(ctx,
						`INSERT INTO student_class_history(tenant_id, student_id, class_id) VALUES ($1,$2,$3)`,
						tenantID, id, newClassID); err != nil {
						return err
					}
				}
			}
			classID = newClassID
		}
		return tx.QueryRow(ctx, `
			UPDATE students SET name=$2, gender=$3, class_id=NULLIF($4,'')::uuid,
			  nis=NULLIF($5,''), email=NULLIF($6,''), parent_phone=NULLIF($7,''),
			  phone=$8, birth_place=$9, birth_date=NULLIF($10,'')::date
			WHERE id=$1
			RETURNING `+studentDetailColumns,
			id, name, gender, classID, nis, email, phone, phoneSelf, birthPlace, birthDate).
			Scan(&updated.ID, &updated.StudentCode, &updated.NIS, &updated.Name, &updated.Gender,
				&updated.ClassID, &updated.ClassName, &updated.Username, &updated.Status, &updated.IsGuest,
				&updated.Email, &updated.ParentPhone, &updated.Phone, &updated.BirthPlace, &updated.BirthDate)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	_ = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		return auditTx(ctx, tx, tenantID, actorID, "student.update", "student", id, map[string]any{"class_id": updated.ClassID})
	})
	httpx.OK(w, map[string]any{"data": updated})
}

// DELETE /students/{id} — soft delete (status='inactive').
func (m *Module) deleteStudent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	id := chi.URLParam(r, "id")
	if !isUUID(id) {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if err := m.requireWritable(ctx, tenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var classID string
		err := tx.QueryRow(ctx, `SELECT COALESCE(class_id::text,'') FROM students WHERE id=$1 AND status='active'`, id).Scan(&classID)
		if errors.Is(err, pgx.ErrNoRows) {
			// Idempoten hanya untuk objek yang memang boleh diakses guru.
			if err := tx.QueryRow(ctx, `SELECT COALESCE(class_id::text,'') FROM students WHERE id=$1`, id).Scan(&classID); err != nil {
				return httpx.ErrNotFound
			}
			return access.require(classID)
		}
		if err != nil {
			return err
		}
		if err := access.require(classID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE students SET status='inactive' WHERE id=$1`, id); err != nil {
			return err
		}
		return auditTx(ctx, tx, tenantID, actorID, "student.deactivate", "student", id, nil)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": map[string]any{"id": id, "status": "inactive", "message": "Siswa dinonaktifkan"}})
}

// POST /students/{id}/reset-password — password acak baru, plaintext dikirim sekali.
func (m *Module) resetStudentPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	id := chi.URLParam(r, "id")
	if !isUUID(id) {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if err := m.requireWritable(ctx, tenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	// Pemeriksaan awal hanya fail-fast sebelum Argon2. Otorisasi final dibaca
	// ulang di bawah lock setelah hashing karena role/tenant/class dapat berubah.
	if _, err := m.classAccess(ctx, tenantID); err != nil {
		httpx.Error(w, err)
		return
	}
	tempPwd, err := randomPassword()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	hash, err := auth.HashPasswordContext(ctx, tempPwd)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	var username string
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		authorization, err := lockStudentWriteAuthorization(ctx, tx, tenantID, actorID)
		if err != nil {
			return err
		}
		var classID string
		// Lock order konsisten dengan login/issuance: tenant→actor→student→refresh.
		// Hash dan seluruh family refresh berubah atomik; login lama yang menunggu
		// lock ini akan membaca hash baru dan gagal sebelum INSERT session.
		if err := tx.QueryRow(ctx, `SELECT COALESCE(class_id::text,'') FROM students
			WHERE id=$1 AND is_guest=false AND merged_into_id IS NULL
			FOR UPDATE`, id).Scan(&classID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return httpx.ErrNotFound
			}
			return err
		}
		if err := authorization.access.require(classID); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			UPDATE students SET password_hash=$2
			WHERE id=$1 AND is_guest=false AND merged_into_id IS NULL
			RETURNING COALESCE(username,'')`, id, hash).Scan(&username)
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := revokeStudentRefreshTokens(ctx, tx, id, tenantID); err != nil {
			return err
		}
		return auditTx(ctx, tx, tenantID, actorID, "student.reset_password", "student", id, nil)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Cache lokal hanya boleh diinvalidasi setelah hash+revokasi COMMIT. Instance
	// lain tetap mempunyai batas TTL status cache yang didokumentasikan.
	httpmw.InvalidateCurrentStatus(ctx, id, "student")
	httpx.OK(w, map[string]any{"data": map[string]any{"id": id, "username": username, "temp_password": tempPwd}})
}

// GET /students/{id}/track-record — rekap seluruh percobaan ujian siswa (FR-3.7).
func (m *Module) trackRecord(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	id := chi.URLParam(r, "id")
	if !isUUID(id) {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	student, err := m.studentWithClass(ctx, tenantID, id)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	attempts := []map[string]any{}
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT a.id::text, a.exam_id::text, e.name, e.subject_name, a.attempt_no,
			  a.started_at, a.submitted_at,
			  CASE WHEN a.started_at IS NULL THEN NULL
			    ELSE EXTRACT(EPOCH FROM (COALESCE(a.submitted_at, now()) - a.started_at))::bigint END,
			  a.score, a.final_score, a.status, a.cheating_status
			FROM attempts a JOIN exams e ON e.id = a.exam_id
			WHERE a.student_id = $1
			ORDER BY a.started_at DESC NULLS LAST, a.created_at DESC`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				idRaw, examID, examName, subjectName string
				attemptNo                            int
				startedAt, submittedAt               *time.Time
				durationSec                          *int64
				score, finalScore                    *float64
				status, cheating                     string
			)
			if err := rows.Scan(&idRaw, &examID, &examName, &subjectName, &attemptNo,
				&startedAt, &submittedAt, &durationSec, &score, &finalScore, &status, &cheating); err != nil {
				return err
			}
			attempts = append(attempts, map[string]any{
				"id":               idRaw,
				"exam_id":          examID,
				"exam_name":        examName,
				"subject_name":     subjectName,
				"attempt_no":       attemptNo,
				"started_at":       startedAt,
				"submitted_at":     submittedAt,
				"duration_seconds": durationSec,
				"score":            score,
				"final_score":      finalScore,
				"status":           status,
				"cheating_status":  cheating,
			})
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	// Export PDF (FR-3.7): profil + riwayat + ringkasan.
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "pdf") {
		filename := "track-record-" + slugName(student.StudentCode) + ".pdf"
		m.pdfTrackRecord(w, filename, student, attempts)
		return
	}
	httpx.OK(w, map[string]any{"data": map[string]any{"student": student, "attempts": attempts}})
}

// ---------- Helper siswa ----------

const studentDetailSelect = `
SELECT s.id::text, s.student_code, COALESCE(s.nis,''), s.name, s.gender,
  COALESCE(s.class_id::text,''), COALESCE(c.name,''), COALESCE(s.username,''), s.status, s.is_guest,
  COALESCE(s.email,''), COALESCE(s.parent_phone,''), COALESCE(s.phone,''), s.birth_place,
  COALESCE(to_char(s.birth_date,'YYYY-MM-DD'),'')
FROM students s LEFT JOIN classes c ON c.id = s.class_id`

// studentDetailByID — WAJIB memakai WHERE: studentDetailSelect berakhir dengan
// klausa JOIN ... ON, sehingga menambahkan `AND s.id=$1` hanya memperluas ON
// dan detail malah mengembalikan siswa pertama di tenant.
const studentDetailByID = studentDetailSelect + ` WHERE s.id=$1`

const studentDetailColumns = `id::text, student_code, COALESCE(nis,''), name, gender,
  COALESCE(class_id::text,''), COALESCE((SELECT name FROM classes c WHERE c.id=students.class_id),''),
  COALESCE(username,''), status, is_guest, COALESCE(email,''), COALESCE(parent_phone,''),
  COALESCE(phone,''), birth_place, COALESCE(to_char(birth_date,'YYYY-MM-DD'),'')`

func scanStudentDetail(row pgx.Row) (*studentDetail, error) {
	var s studentDetail
	err := row.Scan(&s.ID, &s.StudentCode, &s.NIS, &s.Name, &s.Gender,
		&s.ClassID, &s.ClassName, &s.Username, &s.Status, &s.IsGuest, &s.Email, &s.ParentPhone,
		&s.Phone, &s.BirthPlace, &s.BirthDate)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (m *Module) studentWithClass(ctx context.Context, tenantID, id string) (*studentDetail, error) {
	access, err := m.classAccess(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var s *studentDetail
	err = m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		s, err = scanStudentDetail(tx.QueryRow(ctx, studentDetailByID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.ErrNotFound
		}
		if err != nil {
			return err
		}
		return access.require(s.ClassID)
	})
	return s, err
}

// newStudentCode: "S-" + 6 karakter acak (unik per tenant; indeks global menjamin lintas tenant).
func (m *Module) newStudentCode() (string, error) {
	suf, err := randomFrom(codeAlphabet, 6)
	if err != nil {
		return "", err
	}
	return "S-" + suf, nil
}

// newUsername: slug(nama) + 3 karakter acak, diharapkan unik global (idx_students_username).
func (m *Module) newUsername(name string) (string, error) {
	base := slugName(name)
	if base == "" {
		base = "siswa"
	}
	if len(base) > 30 {
		base = base[:30]
	}
	suf, err := randomFrom("abcdefghjkmnpqrstuvwxyz23456789", 3)
	if err != nil {
		return "", err
	}
	return base + suf, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func trimPtr(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func parseIntDefault(s string, def, min, max int) int {
	if s == "" {
		return def
	}
	n := 0
	ok := true
	for _, c := range s {
		if c < '0' || c > '9' {
			ok = false
			break
		}
		n = n*10 + int(c-'0')
		if n > max {
			return max
		}
	}
	if !ok {
		return def
	}
	if n < min {
		return min
	}
	return n
}

// withPassword: salinan respons dengan password sementara (dikirim SEKALI).
func (s *studentDetail) withPassword(tempPwd string) map[string]any {
	return map[string]any{
		"id": s.ID, "student_code": s.StudentCode, "nis": s.NIS, "name": s.Name,
		"gender": s.Gender, "class_id": s.ClassID, "class_name": s.ClassName,
		"username": s.Username, "status": s.Status, "is_guest": s.IsGuest,
		"email": s.Email, "parent_phone": s.ParentPhone,
		"temp_password": tempPwd,
	}
}
