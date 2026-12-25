-- Replay POST /students/import/commit di-scope tenant+user+key.
-- Credentials pada respons HANYA disimpan sebagai AES-GCM ciphertext. Tabel ini
-- sengaja tidak mempunyai kolom JSON/plaintext untuk response atau password.
-- request_hash adalah SHA-256 payload; AAD cipher juga mengikat tenant+user+key+hash.
CREATE TABLE student_import_idempotency (
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id UUID NOT NULL,
  idempotency_key TEXT NOT NULL CHECK (
    char_length(idempotency_key) BETWEEN 1 AND 255
    AND idempotency_key !~ '[[:cntrl:]]'
  ),
  request_hash BYTEA NOT NULL CHECK (octet_length(request_hash) = 32),
  status TEXT NOT NULL DEFAULT 'processing' CHECK (status IN ('processing', 'complete', 'expired')),
  response_ciphertext BYTEA,
  response_nonce BYTEA,
  key_id TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  completed_at TIMESTAMPTZ,
  expires_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id, user_id, idempotency_key),
  CONSTRAINT student_import_idempotency_response_state CHECK (
    (
      status = 'processing'
      AND response_ciphertext IS NULL
      AND response_nonce IS NULL
      AND key_id IS NULL
      AND completed_at IS NULL
    )
    OR (
      status = 'complete'
      AND response_ciphertext IS NOT NULL
      AND octet_length(response_ciphertext) > 16
      AND response_nonce IS NOT NULL
      AND octet_length(response_nonce) = 12
      AND key_id ~ '^[0-9a-f]{64}$'
      AND completed_at IS NOT NULL
    )
    OR (
      status = 'expired'
      AND response_ciphertext IS NULL
      AND response_nonce IS NULL
      AND key_id IS NULL
    )
  ),
  CONSTRAINT student_import_idempotency_expiry CHECK (expires_at > created_at)
);

-- user_id sengaja tanpa FK: hash/tombstone tetap fail closed bila actor dihapus.
-- Retensi: ciphertext untuk replay hanya 24 jam, lalu status expired tanpa
-- ciphertext (tombstone hash) selama 7 hari, kemudian baris dihapus. Setelah
-- tombstone dihapus server tidak lagi mengenali key lama dan tidak dapat menjamin
-- penolakannya; import baru wajib memakai UUID baru. Cleanup Admin batch memakai
-- expires_at dan SKIP LOCKED. CHECK expires_at>created_at tidak boleh dilonggarkan.
CREATE INDEX idx_student_import_idempotency_cleanup
  ON student_import_idempotency (status, expires_at);

ALTER TABLE student_import_idempotency ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_user_isolation_student_import_idempotency
  ON student_import_idempotency
  USING (
    tenant_id::text = current_setting('app.tenant_id', true)
    AND user_id::text = current_setting('app.user_id', true)
  )
  WITH CHECK (
    tenant_id::text = current_setting('app.tenant_id', true)
    AND user_id::text = current_setting('app.user_id', true)
  );

-- Hak aplikasi di-grant terpusat oleh role_bootstrap: SELECT, INSERT, UPDATE saja.
-- DELETE dan cleanup retensi hanya memakai pool Admin; jangan tambahkan GRANT/REVOKE
-- role langsung di migration agar containment dan verifikasi tetap satu jalur.
