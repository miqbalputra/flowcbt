-- 0009_push_settings: penyimpanan konfigurasi aplikasi global (VAPID keys Web Push).
-- push_subscriptions sudah dibuat di 0007.
CREATE TABLE IF NOT EXISTS app_settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
