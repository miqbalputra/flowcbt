package questionsets

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/examaccess"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
)

// Batas default unggahan media per berkas. Nilai efektif dapat dikecilkan
// melalui Config.UploadMaxBytes; overhead multipart dibatasi terpisah.
const maxUploadBytes = 20 << 20

// ekstensi ↔ Content-Type yang diizinkan (jpg/png/gif/webp/mp3/wav/ogg).
var allowedMedia = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".webp": "image/webp",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg",
}

// uploadMedia menerima POST /media/upload (multipart "file"). Berkas di-stream
// ke temporary file; hanya 512 byte pertama ditahan untuk content sniffing.
func (m *Module) uploadMedia(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := m.tenant(w, r)
	if !ok {
		return
	}
	if !validMediaUUID(tenantID) || !safeMediaSegment(tenantID) {
		httpx.Error(w, httpx.ErrBadRequest)
		return
	}
	maxBytes := m.a.Cfg.UploadMaxBytes
	if maxBytes <= 0 {
		maxBytes = maxUploadBytes
	}
	maxMemory := m.a.Cfg.UploadMultipartMemoryBytes
	if maxMemory <= 0 {
		maxMemory = 1 << 20
	}
	defer httpx.CleanupMultipart(r)
	if err := httpx.ParseMultipartForm(w, r, maxBytes, maxMemory); err != nil {
		httpx.Error(w, err)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Berkas 'file' tidak ada pada form-data"))
		return
	}
	defer file.Close()
	if header.Size > maxBytes {
		httpx.Error(w, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Ukuran berkas melebihi batas"))
		return
	}
	ext := strings.ToLower(filepath.Ext(header.Filename))
	contentType, known := allowedMedia[ext]
	if !known {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION",
			"Tipe berkas tidak didukung (jpg/png/gif/webp/mp3/wav/ogg)"))
		return
	}
	uuid, err := newUUIDv4()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	name := uuid + ext
	dir := filepath.Join(m.a.Cfg.UploadDir, tenantID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		httpx.Error(w, err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".media-upload-*")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	tmpPath := tmp.Name()
	finalPath := filepath.Join(dir, name)
	finalCreated, committed := false, false
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		if finalCreated && !committed {
			_ = os.Remove(finalPath)
		}
	}()
	if err := tmp.Chmod(0o640); err != nil {
		httpx.Error(w, err)
		return
	}

	capture := &mediaCaptureWriter{w: tmp, sniff: make([]byte, 0, 512)}
	_, err = io.CopyBuffer(capture, io.LimitReader(file, maxBytes+1), make([]byte, 32<<10))
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if capture.written > maxBytes {
		httpx.Error(w, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Ukuran berkas melebihi batas"))
		return
	}
	if capture.written == 0 || !mediaContentMatches(capture.sniff, contentType) {
		sniff := http.DetectContentType(capture.sniff)
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION",
			"Isi berkas tidak sesuai ekstensi (terdeteksi "+sniff+")"))
		return
	}
	if err := tmp.Close(); err != nil {
		httpx.Error(w, err)
		return
	}
	// Hard-link bersifat atomic dan tidak menimpa bila UUID bertabrakan. File
	// final belum dapat dibaca melalui endpoint karena authorization mensyaratkan
	// row media yang baru dibuat pada transaksi berikutnya.
	if err := os.Link(tmpPath, finalPath); err != nil {
		httpx.Error(w, err)
		return
	}
	finalCreated = true

	var info mediaInfo
	quota := m.a.Cfg.StorageMediaPerTenantBytes
	if quota <= 0 {
		quota = 1 << 30
	}
	err = m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		var used int64
		if err := tx.QueryRow(r.Context(), `SELECT media_bytes_used FROM tenants WHERE id=$1 FOR UPDATE`, tenantID).
			Scan(&used); err != nil {
			return err
		}
		if used < 0 || used > quota || capture.written > quota-used {
			return httpx.NewErr(http.StatusBadRequest, "STORAGE_EXCEEDED",
				"Penyimpanan media tenant penuh")
		}
		relPath := tenantID + "/" + name
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO media(tenant_id, filename, path, size, content_type, created_by)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6,'')::uuid)`,
			tenantID, header.Filename, relPath, capture.written, contentType, ctxinfo.UserID(r.Context())); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `
			UPDATE tenants SET media_bytes_used = media_bytes_used + $2, updated_at=now() WHERE id=$1`,
			tenantID, capture.written); err != nil {
			return err
		}
		info = mediaInfo{
			URL:         "/api/v1/media/" + relPath,
			Filename:    header.Filename,
			Size:        capture.written,
			ContentType: contentType,
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	committed = true
	httpx.Created(w, map[string]any{"data": info})
}

// mediaCaptureWriter menyalin streaming sekaligus menangkap maksimal 512 byte
// yang benar-benar berhasil ditulis. written dihitung dari ukuran aktual, bukan
// FileHeader.Size yang dapat tidak tersedia/dipalsukan client.
type mediaCaptureWriter struct {
	w       io.Writer
	sniff   []byte
	written int64
}

func (w *mediaCaptureWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if n > 0 {
		w.written += int64(n)
		remaining := 512 - len(w.sniff)
		if remaining > 0 {
			captureLen := n
			if captureLen > remaining {
				captureLen = remaining
			}
			w.sniff = append(w.sniff, p[:captureLen]...)
		}
	}
	return n, err
}

func mediaContentMatches(data []byte, declared string) bool {
	if len(data) == 0 {
		return false
	}
	n := len(data)
	if n > 512 {
		n = 512
	}
	sniff := http.DetectContentType(data[:n])
	return sniff == declared || compatibleType(sniff, declared)
}

// compatibleType menoleransi variasi sniff (mis. x-wav dan application/ogg).
func compatibleType(sniff, declared string) bool {
	sniff = strings.TrimSpace(strings.SplitN(sniff, ";", 2)[0])
	if sniff == declared {
		return true
	}
	switch declared {
	case "audio/wav":
		return sniff == "audio/x-wav" || sniff == "audio/vnd.wave"
	case "audio/ogg":
		return sniff == "application/ogg" || strings.HasPrefix(sniff, "application/ogg")
	case "image/jpeg":
		return sniff == "image/jpg"
	}
	return false
}

func validMediaUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

func safeMediaSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 128 || strings.ContainsAny(s, "/\\\x00\r\n") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// parseMediaObjectPath hanya menerima <tenant>/<file>. Secara eksplisit menolak
// exam-snapshots dan seluruh path bertingkat; path tersebut memakai endpoint
// proktor terenkripsi/otorisasi terpisah, bukan media bank soal.
func parseMediaObjectPath(r *http.Request) (tenant, name, rel string, ok bool) {
	rawPath := r.URL.Path
	if i := strings.Index(rawPath, "/media/"); i >= 0 {
		rawPath = rawPath[i+len("/media/"):]
	}
	for _, segment := range strings.Split(rawPath, "/") {
		if segment == ".." || segment == "exam-snapshots" {
			return "", "", "", false
		}
	}
	clean := path.Clean("/" + rawPath)
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	if len(parts) != 2 || !safeMediaSegment(parts[0]) || !safeMediaSegment(parts[1]) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[0] + "/" + parts[1], true
}

const mediaStaffAccessSQL = `
SELECT content_type, size FROM media WHERE tenant_id=$1 AND path=$2`

// mediaStudentAccessSQL memverifikasi objek dan relasinya ke ujian yang benar-
// benar dapat diakses siswa. Grant participant/login/assignment diterapkan
// SEBELUM cabang jadwal OR own-attempt, sehingga keduanya memakai gate bersama
// detail/start/list. Parameter $1..$3 mengikuti kontrak examaccess.StudentExamGrantSQL;
// $4=tenant, $5=object path, dan $6=URL media yang dicari dalam konten.
const mediaStudentAccessSQL = `
WITH accessible_exams AS (
  SELECT e.id, e.question_set_id, e.question_set_version_id
  FROM exams e
  WHERE e.tenant_id=$4 AND e.status='published'
    AND ` + examaccess.StudentExamGrantSQL + `
    AND (
      (now() >= e.open_at AND now() <= e.close_at)
      OR EXISTS (SELECT 1 FROM attempts a WHERE a.exam_id=e.id AND a.student_id=$1)
    )
)
SELECT md.content_type, md.size,
  EXISTS (
    SELECT 1 FROM questions q JOIN accessible_exams ae ON ae.question_set_id=q.question_set_id
    WHERE q.tenant_id=$4 AND q.set_version_id IS NOT DISTINCT FROM ae.question_set_version_id
      AND (strpos(q.body, $6)>0 OR strpos(q.options::text, $6)>0)
  ) OR EXISTS (
    SELECT 1 FROM stimuli s JOIN accessible_exams ae ON ae.question_set_id=s.question_set_id
    WHERE s.tenant_id=$4 AND (strpos(s.content, $6)>0 OR strpos(s.media::text, $6)>0)
  ) AS allowed
