package db

import (
	"strings"
	"testing"
)

func TestMediaPathMigrationIsBackwardCompatible(t *testing.T) {
	const name = "0010_media_path_index.up.sql"
	sql, ok := EmbeddedMigrations()[name]
	if !ok {
		t.Fatalf("migrasi %s tidak ter-embed", name)
	}
	statementLines := []string{}
	for _, line := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statementLines = append(statementLines, line)
		}
	}
	statementSQL := strings.Join(statementLines, "\n")
	upper := strings.ToUpper(statementSQL)
	for _, wanted := range []string{"CREATE INDEX IF NOT EXISTS IDX_MEDIA_TENANT_PATH", "ON MEDIA (TENANT_ID, PATH)", "WHERE PATH <> ''"} {
		if !strings.Contains(upper, wanted) {
			t.Errorf("migrasi tidak memuat %q: %s", wanted, sql)
		}
	}
	for _, forbidden := range []string{"FORCE ROW LEVEL SECURITY", "CREATE UNIQUE INDEX", "DROP INDEX", "ALTER TABLE"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migrasi berpotensi memutus kompatibilitas (%s): %s", forbidden, sql)
		}
	}
}
