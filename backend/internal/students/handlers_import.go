package students

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"
)

// ---------- Import siswa (FR-3.3, FR-3.3b) ----------

const (
	importMaxRows                   = 1000
	maxStudentImportBytes           = 10 << 20
	studentImportCommitBodyMaxBytes = 5 << 20
)

var importHeaders = []string{"Nama", "Jenis Kelamin", "Kelas", "NIS"}

// GET /students/import/template — template .xlsx dengan 2 baris contoh.
func (m *Module) importTemplate(w http.ResponseWriter, r *http.Request) {
	f := excelize.NewFile()
	defer f.Close()
	const sheet = "Siswa"
	_ = f.SetSheetName("Sheet1", sheet)
	for i, h := range importHeaders {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		_ = f.SetCellValue(sheet, cell, h)
	}
	samples := [][]string{
		{"Budi Santoso", "L", "X IPA 1", "2024001"},
		{"Siti Aminah", "P", "X IPA 2", "2024002"},
	}
	for rIdx, row := range samples {
		for cIdx, v := range row {
			cell, _ := excelize.CoordinatesToCellName(cIdx+1, rIdx+2)
			_ = f.SetCellValue(sheet, cell, v)
		}
	}
	_ = f.SetColWidth(sheet, "A", "D", 22)

	buf, err := f.WriteToBuffer()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", `attachment; filename="template_import_siswa.xlsx"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

type importRowOut struct {
	Line      int      `json:"line"`
	Name      string   `json:"name"`
	Gender    string   `json:"gender"`
	ClassName string   `json:"class_name"`
	NIS       string   `json:"nis"`
	OK        bool     `json:"ok"`
	Errors    []string `json:"errors"`
}

// POST /students/import/preview (multipart "file") — parse xlsx/csv & validasi baris.
func (m *Module) importPreview(w http.ResponseWriter, r *http.Request) {
	maxBytes := int64(maxStudentImportBytes)
	if configured := m.a.Cfg.UploadMaxBytes; configured > 0 && configured < maxBytes {
		maxBytes = configured
	}
	maxMemory := m.a.Cfg.UploadMultipartMemoryBytes
	if maxMemory <= 0 {
		maxMemory = 1 << 20
	}
	maxRows := m.a.Cfg.ImportMaxRows
	if maxRows <= 0 || maxRows > importMaxRows {
		maxRows = importMaxRows
	}
	rows, err := readImportFileWithLimits(w, r, maxBytes, maxMemory, maxRows)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	parsed := parseImportRows(rows)
	valid, invalid := 0, 0
	for _, row := range parsed {
		if row.OK {
			valid++
		} else {
			invalid++
		}
	}
	httpx.OK(w, map[string]any{"data": map[string]any{
		"rows": parsed, "valid_count": valid, "error_count": invalid,
	}})
}

type importCommitRow struct {
	Name      string `json:"name"`
	Gender    string `json:"gender"`
	ClassName string `json:"class_name"`
	NIS       string `json:"nis"`
}

type importCommitReq struct {
	Rows []importCommitRow `json:"rows"`
}

type loginCard struct {
	Name         string `json:"name"`
	ClassName    string `json:"class_name"`
	Username     string `json:"username"`
	TempPassword string `json:"temp_password"`
}

// POST /students/import/commit — claim idempotensi sebelum Argon2; efek import
// dan response terenkripsi commit/rollback dalam transaksi final yang sama.
func (m *Module) importCommit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	actorID := ctxinfo.UserID(ctx)
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(actorID) == "" {
		httpx.Error(w, httpx.NewErr(http.StatusForbidden, "IDEMPOTENCY_USER_REQUIRED", "Tenant/user tidak teridentifikasi untuk Idempotency-Key"))
		return
	}
	key, err := studentImportKey(r)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	body, err := readStudentImportCommitBody(w, r)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	requestHash := sha256.Sum256(body)
	var req importCommitReq
	if err := m.validateReq(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	maxRows := m.a.Cfg.ImportMaxRows
	if maxRows <= 0 || maxRows > importMaxRows {
		maxRows = importMaxRows
	}
	if len(req.Rows) > maxRows {
		httpx.Error(w, httpx.NewErr(400, "VALIDATION", "Maksimal "+itoa(maxRows)+" baris per import"))
		return
	}
	crypto, err := newStudentImportResponseCrypto(m.a.Cfg.SnapshotEncryptionKey, m.a.Cfg.JWTSecret)
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_ENCRYPTION_KEY_INVALID", "Kunci enkripsi import tidak valid; periksa SNAPSHOT_ENCRYPTION_KEY atau JWT_SECRET"))
		return
	}
	scope := studentImportIdempotencyScope{TenantID: tenantID, UserID: actorID, Key: key, RequestHash: requestHash}
	var runTx studentImportTxRunner = func(ctx context.Context, fn func(studentImportIdempotencyTx) error) error {
		return m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
			if err := scopeStudentImportIdempotencyUser(ctx, tx, actorID); err != nil {
				return err
			}
			return fn(&studentImportPostgresTx{Tx: tx})
		})
	}

	// Hasil prepare hanya dipakai finalizer yang benar-benar melihat processing.
	var maxStudents int
	var access classAccess
	var valid []importCommitRow
	var skipped int
	var credentials []preparedImportCredential
	prepare := func(ctx context.Context) error {
		// Kuota & status sewa tetap melalui billing/Admin seperti jalur lama.
		q, err := m.billing.Quota(ctx, tenantID)
		if err != nil {
			return err
		}
		if q == nil {
			return errors.New("kuota import tidak tersedia")
		}
		if q.ReadOnly {
			return httpx.NewErr(http.StatusForbidden, "READ_ONLY", "Sekolah sedang dalam mode baca-saja")
		}
		access, err = m.classAccess(ctx, tenantID)
		if err != nil {
			return err
		}
		valid, skipped = validateImportCommitRows(req.Rows)
		if remaining := q.MaxStudents - q.StudentsCount; len(valid) > remaining {
			return quotaExceededErr(remaining, len(valid))
		}
		maxStudents = q.MaxStudents
		// Argon2 berjalan di luar transaksi dan tetap dibatasi worker pool/global limiter.
		credentials, err = prepareImportHashes(ctx, valid, m.a.Cfg.Argon2Concurrency)
		return err
	}
	finalize := func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
		result, err := executeStudentImportTx(ctx, tx, tenantID, actorID, maxStudents, access, valid, skipped, credentials)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"data": map[string]any{
			"created": result.created, "skipped": result.skipped, "login_cards": result.loginCards,
		}})
	}
	response, replayed, err := runStudentImportIdempotency(
		ctx, runTx, crypto, scope, studentImportResponseRetention, prepare, finalize,
	)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if len(response) == 0 {
		httpx.Error(w, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Respons import tidak tersedia"))
		return
	}
	writeStudentImportResponse(w, response, replayed)
}

func readStudentImportCommitBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, studentImportCommitBodyMaxBytes)
	body, readErr := io.ReadAll(r.Body)
	_ = r.Body.Close()
	// validateReq memakai decoder/batas yang sama pada body yang dipulihkan.
	r.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		var maxErr *http.MaxBytesError
		if errors.As(readErr, &maxErr) {
			return nil, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Data terlalu besar (maks 5 MB)")
		}
		return nil, httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Body JSON tidak valid")
	}
	return body, nil
}

func writeStudentImportResponse(w http.ResponseWriter, response []byte, replayed bool) {
	w.Header().Set("Content-Type", "application/json")
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(response)
	_, _ = w.Write([]byte("\n"))
}

type importResult struct {
	created    int
	skipped    int
	loginCards []loginCard
}

// executeStudentImportTx mempertahankan batching, pengecekan kuota dalam
// transaksi, class access, duplicate filter, dan audit pada jalur lama.
func executeStudentImportTx(
	ctx context.Context,
	tx pgx.Tx,
	tenantID, actorID string,
	maxStudents int,
	access classAccess,
	valid []importCommitRow,
	skipped int,
	credentials []preparedImportCredential,
) (importResult, error) {
	result := importResult{skipped: skipped, loginCards: make([]loginCard, 0, len(valid))}
	if len(credentials) != len(valid) {
		return result, httpx.NewErr(http.StatusInternalServerError, "IMPORT_CREDENTIAL_INVALID", "Credential import tidak lengkap; import dibatalkan")
	}
	// maxStudents/access dari prepare hanya snapshot fail-fast. Timpa dengan
	// hasil guard final setelah tenant->actor lock; jangan memakai snapshot
	// sebelum Argon2 untuk keputusan kuota atau class restriction.
	authorization, err := lockStudentWriteAuthorization(ctx, tx, tenantID, actorID)
	if err != nil {
		return result, err
	}
	maxStudents = authorization.maxStudents
	access = authorization.access
	current := authorization.currentStudents
	remaining := maxStudents - current
	if len(valid) > remaining {
		return result, quotaExceededErr(remaining, len(valid))
	}

	classIDs := map[string]string{} // lower(name) -> id
	targets := make([]importTarget, 0, len(valid))
	for i, row := range valid {
		key := lowerKey(row.ClassName)
		classID, ok := classIDs[key]
		if !ok {
			var err error
			classID, err = ensureClassTx(ctx, tx, tenantID, row.ClassName, access.allowed)
			if err != nil {
				return result, err
			}
			classIDs[key] = classID
		}
		targets = append(targets, importTarget{row: row, class: classID, credential: credentials[i]})
	}

	filtered, duplicates, err := filterImportTargetsTx(ctx, tx, targets, access)
	if err != nil {
		return result, err
	}
	result.skipped += duplicates
	for _, target := range filtered {
		card, err := insertImportStudentSafePrepared(ctx, tx, tenantID, target.row, target.class, target.credential)
		if err != nil {
			return result, err
		}
		result.created++
		result.loginCards = append(result.loginCards, *card)
	}
	if err := auditTx(ctx, tx, tenantID, actorID, "student.import", "student", "",
		map[string]any{"created": result.created, "skipped": result.skipped}); err != nil {
		return result, err
	}
	return result, nil
}

