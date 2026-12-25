-- Idempotensi attempt_events harus membandingkan seluruh payload klien dan seq,
-- bukan hanya type. Hash canonical SHA-256 diisi aplikasi untuk event baru.
-- NULL dipertahankan untuk baris legacy agar migrasi aditif/tanpa rewrite data;
-- handler memakai perbandingan legacy yang konservatif untuk baris tersebut.
ALTER TABLE attempt_events
  ADD COLUMN IF NOT EXISTS client_hash BYTEA;

COMMENT ON COLUMN attempt_events.client_hash IS
  'SHA-256 canonical client event (type, payload, client_ts, elapsed, seq); NULL = legacy sebelum 0013';

DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conname = 'attempt_events_client_hash_length'
      AND conrelid = 'attempt_events'::regclass
  ) THEN
    ALTER TABLE attempt_events
      ADD CONSTRAINT attempt_events_client_hash_length
      CHECK (client_hash IS NULL OR octet_length(client_hash) = 32) NOT VALID;
  END IF;
END $$;
