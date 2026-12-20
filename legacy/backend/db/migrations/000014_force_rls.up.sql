-- 000014: FORCE ROW LEVEL SECURITY pada semua tabel tenant (termasuk partisi).
-- RLS sudah aktif (000009) dan policy sudah tercascade ke partisi (PG16), tetapi
-- tanpa FORCE, pemilik tabel (owner) masih bisa melewati RLS. FORCE menutup itu
-- (role BYPASSRLS seperti flowcbt_system tidak terpengaruh).
DO $$
DECLARE
    c record;
BEGIN
    FOR c IN
        SELECT n.nspname AS schema, cl.relname AS name
        FROM pg_class cl
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        WHERE cl.relkind IN ('r','p')              -- tabel biasa & partitioned
          AND n.nspname = 'public'
          AND EXISTS (                               -- hanya tabel ber-kolom tenant_id
              SELECT 1 FROM pg_attribute a
              WHERE a.attrelid = cl.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped)
    LOOP
        EXECUTE format('ALTER TABLE %I.%I FORCE ROW LEVEL SECURITY', c.schema, c.name);
    END LOOP;
END $$;