type preparedImportCredential struct {
	passwordHash string
	tempPassword string
}

type importTarget struct {
	row        importCommitRow
	class      string
	credential preparedImportCredential
}

func validateImportCommitRows(rows []importCommitRow) ([]importCommitRow, int) {
	valid := make([]importCommitRow, 0, len(rows))
	skipped := 0
	dc := newDupChecker()
	for _, row := range rows {
		name := strings.TrimSpace(row.Name)
		gender, okGender := normalizeGender(row.Gender)
		className := strings.TrimSpace(row.ClassName)
		nis := strings.TrimSpace(row.NIS)
		if len([]rune(name)) < 3 || !okGender || className == "" {
			skipped++
			continue
		}
		if _, dup := dc.check(name, className, nis); dup {
			skipped++
			continue
		}
		valid = append(valid, importCommitRow{Name: name, Gender: gender, ClassName: className, NIS: nis})
	}
	return valid, skipped
}

func prepareImportCredential(ctx context.Context) (preparedImportCredential, error) {
	tempPassword, err := randomPassword()
	if err != nil {
		return preparedImportCredential{}, err
	}
	hash, err := auth.HashPasswordContext(ctx, tempPassword)
	if err != nil {
		return preparedImportCredential{}, err
	}
	return preparedImportCredential{passwordHash: hash, tempPassword: tempPassword}, nil
}

