package students

import (
	"strings"
	"testing"

	"flowcbt/backend/internal/db"
)

func TestGuestExamScopeMigrationIsAdditiveFailSafeAndEmbedded(t *testing.T) {
	migrations := db.EmbeddedMigrations()
	migration, ok := migrations["0017_guest_exam_scope.up.sql"]
	if !ok {
		t.Fatal("migration 0017 tidak ter-embed")
	}
	upper := strings.ToUpper(migration)
	for _, fragment := range []string{
		"ALTER TABLE STUDENTS ADD COLUMN IF NOT EXISTS GUEST_EXAM_ID UUID",
		"LOCK TABLE EXAM_PARTICIPANTS IN SHARE MODE",
		"PREFLIGHT 0017",
		"COUNT(DISTINCT EP.EXAM_ID)",
		"E.TENANT_ID=S.TENANT_ID",
		"STUDENTS_GUEST_EXAM_SCOPE",
		"DROP INDEX IF EXISTS IDX_STUDENTS_GUEST_IDEMPOTENCY_KEY_UNIQUE",
		"CREATE UNIQUE INDEX IF NOT EXISTS IDX_STUDENTS_GUEST_EXAM_KEY_UNIQUE",
		"ON STUDENTS (TENANT_ID, GUEST_EXAM_ID, GUEST_IDEMPOTENCY_KEY)",
	} {
		if !strings.Contains(upper, fragment) {
			t.Errorf("migration 0017 tidak memuat %s", fragment)
		}
	}
	for _, forbidden := range []string{"CREATE TABLE", "RESPONSE_JSON", "REFRESH_TOKEN", "ACCESS_TOKEN"} {
		if strings.Contains(upper, forbidden) {
			t.Errorf("migration 0017 memuat objek/token terlarang %s", forbidden)
		}
	}
	// Harness/preflight 0015 tetap utuh; 0017 adalah follow-up additive bukan
	// penulisan ulang migrasi yang mungkin sudah dipakai environment lain.
	if previous := migrations["0015_guest_idempotency.up.sql"]; !strings.Contains(strings.ToUpper(previous), "PREFLIGHT 0015") || !strings.Contains(strings.ToUpper(previous), "IDX_STUDENTS_GUEST_IDEMPOTENCY_KEY_UNIQUE") {
		t.Fatal("migration 0015/preflight harness tidak boleh dihapus atau dilemahkan")
	}
}
