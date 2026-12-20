-- rollback 000014: lepaskan FORCE (RLS tetap aktif seperti sebelum 000014)
DO $$
DECLARE
    c record;
BEGIN
    FOR c IN
        SELECT n.nspname AS schema, cl.relname AS name
        FROM pg_class cl
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        WHERE cl.relkind IN ('r','p')
          AND n.nspname = 'public'
          AND EXISTS (
              SELECT 1 FROM pg_attribute a
              WHERE a.attrelid = cl.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped)
    LOOP
        EXECUTE format('ALTER TABLE %I.%I NO FORCE ROW LEVEL SECURITY', c.schema, c.name);
    END LOOP;
END $$;
