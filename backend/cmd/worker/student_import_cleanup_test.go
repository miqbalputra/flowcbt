package main

import (
	"os"
	"strings"
	"testing"
)

func TestStudentImportCleanupRegisteredWithAdmin(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, wanted := range []string{
		`safeRun(ctx, a, "student-import-idempotency", cleanupStudentImportIdempotency)`,
		`students.CleanupExpiredStudentImportIdempotency(ctx, a.DB.Admin, time.Now().UTC())`,
	} {
		if !strings.Contains(text, wanted) {
			t.Errorf("worker cleanup Admin belum terdaftar: %s", wanted)
		}
	}
}
