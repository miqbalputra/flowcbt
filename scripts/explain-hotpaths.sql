-- EF-05: template EXPLAIN untuk query panas. Jalankan di staging setelah
-- mengisi :exam_id dan data acuan; jangan jalankan ANALYZE di produksi.
\set exam_id '00000000-0000-0000-0000-000000000000'

-- 1. Daftar ujian live (published dalam jendela)
EXPLAIN (ANALYZE, BUFFERS)
SELECT e.id, e.name, GREATEST(0, CEIL(EXTRACT(EPOCH FROM (e.close_at - now()))))::bigint
FROM exams e
WHERE e.status = 'published' AND now() >= e.open_at AND now() <= e.close_at
ORDER BY e.close_at, e.name;

-- 2. Aktivitas terakhir & hitungan per attempt (live detail)
EXPLAIN (ANALYZE, BUFFERS)
SELECT a.id, a.student_id,
  (SELECT MAX(ev.server_ts) FROM attempt_events ev WHERE ev.attempt_id = a.id) AS last_activity,
  (SELECT COUNT(1) FROM attempt_answers aa WHERE aa.attempt_id = a.id) AS answered,
  (SELECT COUNT(1) FROM attempt_violations vv WHERE vv.attempt_id = a.id AND NOT vv.cancelled) AS violations
FROM attempts a
WHERE a.exam_id = :'exam_id'::uuid;

-- 3. Daftar siswa keyset halaman dalam (hilangkan OFFSET)
EXPLAIN (ANALYZE, BUFFERS)
SELECT s.id, s.name, s.nis
FROM students s
WHERE s.merged_into_id IS NULL AND s.is_guest = false
  AND (s.name, s.id) > ('Nama Siswa 500', '00000000-0000-0000-0000-000000000000'::uuid)
ORDER BY s.name, s.id
LIMIT 26;

-- 4. Riwayat kelas terbuka
EXPLAIN (ANALYZE, BUFFERS)
SELECT 1 FROM student_class_history
WHERE tenant_id = current_setting('app.tenant_id', true)::uuid
  AND student_id = '00000000-0000-0000-0000-000000000000'::uuid
  AND to_date IS NULL;

-- 5. Audit log terbaru per tenant
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, action, created_at FROM audit_logs
ORDER BY created_at DESC, id DESC LIMIT 50;
