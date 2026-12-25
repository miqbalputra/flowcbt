-- Idempotensi POST /student/auth/guest disimpan pada students agar tidak ada
-- tabel baru yang mengubah appTablePrivileges/RLS. Kolom baru nullable/default
-- sehingga seluruh baris lama tetap valid. Tidak ada access/refresh token atau
-- token ujian mentah yang disimpan: hanya UUID key, SHA-256 request, dan label.
ALTER TABLE students ADD COLUMN IF NOT EXISTS guest_idempotency_key TEXT;
ALTER TABLE students ADD COLUMN IF NOT EXISTS guest_request_hash BYTEA;
ALTER TABLE students ADD COLUMN IF NOT EXISTS guest_class_label TEXT NOT NULL DEFAULT '';

-- FAIL SAFE: migrasi berjalan dalam satu transaksi. Preflight menolak data
-- hasil partial migration/manual yang ambigu daripada memilih pemenang diam-diam.
DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM students
    WHERE (guest_idempotency_key IS NULL AND guest_request_hash IS NOT NULL)
       OR (guest_idempotency_key IS NOT NULL AND (
            guest_request_hash IS NULL
            OR octet_length(guest_request_hash) <> 32
            OR is_guest = false
            OR guest_idempotency_key !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            OR guest_idempotency_key = '00000000-0000-0000-0000-000000000000'
            OR char_length(guest_class_label) > 120
       ))
  ) THEN
    RAISE EXCEPTION 'Preflight 0015 menemukan payload idempotensi guest yang tidak valid; remediation manual diperlukan sebelum unique index dibuat';
  END IF;

  IF EXISTS (
    SELECT 1 FROM (
      SELECT guest_idempotency_key
      FROM students
      WHERE guest_idempotency_key IS NOT NULL
      GROUP BY guest_idempotency_key
      HAVING COUNT(*) > 1
    ) duplicates
  ) THEN
    RAISE EXCEPTION 'Preflight 0015 menemukan Idempotency-Key guest duplikat; remediation manual diperlukan sebelum unique index dibuat';
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname = 'students_guest_idempotency_payload'
      AND conrelid = 'students'::regclass
  ) THEN
    ALTER TABLE students ADD CONSTRAINT students_guest_idempotency_payload CHECK (
      (guest_idempotency_key IS NULL AND guest_request_hash IS NULL)
      OR (
        guest_idempotency_key IS NOT NULL
        AND guest_request_hash IS NOT NULL
        AND octet_length(guest_request_hash) = 32
        AND is_guest = true
        AND guest_idempotency_key ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        AND guest_idempotency_key <> '00000000-0000-0000-0000-000000000000'
        AND char_length(guest_class_label) <= 120
      )
    );
  END IF;
END $$;

-- Key sengaja unik global: reuse key untuk exam/tenant lain menjadi 409,
-- bukan identitas baru. NULL pada baris legacy tetap diizinkan banyak kali.
CREATE UNIQUE INDEX IF NOT EXISTS idx_students_guest_idempotency_key_unique
  ON students (guest_idempotency_key)
  WHERE guest_idempotency_key IS NOT NULL;
