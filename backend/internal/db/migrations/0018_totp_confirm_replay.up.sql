-- 0018: metadata replay untuk POST /auth/2fa/confirm.
-- Hanya HMAC key/request/setup yang disimpan. TIDAK ada plaintext backup code,
-- ciphertext response, access token, atau refresh token pada kolom baru ini.
ALTER TABLE users ADD COLUMN IF NOT EXISTS totp_confirm_key_hash TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS totp_confirm_request_hash TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS totp_confirm_secret_hash TEXT;

DO $$
BEGIN
  -- Fail closed pada partial migration/manual yang hanya mengisi sebagian metadata.
  IF EXISTS (
    SELECT 1 FROM users
    WHERE (totp_confirm_key_hash IS NULL) <> (totp_confirm_request_hash IS NULL)
       OR (totp_confirm_key_hash IS NULL) <> (totp_confirm_secret_hash IS NULL)
       OR (totp_confirm_key_hash IS NOT NULL AND (
            totp_confirm_key_hash !~ '^[0-9a-f]{64}$'
            OR totp_confirm_request_hash !~ '^[0-9a-f]{64}$'
            OR totp_confirm_secret_hash !~ '^[0-9a-f]{64}$'
       ))
  ) THEN
    RAISE EXCEPTION 'Preflight 0018 menemukan metadata replay 2FA yang tidak valid';
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname='users_totp_confirm_replay_metadata'
      AND conrelid='users'::regclass
  ) THEN
    ALTER TABLE users ADD CONSTRAINT users_totp_confirm_replay_metadata CHECK (
      (totp_confirm_key_hash IS NULL
       AND totp_confirm_request_hash IS NULL
       AND totp_confirm_secret_hash IS NULL)
      OR
      (totp_confirm_key_hash IS NOT NULL
       AND totp_confirm_request_hash IS NOT NULL
       AND totp_confirm_secret_hash IS NOT NULL
       AND totp_confirm_key_hash ~ '^[0-9a-f]{64}$'
       AND totp_confirm_request_hash ~ '^[0-9a-f]{64}$'
       AND totp_confirm_secret_hash ~ '^[0-9a-f]{64}$')
    );
  END IF;
END $$;
