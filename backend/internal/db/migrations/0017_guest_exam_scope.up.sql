-- 0017: scope Idempotency-Key tamu per tenant+exam.
-- 0015 boleh tetap dipakai harness yang sudah ada; migrasi ini additive dan
-- berjalan dalam transaksi migrator. Tidak ada token/session yang disimpan.
ALTER TABLE students ADD COLUMN IF NOT EXISTS guest_exam_id UUID;

-- Backfill harus stabil terhadap INSERT/DELETE participant atau perubahan exam
-- selama preflight. SHARE masih mengizinkan pembaca lain tetapi menahan writer.
LOCK TABLE exam_participants IN SHARE MODE;
LOCK TABLE exams IN SHARE MODE;

DO $$
BEGIN
  -- FAIL SAFE: jangan menebak exam dari code/nama/payload. Baris yang belum
  -- mempunyai scope wajib memiliki SATU exam participant valid pada tenant yang
  -- sama. Baris hasil partial migration wajib menunjuk participant yang cocok.
  IF EXISTS (
    SELECT 1
    FROM students s
    WHERE (s.guest_idempotency_key IS NULL AND s.guest_exam_id IS NOT NULL)
       OR (
        s.guest_idempotency_key IS NOT NULL AND EXISTS (
          SELECT 1
          FROM exam_participants ep
          LEFT JOIN exams e ON e.id=ep.exam_id
          WHERE ep.student_id=s.id
            AND (ep.tenant_id IS DISTINCT FROM s.tenant_id
                 OR e.id IS NULL
                 OR e.tenant_id IS DISTINCT FROM s.tenant_id)
        )
       )
       OR (
        s.guest_idempotency_key IS NOT NULL
        AND s.guest_exam_id IS NULL
        AND ((
          SELECT COUNT(DISTINCT ep.exam_id)
          FROM exam_participants ep
          JOIN exams e ON e.id=ep.exam_id AND e.tenant_id=s.tenant_id
          WHERE ep.student_id=s.id AND ep.tenant_id=s.tenant_id
        ) <> 1)
       )
       OR (
        s.guest_idempotency_key IS NOT NULL
        AND s.guest_exam_id IS NOT NULL
        AND NOT EXISTS (
          SELECT 1
          FROM exam_participants ep
          JOIN exams e ON e.id=ep.exam_id AND e.tenant_id=s.tenant_id
          WHERE ep.student_id=s.id
            AND ep.tenant_id=s.tenant_id
            AND ep.exam_id=s.guest_exam_id
        )
       )
  ) THEN
    RAISE EXCEPTION 'Preflight 0017 menemukan scope exam tamu yang hilang/ambigu/lintas tenant; remediation manual diperlukan';
  END IF;
END $$;

-- Preflight di atas membuktikan subquery ini exactly one untuk setiap baris
-- yang di-update. LIMIT bukan pemilih pemenang dan tidak dipakai untuk rows ambigu.
UPDATE students s
SET guest_exam_id=(
  SELECT ep.exam_id
  FROM exam_participants ep
  JOIN exams e ON e.id=ep.exam_id AND e.tenant_id=s.tenant_id
  WHERE ep.student_id=s.id AND ep.tenant_id=s.tenant_id
  LIMIT 1
)
WHERE s.guest_idempotency_key IS NOT NULL AND s.guest_exam_id IS NULL;

DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM students
    WHERE (guest_idempotency_key IS NULL AND guest_exam_id IS NOT NULL)
       OR (guest_idempotency_key IS NOT NULL AND guest_exam_id IS NULL)
  ) THEN
    RAISE EXCEPTION 'Preflight 0017 gagal melengkapi guest_exam_id secara fail-safe';
  END IF;

  IF EXISTS (
    SELECT 1 FROM (
      SELECT tenant_id, guest_exam_id, guest_idempotency_key
      FROM students
      WHERE guest_idempotency_key IS NOT NULL
      GROUP BY tenant_id, guest_exam_id, guest_idempotency_key
      HAVING COUNT(*) > 1
    ) duplicates
  ) THEN
    RAISE EXCEPTION 'Preflight 0017 menemukan key duplikat dalam scope tenant+exam yang sama';
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname='students_guest_exam_scope'
      AND conrelid='students'::regclass
  ) THEN
    ALTER TABLE students ADD CONSTRAINT students_guest_exam_scope CHECK (
      (guest_idempotency_key IS NULL AND guest_exam_id IS NULL)
      OR (guest_idempotency_key IS NOT NULL AND guest_exam_id IS NOT NULL)
    );
  END IF;
END $$;

-- Kontrak lama 0015 mengunci key secara global. Index itu harus dilepas agar
-- key random yang sama dapat dipakai independently untuk exam berbeda. Unique
-- baru tetap mencegah duplicate/replay ambigu dalam tenant+exam yang sama.
DROP INDEX IF EXISTS idx_students_guest_idempotency_key_unique;
CREATE UNIQUE INDEX IF NOT EXISTS idx_students_guest_exam_key_unique
  ON students (tenant_id, guest_exam_id, guest_idempotency_key)
  WHERE guest_idempotency_key IS NOT NULL;
