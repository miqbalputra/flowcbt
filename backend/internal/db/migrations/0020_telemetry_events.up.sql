-- EF-07: telemetri produk/performa tanpa PII. Tenant-scoped via RLS.
CREATE TABLE IF NOT EXISTS telemetry_events (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  actor_kind TEXT NOT NULL CHECK (actor_kind IN ('staff', 'student')),
  pseudonymous_id TEXT NOT NULL CHECK (pseudonymous_id ~ '^[0-9a-f]{32}$'),
  event TEXT NOT NULL CHECK (event ~ '^[a-z][a-z0-9_.]{2,63}$'),
  outcome TEXT NOT NULL DEFAULT 'ok' CHECK (outcome IN ('ok', 'error', 'cancelled')),
  error_code TEXT NOT NULL DEFAULT '' CHECK (char_length(error_code) <= 64),
  duration_ms INTEGER CHECK (duration_ms IS NULL OR (duration_ms >= 0 AND duration_ms <= 86400000)),
  device_class TEXT NOT NULL DEFAULT 'unknown' CHECK (device_class IN ('mobile', 'tablet', 'desktop', 'unknown')),
  props JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (pg_column_size(props) <= 2048),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_telemetry_events_tenant_time
  ON telemetry_events (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_telemetry_events_tenant_event
  ON telemetry_events (tenant_id, event, created_at DESC);

ALTER TABLE telemetry_events ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_telemetry_events ON telemetry_events;
CREATE POLICY tenant_isolation_telemetry_events ON telemetry_events
  USING (tenant_id::text = current_setting('app.tenant_id', true))
  WITH CHECK (tenant_id::text = current_setting('app.tenant_id', true));