// prepareImportHashes memakai indeks atomik agar tidak ada goroutine feeder yang
// bocor saat context dibatalkan. Global Argon2 limiter tetap menjadi batas akhir
// konsumsi memori lintas seluruh request dalam proses.
func prepareImportHashes(ctx context.Context, rows []importCommitRow, concurrency int) ([]preparedImportCredential, error) {
	out := make([]preparedImportCredential, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	if concurrency <= 0 {
		concurrency = 2
	}
	if concurrency > 64 {
		concurrency = 64
	}
	if concurrency > len(rows) {
		concurrency = len(rows)
	}
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var next atomic.Int64
	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func() {
			defer wg.Done()
			for workerCtx.Err() == nil {
				index := int(next.Add(1)) - 1
				if index >= len(rows) {
					return
				}
				credential, err := prepareImportCredential(workerCtx)
				if err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
				out[index] = credential
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

const importLookupChunk = 100

func filterImportTargetsTx(ctx context.Context, tx pgx.Tx, targets []importTarget, access classAccess) ([]importTarget, int, error) {
	filtered := make([]importTarget, 0, len(targets))
	duplicates := 0
	for start := 0; start < len(targets); start += importLookupChunk {
		end := start + importLookupChunk
		if end > len(targets) {
			end = len(targets)
		}
		chunk := targets[start:end]
		nisValues := []string{}
		nameValues := []string{}
		classValues := []string{}
		for _, target := range chunk {
			if target.row.NIS != "" {
				nisValues = append(nisValues, target.row.NIS)
			} else {
				nameValues = append(nameValues, lowerKey(target.row.Name))
				classValues = append(classValues, target.class)
			}
		}
		existingNIS := map[string]struct{}{}
		existingNames := map[string]struct{}{}
		var err error
		if len(nisValues) > 0 {
			existingNIS, err = existingImportNIS(ctx, tx, nisValues, access)
			if err != nil {
				return nil, 0, err
			}
		}
		if len(nameValues) > 0 {
			existingNames, err = existingImportNames(ctx, tx, nameValues, classValues)
			if err != nil {
				return nil, 0, err
			}
		}
		for _, target := range chunk {
			duplicate := false
			if target.row.NIS != "" {
				_, duplicate = existingNIS[target.row.NIS]
			} else {
				_, duplicate = existingNames[lowerKey(target.row.Name)+"|"+lowerKey(target.class)]
			}
			if duplicate {
				duplicates++
				continue
			}
			filtered = append(filtered, target)
		}
	}
	return filtered, duplicates, nil
}

func existingImportNIS(ctx context.Context, tx pgx.Tx, values []string, access classAccess) (map[string]struct{}, error) {
	query := `SELECT nis FROM students WHERE nis=ANY($1::text[])
		AND status='active' AND is_guest=false AND merged_into_id IS NULL`
	args := []any{values}
	if access.restricted {
		query += ` AND class_id::text=ANY($2::text[])`
		args = append(args, access.idList())
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var nis string
		if err := rows.Scan(&nis); err != nil {
			return nil, err
		}
		out[nis] = struct{}{}
	}
	return out, rows.Err()
}

func existingImportNames(ctx context.Context, tx pgx.Tx, names, classes []string) (map[string]struct{}, error) {
	rows, err := tx.Query(ctx, `SELECT lower(trim(name)), class_id::text FROM students
		WHERE class_id::text=ANY($1::text[]) AND lower(trim(name))=ANY($2::text[])
		  AND status='active' AND is_guest=false AND merged_into_id IS NULL`, classes, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var name, classID string
		if err := rows.Scan(&name, &classID); err != nil {
			return nil, err
		}
		out[lowerKey(name)+"|"+lowerKey(classID)] = struct{}{}
	}
	return out, rows.Err()
}

// insertImportStudentSafe: wrapper compat; jalur produksi memakai varian
// Prepared agar Argon2 tidak pernah berjalan di dalam transaksi import.
func insertImportStudentSafe(ctx context.Context, tx pgx.Tx, tenantID string, row importCommitRow, classID string) (*loginCard, error) {
	credential, err := prepareImportCredential(ctx)
	if err != nil {
		return nil, err
	}
	return insertImportStudentSafePrepared(ctx, tx, tenantID, row, classID, credential)
}

func insertImportStudentSafePrepared(ctx context.Context, tx pgx.Tx, tenantID string, row importCommitRow, classID string, credential preparedImportCredential) (*loginCard, error) {
	for attempt := 0; attempt < 3; attempt++ {
		sp := "sp_imp_" + itoa(attempt)
		if _, err := tx.Exec(ctx, "SAVEPOINT "+sp); err != nil {
			return nil, err
		}
		card, err := insertImportStudentPrepared(ctx, tx, tenantID, row, classID, credential)
		if err == nil {
			if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT "+sp); err != nil {
				return nil, err
			}
			return card, nil
		}
		if isUniqueViolation(err) {
			if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+sp); rbErr != nil {
				return nil, rbErr
			}
			continue // kode/username baru; hash Argon2 tidak dihitung ulang
		}
		return nil, err
	}
	return nil, httpx.NewErr(409, "CONFLICT", "Gagal menghasilkan kode/username unik, coba lagi")
}

// insertImportStudent: wrapper compat untuk pemanggil lama.
func insertImportStudent(ctx context.Context, tx pgx.Tx, tenantID string, row importCommitRow, classID string) (*loginCard, error) {
	credential, err := prepareImportCredential(ctx)
	if err != nil {
		return nil, err
	}
	return insertImportStudentPrepared(ctx, tx, tenantID, row, classID, credential)
}

// insertImportStudentPrepared menulis satu siswa dengan hash yang sudah dihitung
// di luar transaksi (+ baris awal riwayat kelas).
func insertImportStudentPrepared(ctx context.Context, tx pgx.Tx, tenantID string, row importCommitRow, classID string, credential preparedImportCredential) (*loginCard, error) {
	suf, err := randomFrom(codeAlphabet, 6)
	if err != nil {
		return nil, err
	}
	code := "S-" + suf
	base := slugName(row.Name)
	if base == "" {
		base = "siswa"
	}
	if len(base) > 30 {
		base = base[:30]
	}
	sufU, err := randomFrom("abcdefghjkmnpqrstuvwxyz23456789", 3)
	if err != nil {
		return nil, err
	}
	username := base + sufU
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO students(tenant_id, student_code, nis, name, gender, class_id, username, password_hash)
		VALUES ($1,$2,NULLIF($3,''),$4,$5,NULLIF($6,'')::uuid,$7,$8)
		RETURNING id::text`, tenantID, code, row.NIS, row.Name, row.Gender, classID, username, credential.passwordHash).Scan(&id); err != nil {
		return nil, err
	}
	if classID != "" {
		if _, err := tx.Exec(ctx,
			`INSERT INTO student_class_history(tenant_id, student_id, class_id) VALUES ($1,$2,$3)`,
			tenantID, id, classID); err != nil {
			return nil, err
		}
	}
	return &loginCard{Name: row.Name, ClassName: row.ClassName, Username: username, TempPassword: credential.tempPassword}, nil
}

// ensureClassTx: ambil kelas by nama atau buat baru. Map nil berarti pemanggil
// tidak dibatasi; teacher terbatas tidak boleh membuat/memakai kelas di luar map.
func ensureClassTx(ctx context.Context, tx pgx.Tx, tenantID, name string, allowed ...map[string]struct{}) (string, error) {
	allows := func(id string) bool {
		if len(allowed) == 0 || allowed[0] == nil {
			return true
		}
		_, ok := allowed[0][id]
		return ok
	}
	deny := func() (string, error) {
		return "", httpx.NewErr(403, "CLASS_RESTRICTED", "Kelas di luar batasan akun guru")
	}
	if len(allowed) > 0 && allowed[0] != nil {
		ids := make([]string, 0, len(allowed[0]))
		for id := range allowed[0] {
			ids = append(ids, id)
		}
		var restrictedID string
		// Nama kelas dapat berulang lintas academic_year. Pilih langsung ID yang
		// diizinkan agar kelas lain dengan nama sama tidak memblokir/membocorkan.
		err := tx.QueryRow(ctx, `SELECT id::text FROM classes
			WHERE lower(name)=lower($1) AND id::text=ANY($2::text[])
			ORDER BY archived ASC, created_at DESC LIMIT 1`, name, ids).Scan(&restrictedID)
		if err == pgx.ErrNoRows {
			return deny()
		}
		if err != nil {
			return "", err
		}
		return restrictedID, nil
	}
	var id string
	err := tx.QueryRow(ctx, `
		SELECT id::text FROM classes WHERE lower(name)=lower($1)
		ORDER BY archived ASC, created_at DESC LIMIT 1`, name).Scan(&id)
	if err == nil {
		if !allows(id) {
			return deny()
		}
		return id, nil
	}
	if err != pgx.ErrNoRows {
		return "", err
	}
	if len(allowed) > 0 && allowed[0] != nil {
		return deny()
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO classes(tenant_id, name) VALUES ($1,$2)
		ON CONFLICT DO NOTHING
		RETURNING id::text`, tenantID, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != pgx.ErrNoRows {
		return "", err
	}
	// Kalah race dengan operasi lain -> ambil yang sudah ada.
	err = tx.QueryRow(ctx, `
		SELECT id::text FROM classes WHERE lower(name)=lower($1)
		ORDER BY archived ASC, created_at DESC LIMIT 1`, name).Scan(&id)
	if err == nil && !allows(id) {
		return deny()
	}
	return id, err
}

// ---------- Util baca berkas ----------

// readImportFile: wrapper compat dengan batas default 10 MB/1000 baris.
func readImportFile(r *http.Request) ([][]string, error) {
	return readImportFileWithLimits(nil, r, maxStudentImportBytes, 1<<20, importMaxRows)
}

func readImportFileWithLimits(w http.ResponseWriter, r *http.Request, maxBytes, maxMemory int64, maxRows int) ([][]string, error) {
	if maxRows <= 0 || maxRows > importMaxRows {
		maxRows = importMaxRows
	}
	defer httpx.CleanupMultipart(r)
	if err := httpx.ParseMultipartForm(w, r, maxBytes, maxMemory); err != nil {
		return nil, err
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		return nil, httpx.NewErr(400, "VALIDATION", "Berkas 'file' wajib diunggah")
	}
	defer file.Close()
	tmp, err := httpx.SpoolUpload(file, maxBytes, "flowcbt-students-*")
	if err != nil {
		return nil, err
	}
	defer httpx.CleanupTempFile(tmp)
	name := ""
	if header != nil {
		name = strings.ToLower(header.Filename)
	}
	switch {
	case strings.HasSuffix(name, ".csv"):
		return readCSVRows(tmp, maxRows)
	case strings.HasSuffix(name, ".xlsx"):
		return httpx.ReadXLSXRows(tmp.Name(), maxBytes, httpx.DefaultMaxOfficeUncompressedBytes, maxRows)
	default:
		magic := make([]byte, 4)
		n, readErr := io.ReadFull(tmp, magic)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return nil, httpx.NewErr(400, "VALIDATION", "Gagal membaca berkas")
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if isZip(magic[:n]) {
			return httpx.ReadXLSXRows(tmp.Name(), maxBytes, httpx.DefaultMaxOfficeUncompressedBytes, maxRows)
		}
		return readCSVRows(tmp, maxRows)
	}
}

func isZip(b []byte) bool {
	return len(b) >= 4 && b[0] == 'P' && b[1] == 'K' && (b[2] == 3 || b[2] == 5 || b[2] == 7)
}

func parseXLSXRows(data []byte, rowLimits ...int) ([][]string, error) {
	maxRows := importMaxRows
	if len(rowLimits) > 0 {
		maxRows = rowLimits[0]
	}
	if maxRows <= 0 || maxRows > importMaxRows {
		maxRows = importMaxRows
	}
	tmp, err := httpx.SpoolUpload(bytes.NewReader(data), maxStudentImportBytes, "flowcbt-students-*.xlsx")
	if err != nil {
		return nil, err
	}
	defer httpx.CleanupTempFile(tmp)
	rows, err := httpx.ReadXLSXRows(tmp.Name(), maxStudentImportBytes, httpx.DefaultMaxOfficeUncompressedBytes, maxRows)
	if err != nil {
		return nil, httpx.NormalizeOfficeError(err)
	}
	return rows, nil
}

func parseCSVRows(data []byte) ([][]string, error) {
	return readCSVRows(bytes.NewReader(trimBOM(data)), importMaxRows)
}

func readCSVRows(input io.Reader, maxRows int) ([][]string, error) {
	if maxRows <= 0 || maxRows > importMaxRows {
		maxRows = importMaxRows
	}
	buffered := bufio.NewReader(input)
	head, _ := buffered.Peek(64 << 10)
	if i := indexByte(head, '\n'); i >= 0 {
		head = head[:i]
	}
	sep := ','
	if countByte(head, ';') > countByte(head, ',') {
		sep = ';'
	}
	reader := csv.NewReader(buffered)
	reader.Comma = sep
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	rows := make([][]string, 0, 128)
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, httpx.NewErr(400, "VALIDATION", "Berkas CSV tidak dapat dibaca")
		}
		if len(rows) >= maxRows+1 {
			return nil, httpx.NewErr(400, "VALIDATION", "Maksimal "+itoa(maxRows)+" baris per import")
		}
		if len(record) > httpx.MaxImportColumns {
			return nil, httpx.NewErr(400, "VALIDATION", "Jumlah kolom import melebihi batas")
		}
		if len(rows) == 0 && len(record) > 0 {
			record[0] = strings.TrimPrefix(record[0], "\uFEFF")
		}
		for _, cell := range record {
			if len(cell) > httpx.MaxImportCellBytes {
				return nil, httpx.NewErr(413, "BODY_TOO_LARGE", "Ukuran sel import melebihi batas")
			}
		}
		rows = append(rows, record)
	}
	return rows, nil
}

func trimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func countByte(b []byte, c byte) int {
	n := 0
	for _, v := range b {
		if v == c {
			n++
		}
	}
	return n
}

func lowerKey(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// dupChecker: deteksi duplikat dalam satu batch impor.
// Dua baris dianggap duplikat bila NIS sama (dua-duanya terisi), atau
// nama+kelas sama ketika salah satu NIS kosong.
type dupChecker struct {
	nis map[string]bool
	nc  map[string]string // "nama|kelas" -> NIS baris pertama ("" bila tanpa NIS)
}

func newDupChecker() *dupChecker {
	return &dupChecker{nis: map[string]bool{}, nc: map[string]string{}}
}

func (d *dupChecker) check(name, className, nis string) (string, bool) {
	key := lowerKey(name) + "|" + lowerKey(className)
	if nis != "" {
		if d.nis[nis] {
			return "NIS duplikat dalam berkas", true
		}
		if prev, ok := d.nc[key]; ok && prev == "" {
			return "Duplikat nama+kelas dalam berkas", true
		}
		d.nis[nis] = true
		if _, ok := d.nc[key]; !ok {
			d.nc[key] = nis
		}
		return "", false
	}
	if _, ok := d.nc[key]; ok {
		return "Duplikat nama+kelas dalam berkas", true
	}
	d.nc[key] = ""
	return "", false
}

// parseImportRows: deteksi header, validasi tiap baris, deteksi duplikat dalam berkas.
func parseImportRows(rows [][]string) []importRowOut {
	// Default: urutan kolom template (Nama;Jenis Kelamin;Kelas;NIS), tanpa header.
	colName, colGender, colClass, colNIS := 0, 1, 2, 3
	start := 0
	if len(rows) > 0 {
		hits, cn, cg, cc, cnis := 0, -1, -1, -1, -1
		for i, c := range rows[0] {
			cl := lowerKey(c)
			switch {
			case cn < 0 && cl != "" && strings.Contains(cl, "nama"):
				cn, hits = i, hits+1
			case cg < 0 && (strings.Contains(cl, "kelamin") || cl == "jk"):
				cg, hits = i, hits+1
			case cc < 0 && (strings.Contains(cl, "kelas") || strings.Contains(cl, "class")):
				cc, hits = i, hits+1
			case cnis < 0 && strings.Contains(cl, "nis"):
				cnis, hits = i, hits+1
			}
		}
		if hits >= 2 && cn >= 0 {
			// Header terdeteksi: pakai kolom yang ditemukan (fallback posisi standar).
			colName, colGender, colClass, colNIS = cn, cg, cc, cnis
			if colGender < 0 {
				colGender = 1
			}
			if colClass < 0 {
				colClass = 2
			}
			if colNIS < 0 {
				colNIS = 3
			}
			start = 1
		}
	}

	out := []importRowOut{}
	dc := newDupChecker()
	for i := start; i < len(rows); i++ {
		row := rows[i]
		cell := func(idx int) string {
			if idx >= 0 && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
			return ""
		}
		name := cell(colName)
		genderRaw := cell(colGender)
		className := cell(colClass)
		nis := cell(colNIS)
		if name == "" && genderRaw == "" && className == "" && nis == "" {
			continue
		}
		errs := []string{}
		if len([]rune(name)) < 3 {
			errs = append(errs, "Nama minimal 3 karakter")
		}
		gender := genderRaw
		if g, ok := normalizeGender(genderRaw); ok {
			gender = g
		} else {
			errs = append(errs, "Jenis kelamin harus L atau P")
		}
		if className == "" {
			errs = append(errs, "Kelas tidak boleh kosong")
		}
		if className != "" && len([]rune(name)) >= 3 {
			if reason, dup := dc.check(name, className, nis); dup {
				errs = append(errs, reason)
			}
		}
		out = append(out, importRowOut{
			Line: i + 1, Name: name, Gender: gender, ClassName: className, NIS: nis,
			OK: len(errs) == 0, Errors: errs,
		})
	}
	return out
}
