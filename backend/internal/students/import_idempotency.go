package students

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/hkdf"
)

const (
	studentImportIdempotencyHeader      = "Idempotency-Key"
	maxStudentImportIdempotencyKeyBytes = 255
	studentImportResponseRetention      = 24 * time.Hour
	studentImportTombstoneRetention     = 7 * 24 * time.Hour
	studentImportCleanupBatchSize       = 500
	studentImportCryptoDomain           = "flowcbt/student-import-idempotency/v1"
	studentImportCryptoInfo             = "response-aes-256-gcm/v1"
)

type studentImportIdempotencyScope struct {
	TenantID    string
	UserID      string
	Key         string
	RequestHash [sha256.Size]byte
}

type studentImportIdempotencyRecord struct {
	TenantID    string
	UserID      string
	Key         string
	RequestHash []byte
	Status      string
	Ciphertext  []byte
	Nonce       []byte
	KeyID       string
}

type studentImportSealedResponse struct {
	Ciphertext []byte
	Nonce      []byte
	KeyID      string
}

// studentImportIdempotencyTx adalah operasi claim/replay di dalam transaksi
// caller. Finalize import menerima pgx.Tx yang sama sehingga efek import dan
// Complete tidak dapat commit terpisah.
type studentImportIdempotencyTx interface {
	pgx.Tx
	Claim(context.Context, studentImportIdempotencyScope, time.Duration) error
	Load(context.Context, studentImportIdempotencyScope) (*studentImportIdempotencyRecord, error)
	Complete(context.Context, studentImportIdempotencyScope, studentImportSealedResponse, time.Duration) error
}

type studentImportTxRunner func(context.Context, func(studentImportIdempotencyTx) error) error

type studentImportPostgresTx struct{ pgx.Tx }

func studentImportIntervalSeconds(value time.Duration) float64 {
	return value.Seconds()
}

// lockStudentImportTenant menegakkan tenant FOR UPDATE sebelum row
// idempotency pada Claim/Load. Status sengaja tidak dibaca/diputuskan di sini:
// replay complete mempertahankan kontrak lama, sedangkan otorisasi efek baru
// tetap dilakukan lockStudentWriteAuthorization saat finalize.
func lockStudentImportTenant(ctx context.Context, tx pgx.Tx, tenantID string) error {
	_, err := tx.Exec(ctx, `SELECT id FROM tenants WHERE id=$1 FOR UPDATE`, tenantID)
	return err
}

