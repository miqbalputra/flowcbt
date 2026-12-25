-- FAIL SAFE: attempt aktif wajib mempunyai deadline server. Tidak ada backfill
-- dari started_at/client_ts/now. BACKUP/STAGING: jalankan preflight dan review
-- rows berikut sebelum migrasi; siapkan maintenance window karena tabel dikunci.
--   SELECT id, exam_id, student_id, status, started_at
--   FROM attempts
--   WHERE status IN ('in_progress', 'pending_sync') AND deadline_at IS NULL;
LOCK TABLE attempts IN SHARE ROW EXCLUSIVE MODE;

DO $$
DECLARE
  missing_deadlines BIGINT;
BEGIN
  SELECT COUNT(*) INTO missing_deadlines
  FROM attempts
  WHERE status IN ('in_progress', 'pending_sync') AND deadline_at IS NULL;

  IF missing_deadlines > 0 THEN
    RAISE EXCEPTION 'Preflight migrasi 0014 menemukan % attempt aktif tanpa deadline_at. Lakukan remediation manual untuk setiap row (tetapkan deadline yang dapat diaudit atau finalisasi melalui prosedur staf), ulangi preflight sampai bersih, lalu jalankan ulang migrasi. Tidak ada deadline yang di-backfill atau diubah otomatis.', missing_deadlines;
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname = 'attempts_active_deadline_required'
      AND conrelid = 'attempts'::regclass
  ) THEN
    ALTER TABLE attempts
      ADD CONSTRAINT attempts_active_deadline_required
      CHECK (status NOT IN ('in_progress', 'pending_sync') OR deadline_at IS NOT NULL);
  END IF;
END $$;
