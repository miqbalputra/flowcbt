-- 0008_exam_recurrence: jadwal ujian berulang (recurring window).
-- recurrence 'none' = sekali jalan (default). 'daily'/'weekly' = worker
-- menggeser jendela open_at/close_at ke slot berikutnya setelah close_at
-- lewat, sampai recurrence_until (NULL = tanpa batas). Token, peserta,
-- kartu, dan attempt tetap mengacu pada ujian yang sama.
ALTER TABLE exams ADD COLUMN IF NOT EXISTS recurrence TEXT NOT NULL DEFAULT 'none'
  CHECK (recurrence IN ('none','daily','weekly'));
ALTER TABLE exams ADD COLUMN IF NOT EXISTS recurrence_until TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_exams_recurrence ON exams (recurrence, close_at)
  WHERE recurrence <> 'none' AND status = 'published';
