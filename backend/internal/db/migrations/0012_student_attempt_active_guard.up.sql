-- FAIL SAFE: mencegah dua attempt nonfinal untuk pasangan exam+student.
-- BACKUP/STAGING: backup database dan jalankan preflight berikut lebih dulu.
--   SELECT exam_id, student_id, COUNT(*)
--   FROM attempts
--   WHERE student_id IS NOT NULL
--     AND status IN ('in_progress', 'pending_sync')
--   GROUP BY exam_id, student_id
--   HAVING COUNT(*) > 1;
-- Bila hasilnya tidak kosong, lakukan remediation manual dan JANGAN jalankan
-- migrasi. Lock di bawah menahan penulisan selama preflight+index agar tidak
-- ada duplikat baru yang masuk di antaranya; siapkan maintenance window.
LOCK TABLE attempts IN SHARE ROW EXCLUSIVE MODE;

DO $$
DECLARE
  duplicate_pairs BIGINT;
BEGIN
  SELECT COUNT(*) INTO duplicate_pairs
  FROM (
    SELECT a.exam_id, a.student_id
    FROM attempts a
    WHERE a.student_id IS NOT NULL
      AND a.status IN ('in_progress', 'pending_sync')
    GROUP BY a.exam_id, a.student_id
    HAVING COUNT(*) > 1
  ) AS duplicates;

  IF duplicate_pairs > 0 THEN
    RAISE EXCEPTION 'Preflight migrasi 0012 menemukan % pasangan exam+student dengan attempt in_progress/pending_sync duplikat. Lakukan remediation manual terhadap attempt duplikat, ulangi preflight sampai bersih, lalu jalankan ulang migrasi. Tidak ada attempt yang diubah otomatis.', duplicate_pairs;
  END IF;
END $$;

-- Hanya dicapai bila preflight bersih. Bila unique index gagal karena sebab
-- lain, seluruh transaksi migrasi rollback dan schema_migrations tidak dicatat.
CREATE UNIQUE INDEX IF NOT EXISTS idx_attempts_active_student_exam
  ON attempts (exam_id, student_id)
  WHERE student_id IS NOT NULL
    AND status IN ('in_progress', 'pending_sync');
