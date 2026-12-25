-- Lookup otorisasi objek media berdasarkan tenant + path.
-- Non-unik dan IF NOT EXISTS agar data legacy/duplikat serta migrasi ulang tetap aman.
-- Sengaja tanpa FORCE ROW LEVEL SECURITY: kebijakan RLS existing tidak diubah.
CREATE INDEX IF NOT EXISTS idx_media_tenant_path
  ON media (tenant_id, path)
  WHERE path <> '';
