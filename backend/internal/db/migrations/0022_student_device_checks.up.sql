-- APK Android FlowCBT: laporan kesiapan perangkat peserta (tanpa PII/koordinat).
CREATE TABLE IF NOT EXISTS student_device_checks (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  student_id UUID NOT NULL REFERENCES students(id) ON DELETE CASCADE,
  usage_access BOOLEAN NOT NULL,
  dnd_access BOOLEAN NOT NULL,
  location_permission BOOLEAN NOT NULL,
  gps_enabled BOOLEAN NOT NULL,
  bluetooth_enabled BOOLEAN NOT NULL DEFAULT false,
  auto_rotate_enabled BOOLEAN NOT NULL DEFAULT false,
  silent_or_vibrate BOOLEAN NOT NULL DEFAULT false,
  root_detected BOOLEAN NOT NULL,
  mock_location BOOLEAN NOT NULL DEFAULT false,
  ready BOOLEAN NOT NULL,
  app_version TEXT NOT NULL DEFAULT '' CHECK (char_length(app_version) <= 64),
  checked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_student_device_checks_latest
  ON student_device_checks (tenant_id, student_id, checked_at DESC);

ALTER TABLE student_device_checks ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_student_device_checks ON student_device_checks;
CREATE POLICY tenant_isolation_student_device_checks ON student_device_checks
  USING (tenant_id::text = current_setting('app.tenant_id', true))
  WITH CHECK (tenant_id::text = current_setting('app.tenant_id', true));