FROM media md WHERE md.tenant_id=$4 AND md.path=$5`

// authorizeStudentMedia memuat student aktif dan menjalankan object
// authorization dalam transaksi tenant yang sama. Dipisahkan dari serveMedia
// agar kontrak argument SQL dan penolakan dapat diregression-test tanpa disk.
func authorizeStudentMedia(ctx context.Context, tx pgx.Tx, tenant, rel, studentID string) (string, int64, error) {
	var isGuest bool
	var classID *string
	if err := tx.QueryRow(ctx, `
		SELECT is_guest, class_id::text FROM students
		WHERE id=$1 AND status='active'`, studentID).Scan(&isGuest, &classID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", 0, httpx.ErrForbidden
		}
		return "", 0, err
	}
	var classArg any
	if classID != nil {
		classArg = *classID
	}
	var contentType string
	var size int64
	var allowed bool
	err := tx.QueryRow(ctx, mediaStudentAccessSQL, studentID, classArg, isGuest,
		tenant, rel, "/api/v1/media/"+rel).Scan(&contentType, &size, &allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, httpx.ErrNotFound
	}
	if err != nil {
		return "", 0, err
	}
	if !allowed {
		return "", 0, httpx.ErrForbidden
	}
	return contentType, size, nil
}

// serveMedia melakukan object authorization berbasis DB sebelum membuka file.
// Metadata path saja tidak cukup: siswa hanya mendapat objek yang dipakai oleh
// ujian yang dapat diaksesnya, sedangkan exam-snapshots selalu ditolak.
func (m *Module) serveMedia(w http.ResponseWriter, r *http.Request) {
	claims := ctxinfo.Claims(r.Context())
	if claims == nil {
		httpx.Error(w, httpx.ErrUnauthorized)
		return
	}
	tenant, name, rel, ok := parseMediaObjectPath(r)
	if !ok || !validMediaUUID(tenant) {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if claims.TenantID == "" {
		if claims.Role != "superadmin" {
			httpx.Error(w, httpx.ErrForbidden)
			return
		}
	} else if claims.TenantID != tenant {
		httpx.Error(w, httpx.ErrForbidden)
		return
	}

	var contentType string
	var size int64
	err := m.a.DB.WithTenant(r.Context(), tenant, func(tx pgx.Tx) error {
		if claims.Role == "student" {
			if claims.SID == "" {
				return httpx.ErrForbidden
			}
			var accessErr error
			contentType, size, accessErr = authorizeStudentMedia(r.Context(), tx, tenant, rel, claims.SID)
			return accessErr
		}
		err := tx.QueryRow(r.Context(), mediaStaffAccessSQL, tenant, rel).Scan(&contentType, &size)
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.ErrNotFound
		}
		return err
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	file, stat, err := openMediaFile(m.a.Cfg.UploadDir, tenant, name)
	if err != nil {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	defer file.Close()
	if !stat.Mode().IsRegular() || stat.Size() != size {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, name, stat.ModTime(), file)
}

// openMediaFile menolak symlink dan memastikan objek merupakan direct child dari
// direktori tenant di bawah root yang dikonfigurasi.
func openMediaFile(root, tenant, name string) (*os.File, os.FileInfo, error) {
	if !safeMediaSegment(tenant) || !safeMediaSegment(name) {
		return nil, nil, os.ErrPermission
	}
	rootEval, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, err
	}
	rootAbs, err := filepath.Abs(rootEval)
	if err != nil {
		return nil, nil, err
	}
	tenantEval, err := filepath.EvalSymlinks(filepath.Join(rootAbs, tenant))
	if err != nil {
		return nil, nil, err
	}
	relTenant, err := filepath.Rel(rootAbs, tenantEval)
	if err != nil || relTenant != tenant {
		return nil, nil, os.ErrPermission
	}
	candidate := filepath.Join(tenantEval, name)
	st, err := os.Lstat(candidate)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return nil, nil, os.ErrPermission
	}
	file, err := os.Open(candidate)
	if err != nil {
		return nil, nil, err
	}
	st, err = file.Stat()
	if err != nil || !st.Mode().IsRegular() {
		file.Close()
		return nil, nil, os.ErrPermission
	}
	return file, st, nil
}

// noDir dipertahankan untuk kompatibilitas package-internal; handler aktif tidak
// lagi memakai FileServer sehingga authorization tidak dapat dilewati.
type noDir struct{ root http.Dir }

func (n noDir) Open(name string) (http.File, error) {
	f, err := n.root.Open(name)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if st.IsDir() {
		f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}

// newUUIDv4 menghasilkan UUID v4 acak (crypto/rand) tanpa dependensi eksternal.
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
