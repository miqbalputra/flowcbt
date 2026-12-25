package db

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// appRoleEffectiveACLSQL mengaudit hak efektif pada seluruh user schema.
// Allowlist selalu schema-qualified dan hanya memberi pengecualian pada public.
var appRoleEffectiveACLSQL = buildAppRoleEffectiveACLSQL()

func aclSQLLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'::text"
}

func aclSQLTriples(triples [][3]string) string {
	values := make([]string, 0, len(triples))
	for _, triple := range triples {
		values = append(values, "("+aclSQLLiteral(triple[0])+", "+aclSQLLiteral(triple[1])+", "+aclSQLLiteral(triple[2])+")")
	}
	return strings.Join(values, ", ")
}

func aclSQLPairs(pairs [][2]string) string {
	values := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		values = append(values, "("+aclSQLLiteral(pair[0])+", "+aclSQLLiteral(pair[1])+")")
	}
	return strings.Join(values, ", ")
}

func buildAppRoleEffectiveACLSQL() string {
	names := make([]string, 0, len(appTablePrivileges))
	for name := range appTablePrivileges {
		names = append(names, name)
	}
	sort.Strings(names)
	triples := make([][3]string, 0)
	for _, name := range names {
		for _, privilege := range strings.Split(appTablePrivileges[name], ",") {
			privilege = strings.TrimSpace(privilege)
			if privilege != "" {
				triples = append(triples, [3]string{"public", name, privilege})
			}
		}
	}
	sequenceTables := append([]string(nil), appSequenceTables...)
	sort.Strings(sequenceTables)
	sequencePairs := make([][2]string, 0, len(sequenceTables))
	for _, name := range sequenceTables {
		sequencePairs = append(sequencePairs, [2]string{"public", name})
	}

	// Predicate user schema mengecualikan katalog/sistem/temp/toast, tetapi
	// mencakup public, $user, dan seluruh schema buatan pengguna lainnya.
	return fmt.Sprintf(`WITH
allowed_tables(schema_name, relation_name, privilege) AS (
  VALUES %s
),
table_privileges(privilege) AS (
  VALUES ('SELECT'::text), ('INSERT'::text), ('UPDATE'::text), ('DELETE'::text),
         ('TRUNCATE'::text), ('REFERENCES'::text), ('TRIGGER'::text)
),
column_privileges(privilege) AS (
  VALUES ('SELECT'::text), ('INSERT'::text), ('UPDATE'::text), ('REFERENCES'::text)
),
allowed_sequence_tables(schema_name, table_name) AS (
  VALUES %s
),
allowed_sequences(sequence_oid, privilege) AS (
  SELECT DISTINCT seq.oid, p.privilege
  FROM pg_class seq
  JOIN pg_namespace seqns ON seqns.oid = seq.relnamespace AND seqns.nspname = 'public'
  JOIN pg_depend d ON d.classid = 'pg_class'::regclass
                  AND d.objid = seq.oid
                  AND d.refclassid = 'pg_class'::regclass
                  AND d.deptype IN ('a', 'i')
  JOIN pg_class tbl ON tbl.oid = d.refobjid AND tbl.relkind IN ('r', 'p')
  JOIN pg_namespace tblns ON tblns.oid = tbl.relnamespace AND tblns.nspname = 'public'
  JOIN pg_attribute attr ON attr.attrelid = tbl.oid
                        AND attr.attnum = d.refobjsubid
                        AND attr.attname = 'id'
  JOIN allowed_sequence_tables ast ON ast.schema_name = 'public'
                                      AND ast.table_name = tbl.relname::text
  CROSS JOIN (VALUES ('USAGE'::text), ('SELECT'::text)) AS p(privilege)
  WHERE seq.relkind = 'S'
),
violations(relation_name, privilege) AS (
  SELECT n.nspname::text || '.' || c.relname::text, p.privilege
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  CROSS JOIN table_privileges p
  WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
    AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
    AND (c.relkind IN ('r', 'p') OR p.privilege <> 'TRUNCATE')
    AND has_table_privilege($1::name, c.oid, p.privilege)
    AND NOT EXISTS (
      SELECT 1 FROM allowed_tables a
      WHERE a.schema_name = n.nspname::text
        AND a.relation_name = c.relname::text AND a.privilege = p.privilege
    )
  UNION ALL
  SELECT n.nspname::text || '.' || c.relname::text, p.privilege || ':COLUMN'
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  CROSS JOIN column_privileges p
  WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
    AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
    AND has_any_column_privilege($1::name, c.oid, p.privilege)
    AND NOT has_table_privilege($1::name, c.oid, p.privilege)
    AND NOT EXISTS (
      SELECT 1 FROM allowed_tables a
      WHERE a.schema_name = n.nspname::text
        AND a.relation_name = c.relname::text AND a.privilege = p.privilege
    )
  UNION ALL
  SELECT n.nspname::text || '.' || seq.relname::text, p.privilege
  FROM pg_class seq
  JOIN pg_namespace n ON n.oid = seq.relnamespace
  CROSS JOIN (VALUES ('USAGE'::text), ('SELECT'::text), ('UPDATE'::text)) AS p(privilege)
  WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
    AND seq.relkind = 'S'
    AND has_sequence_privilege($1::name, seq.oid, p.privilege)
    AND NOT EXISTS (
      SELECT 1 FROM allowed_sequences a
      WHERE a.sequence_oid = seq.oid AND a.privilege = p.privilege
    )
  UNION ALL
  SELECT 'schema ' || n.nspname::text, 'USAGE'
  FROM pg_namespace n
  WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
    AND n.nspname <> 'public'
    AND has_schema_privilege($1::name, n.oid, 'USAGE')
  UNION ALL
  SELECT 'schema ' || n.nspname::text, 'CREATE'
  FROM pg_namespace n
  WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
    AND has_schema_privilege($1::name, n.oid, 'CREATE')
  UNION ALL
  SELECT 'database ' || current_database()::text, 'CREATE'
  WHERE has_database_privilege($1::name, current_database(), 'CREATE')
)
SELECT COALESCE(string_agg(relation_name || ':' || privilege, ', ' ORDER BY relation_name, privilege), '')::text
FROM (SELECT DISTINCT relation_name, privilege FROM violations) AS unique_violations`, aclSQLTriples(triples), aclSQLPairs(sequencePairs))
}

func verifyAppRoleEffectiveACLs(ctx context.Context, conn roleRowQuerier, role string) error {
	var violations string
	if err := conn.QueryRow(ctx, appRoleEffectiveACLSQL, role).Scan(&violations); err != nil {
		return fmt.Errorf("audit effective/PUBLIC ACL app role: %w", err)
	}
	if strings.TrimSpace(violations) != "" {
		return fmt.Errorf("app role %q mempunyai effective/PUBLIC ACL di luar allowlist: %s; cabut hak ekstra pada role/PUBLIC atau seluruh parent membership secara manual", role, violations)
	}
	return nil
}