func (tx *studentImportPostgresTx) Claim(ctx context.Context, scope studentImportIdempotencyScope, retention time.Duration) error {
	if err := lockStudentImportTenant(ctx, tx, scope.TenantID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO student_import_idempotency(
			tenant_id, user_id, idempotency_key, request_hash, status, expires_at)
		VALUES ($1,$2,$3,$4,'processing',now()+($5 * interval '1 second'))
		ON CONFLICT (tenant_id,user_id,idempotency_key) DO NOTHING`,
		scope.TenantID, scope.UserID, scope.Key, scope.RequestHash[:], studentImportIntervalSeconds(retention))
	return err
}

func (tx *studentImportPostgresTx) Load(ctx context.Context, scope studentImportIdempotencyScope) (*studentImportIdempotencyRecord, error) {
	if err := lockStudentImportTenant(ctx, tx, scope.TenantID); err != nil {
		return nil, err
	}
	var record studentImportIdempotencyRecord
	err := tx.QueryRow(ctx, `
		SELECT tenant_id::text, user_id::text, idempotency_key, request_hash, status,
		       COALESCE(response_ciphertext,''::bytea), COALESCE(response_nonce,''::bytea),
		       COALESCE(key_id,'')
		FROM student_import_idempotency
		WHERE tenant_id=$1 AND user_id=$2 AND idempotency_key=$3
		FOR UPDATE`, scope.TenantID, scope.UserID, scope.Key).Scan(
		&record.TenantID, &record.UserID, &record.Key, &record.RequestHash, &record.Status,
		&record.Ciphertext, &record.Nonce, &record.KeyID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (tx *studentImportPostgresTx) Complete(
	ctx context.Context,
	scope studentImportIdempotencyScope,
	sealed studentImportSealedResponse,
	retention time.Duration,
) error {
	tag, err := tx.Exec(ctx, `
		UPDATE student_import_idempotency SET
			status='complete', response_ciphertext=$4, response_nonce=$5, key_id=$6,
			completed_at=now(), updated_at=now(), expires_at=now()+($7 * interval '1 second')
		WHERE tenant_id=$1 AND user_id=$2 AND idempotency_key=$3
		  AND request_hash=$8 AND status='processing'`,
		scope.TenantID, scope.UserID, scope.Key,
		sealed.Ciphertext, sealed.Nonce, sealed.KeyID,
		studentImportIntervalSeconds(retention), scope.RequestHash[:],
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return httpx.NewErr(http.StatusConflict, "IDEMPOTENCY_CLAIM_LOST", "Claim import berubah atau hilang; import dibatalkan. Ulangi request untuk mengambil replay.")
	}
	return nil
}

func studentImportClaimLostError() error {
	return httpx.NewErr(http.StatusConflict, "IDEMPOTENCY_CLAIM_LOST", "Record claim import tidak tersedia; tidak ada import baru yang dijalankan. Ulangi request.")
}

func validateStudentImportRecord(scope studentImportIdempotencyScope, record *studentImportIdempotencyRecord) error {
	if record == nil {
		return studentImportClaimLostError()
	}
	if record.TenantID != scope.TenantID || record.UserID != scope.UserID || record.Key != scope.Key {
		return httpx.NewErr(http.StatusConflict, "IDEMPOTENCY_KEY_REUSE", "Idempotency-Key tidak dapat digunakan untuk tenant/user ini")
	}
	if len(record.RequestHash) != sha256.Size || subtle.ConstantTimeCompare(record.RequestHash, scope.RequestHash[:]) != 1 {
		return httpx.NewErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency-Key sudah dipakai untuk payload yang berbeda")
	}
	return nil
}

// replayStudentImportResponse hanya mengembalikan response bila record complete.
// Processing adalah claim yang boleh dilanjutkan; expired dan decrypt error fail closed.
func replayStudentImportResponse(
	crypto *studentImportResponseCrypto,
	scope studentImportIdempotencyScope,
	record *studentImportIdempotencyRecord,
) ([]byte, bool, error) {
	if err := validateStudentImportRecord(scope, record); err != nil {
		return nil, false, err
	}
	switch record.Status {
	case "processing":
		return nil, false, nil
	case "expired":
		return nil, false, httpx.NewErr(http.StatusGone, "IDEMPOTENCY_EXPIRED", "Ciphertext respons import sudah kedaluwarsa dan dihapus. Buat import baru dengan UUID baru, jangan memakai key lama. Setelah tombstone dihapus, server tidak lagi mengenali key lama.")
	case "complete":
		plain, err := crypto.Open(scope, record)
		if err != nil {
			return nil, false, err
		}
		return plain, true, nil
	default:
		return nil, false, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Status respons idempotensi tidak valid; import dihentikan.")
	}
}

// runStudentImportIdempotency melakukan claim sebelum prepare/Argon2. Semua
// retry dengan hash sama boleh memfinalisasi processing, tetapi Load ... FOR UPDATE
// membuat hanya satu finalizer yang melihat processing. Finalizer lain membaca
// complete setelah menunggu dan mengembalikan plaintext response yang sama.
func runStudentImportIdempotency(
	ctx context.Context,
	runTx studentImportTxRunner,
	crypto *studentImportResponseCrypto,
	scope studentImportIdempotencyScope,
	retention time.Duration,
	prepare func(context.Context) error,
	finalize func(context.Context, pgx.Tx) ([]byte, error),
) ([]byte, bool, error) {
	if runTx == nil || crypto == nil || prepare == nil || finalize == nil {
		return nil, false, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Konfigurasi idempotensi import tidak lengkap.")
	}
	if strings.TrimSpace(scope.TenantID) == "" || strings.TrimSpace(scope.UserID) == "" {
		return nil, false, httpx.NewErr(http.StatusForbidden, "IDEMPOTENCY_USER_REQUIRED", "Tenant/user tidak teridentifikasi untuk Idempotency-Key")
	}
	if strings.TrimSpace(scope.Key) == "" {
		return nil, false, httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key wajib diisi untuk import siswa")
	}
	if retention <= 0 {
		return nil, false, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Retensi idempotensi import tidak valid.")
	}
	var response []byte
	replayed := false
	err := runTx(ctx, func(tx studentImportIdempotencyTx) error {
		if err := tx.Claim(ctx, scope, retention); err != nil {
			return err
		}
		record, err := tx.Load(ctx, scope)
		if err != nil {
			return err
		}
		var replay bool
		response, replay, err = replayStudentImportResponse(crypto, scope, record)
		replayed = replay
		return err
	})
	if err != nil || replayed {
		return response, replayed, err
	}

	// Kuota/validasi/Argon2 tetap di luar transaksi DB dan memakai limiter lama.
	if err := prepare(ctx); err != nil {
		return nil, false, err
	}

	err = runTx(ctx, func(tx studentImportIdempotencyTx) error {
		record, err := tx.Load(ctx, scope)
		if err != nil {
			return err
		}
		var replay bool
		response, replay, err = replayStudentImportResponse(crypto, scope, record)
		replayed = replay
		if err != nil || replayed {
			return err
		}
		if record.Status != "processing" {
			return httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Claim import tidak berada pada status yang dapat difinalisasi.")
		}
		plain, err := finalize(ctx, tx)
		if err != nil {
			return err
		}
		sealed, err := crypto.Seal(scope, plain)
		if err != nil {
			return err
		}
		if err := tx.Complete(ctx, scope, sealed, retention); err != nil {
			return err
		}
		response = plain
		replayed = false
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return response, replayed, nil
}

// ---------- AES-256-GCM response envelope ----------

type studentImportResponseCrypto struct {
	aead  cipher.AEAD
	keyID string
}

func newStudentImportResponseCrypto(snapshotKey, jwtSecret string) (*studentImportResponseCrypto, error) {
	var root []byte
	if snapshotKey != "" {
		decoded, err := hex.DecodeString(snapshotKey)
		if err != nil || len(decoded) != 32 {
			return nil, errors.New("SNAPSHOT_ENCRYPTION_KEY harus 64 karakter hex / 32 byte")
		}
		root = decoded
	} else {
		if len([]byte(jwtSecret)) < 32 {
			return nil, errors.New("JWT_SECRET fallback harus minimal 32 byte")
		}
		root = []byte(jwtSecret)
	}
	defer clear(root)

	// HKDF deterministik agar replay bekerja setelah restart; domain dan info
	// mencegah key yang sama dipakai untuk snapshot/proktor atau tujuan lain.
	reader := hkdf.New(sha256.New, root, []byte(studentImportCryptoDomain), []byte(studentImportCryptoInfo))
	key := make([]byte, 32)
	if _, err := io.ReadFull(reader, key); err != nil {
		return nil, fmt.Errorf("derive key import: %w", err)
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	keyFingerprint := sha256.Sum256(append([]byte(studentImportCryptoDomain+"/key-id\x00"), key...))
	return &studentImportResponseCrypto{aead: aead, keyID: hex.EncodeToString(keyFingerprint[:])}, nil
}

func studentImportAAD(scope studentImportIdempotencyScope) []byte {
	parts := [][]byte{
		[]byte(studentImportCryptoDomain), []byte(scope.TenantID), []byte(scope.UserID),
		[]byte(scope.Key), scope.RequestHash[:],
	}
	var size int
	for _, part := range parts {
		size += 8 + len(part)
	}
	out := make([]byte, 0, size)
	var length [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		out = append(out, length[:]...)
		out = append(out, part...)
	}
	return out
}

func (c *studentImportResponseCrypto) Seal(scope studentImportIdempotencyScope, plain []byte) (studentImportSealedResponse, error) {
	if c == nil || c.aead == nil || len(plain) == 0 {
		return studentImportSealedResponse{}, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_ENCRYPT_FAILED", "Respons import kosong/tidak dapat dienkripsi; import dibatalkan.")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return studentImportSealedResponse{}, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_ENCRYPT_FAILED", "Nonce acak untuk respons import gagal dibuat; import dibatalkan.")
	}
	ciphertext := c.aead.Seal(nil, nonce, plain, studentImportAAD(scope))
	return studentImportSealedResponse{Ciphertext: ciphertext, Nonce: nonce, KeyID: c.keyID}, nil
}

func (c *studentImportResponseCrypto) Open(scope studentImportIdempotencyScope, record *studentImportIdempotencyRecord) ([]byte, error) {
	if c == nil || c.aead == nil || record == nil {
		return nil, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Envelope respons import tidak valid.")
	}
	if len(record.KeyID) != len(c.keyID) || subtle.ConstantTimeCompare([]byte(record.KeyID), []byte(c.keyID)) != 1 {
		return nil, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_KEY_ROTATED", "Kunci enkripsi respons import berubah. Replay dihentikan agar tidak membuat import duplikat; pulihkan key sebelumnya atau minta cleanup Admin.")
	}
	if len(record.Nonce) != c.aead.NonceSize() || len(record.Ciphertext) < c.aead.Overhead() {
		return nil, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_RESPONSE_INVALID", "Nonce/ciphertext respons import tidak valid; replay dihentikan.")
	}
	plain, err := c.aead.Open(nil, record.Nonce, record.Ciphertext, studentImportAAD(scope))
	if err != nil {
		return nil, httpx.NewErr(http.StatusInternalServerError, "IDEMPOTENCY_DECRYPT_FAILED", "Respons import tidak dapat didekripsi/divalidasi. Replay dihentikan agar tidak membuat import duplikat.")
	}
	return plain, nil
}

// ---------- Idempotency-Key ----------

func scopeStudentImportIdempotencyUser(ctx context.Context, tx pgx.Tx, userID string) error {
	if strings.TrimSpace(userID) == "" {
		return httpx.NewErr(http.StatusForbidden, "IDEMPOTENCY_USER_REQUIRED", "User tidak teridentifikasi untuk Idempotency-Key")
	}
	// WithTenant telah meng-set app.tenant_id. Scope user juga LOCAL agar RLS
	// tenant+user gagal tertutup bila identitas staf tidak tersedia.
	_, err := tx.Exec(ctx, `SELECT set_config('app.user_id', $1, true)`, userID)
	return err
}

// Frontend membuat key import baru sebagai UUID v4. Validator tetap menerima
// key legacy agar replay record/draft lama tidak putus; setelah tombstone dihapus
// server tidak lagi mempunyai bukti untuk mengenali atau menolak key tersebut.
func studentImportKey(r *http.Request) (string, error) {
	values := r.Header.Values(studentImportIdempotencyHeader)
	if len(values) == 0 {
		return "", httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key wajib diisi untuk import siswa")
	}
	if len(values) != 1 {
		return "", httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "Idempotency-Key hanya boleh dikirim satu kali")
	}
	raw := values[0]
	key := strings.TrimSpace(raw)
	if key == "" || len(key) > maxStudentImportIdempotencyKeyBytes || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return "", httpx.NewErr(http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "Idempotency-Key harus 1–255 byte tanpa karakter kontrol")
	}
	return key, nil
}

// ---------- Cleanup Admin dan retensi ----------

type studentImportAdminBeginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

// CleanupExpiredStudentImportIdempotency hanya dipanggil dengan pool Admin.
// Ciphertext Complete disimpan untuk replay selama 24 jam, lalu dihapus dan
// hash/tombstone bertahan 7 hari agar retry lama fail closed selama periode itu.
// Setelah tombstone dihapus server TIDAK lagi mengenali key lama; jangan klaim
// penolakan selamanya. Import baru wajib memakai UUID baru.
//
// Invariant expires_at>created_at tetap terjaga: row Complete yang eligible
// mempunyai created_at<expires_at_lama<=now, sedangkan transisi menetapkan
// expires_at=now+7 hari tanpa mengubah created_at. Processing/expired hanya
// DELETE. SKIP LOCKED mencegah cleanup memotong finalisasi yang sedang aktif.
func CleanupExpiredStudentImportIdempotency(ctx context.Context, admin studentImportAdminBeginner, now time.Time) (int64, error) {
	if admin == nil {
		return 0, errors.New("admin DB untuk cleanup import tidak tersedia")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tx, err := admin.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanupCtx)
	}()

	tag, err := tx.Exec(ctx, `
		WITH batch AS (
			SELECT tenant_id,user_id,idempotency_key
			FROM student_import_idempotency
			WHERE status='complete' AND expires_at<=$1
			ORDER BY expires_at LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE student_import_idempotency AS target SET
			status='expired', response_ciphertext=NULL, response_nonce=NULL, key_id=NULL,
			updated_at=$1::timestamptz,
			expires_at=$1::timestamptz+($3::double precision * interval '1 second')
		FROM batch
		WHERE target.tenant_id=batch.tenant_id AND target.user_id=batch.user_id
		  AND target.idempotency_key=batch.idempotency_key`,
		now, studentImportCleanupBatchSize, studentImportIntervalSeconds(studentImportTombstoneRetention))
	if err != nil {
		return 0, err
	}
	affected := tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
		WITH batch AS (
			SELECT tenant_id,user_id,idempotency_key
			FROM student_import_idempotency
			WHERE status IN ('processing','expired') AND expires_at<=$1
			ORDER BY expires_at LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM student_import_idempotency AS target
		USING batch
		WHERE target.tenant_id=batch.tenant_id AND target.user_id=batch.user_id
		  AND target.idempotency_key=batch.idempotency_key`, now, studentImportCleanupBatchSize)
	if err != nil {
		return 0, err
	}
	affected += tag.RowsAffected()
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return affected, nil
}

// Pastikan adapter SQL tetap memenuhi interface pada compile time.
var _ studentImportIdempotencyTx = (*studentImportPostgresTx)(nil)
