-- Idempotensi POST /exams. Primary key per tenant+key membuat reuse lintas
-- user pada tenant yang sama ditolak tanpa mengembalikan respons user lain.
-- RLS dan query handler sama-sama di-scope tenant+user+key (defense in depth).
CREATE TABLE IF NOT EXISTS exam_create_idempotency (
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  idempotency_key TEXT NOT NULL CHECK (char_length(idempotency_key) BETWEEN 1 AND 255),
  user_id UUID NOT NULL,
  request_hash BYTEA NOT NULL CHECK (octet_length(request_hash) = 32),
  -- Representasi respons TIDAK boleh memuat data.token. Token dibaca ulang
  -- dari exams dengan scope tenant saat replay, bukan dipersist di tabel ini.
  response_json JSONB NOT NULL,
  status_code INTEGER NOT NULL DEFAULT 201 CHECK (status_code BETWEEN 100 AND 599),
  exam_id UUID NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, idempotency_key),
  CONSTRAINT exam_create_idempotency_response_no_token CHECK (
    jsonb_typeof(response_json->'data') = 'object'
    AND NOT (response_json ? 'token')
    AND NOT ((response_json->'data') ? 'token')
  )
);

-- exam_id dan user_id sengaja tanpa FK: bukti key/hash tetap ada bila resource
-- atau actor dihapus, sehingga retry tidak silently membuat exam baru.
CREATE INDEX IF NOT EXISTS idx_exam_create_idempotency_exam
  ON exam_create_idempotency (exam_id);
CREATE INDEX IF NOT EXISTS idx_exam_create_idempotency_created_at
  ON exam_create_idempotency (created_at);

ALTER TABLE exam_create_idempotency ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_exam_create_idempotency ON exam_create_idempotency;
CREATE POLICY tenant_isolation_exam_create_idempotency ON exam_create_idempotency
  USING (
    tenant_id::text = current_setting('app.tenant_id', true)
    AND user_id::text = current_setting('app.user_id', true)
  )
  WITH CHECK (
    tenant_id::text = current_setting('app.tenant_id', true)
    AND user_id::text = current_setting('app.user_id', true)
  );

-- Handler hanya SELECT/INSERT; UPDATE diperlukan oleh PostgreSQL untuk FOR UPDATE.
-- DELETE dicabut dari role aplikasi. Cleanup retensi harus berjalan sebagai admin
-- terjadwal setelah batas retry klien ditetapkan; response_json tetap memuat
-- metadata ujian/exam_code sehingga retensi dan kontrol akses backup wajib direview.
REVOKE DELETE ON exam_create_idempotency FROM flowcbt_app;
GRANT SELECT, INSERT, UPDATE ON exam_create_idempotency TO flowcbt_app;
