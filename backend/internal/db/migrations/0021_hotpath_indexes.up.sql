-- EF-05: index hotpath berdasarkan bentuk query nyata (laporan live, sync,
-- riwayat kelas, jendela ujian published). Semua parsial/komposit agar tidak
-- membebani tabel untuk baris yang tidak dipakai query.
CREATE INDEX IF NOT EXISTS idx_attempt_events_attempt_server_ts
  ON attempt_events (attempt_id, server_ts DESC);

CREATE INDEX IF NOT EXISTS idx_attempt_violations_active_attempt
  ON attempt_violations (attempt_id)
  WHERE NOT cancelled;

CREATE INDEX IF NOT EXISTS idx_exams_published_window
  ON exams (tenant_id, open_at, close_at)
  WHERE status = 'published';

CREATE INDEX IF NOT EXISTS idx_student_class_history_open
  ON student_class_history (tenant_id, student_id)
  WHERE to_date IS NULL;
