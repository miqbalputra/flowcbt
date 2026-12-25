package db

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// validateManagedMigrationFiles menolak set kosong dan file yang tidak mempunyai
// token SQL sebelum advisory lock, containment, DDL, atau credential hook.
func validateManagedMigrationFiles(files map[string]string) error {
	if len(files) == 0 {
		return errors.New("set file migrasi kosong; managed migration dihentikan secara fail-safe")
	}
	for _, name := range sortedMigrationNames(files) {
		if !utf8.ValidString(name) || strings.ContainsRune(name, '\x00') || strings.TrimSpace(name) == "" {
			return fmt.Errorf("nama file migrasi kosong/tidak valid: %q", name)
		}
		sql := files[name]
		if !utf8.ValidString(sql) || strings.ContainsRune(sql, '\x00') {
			return fmt.Errorf("migrasi %s mengandung encoding/NUL tidak valid", name)
		}
		executable, err := migrationSQLHasExecutableToken(sql)
		if err != nil {
			return fmt.Errorf("migrasi %s: %w", name, err)
		}
		if !executable {
			return fmt.Errorf("migrasi %s hanya berisi whitespace/comment/semicolon; konten blank ditolak sebelum containment", name)
		}
	}
	return nil
}

// migrationSQLHasExecutableToken hanya perlu mengenali prefix yang tidak
// mengeksekusi apa pun. Begitu token SQL lain ditemukan, fungsi berhenti true;
// string/dollar-quote karena itu tidak pernah disalahartikan sebagai comment.
func migrationSQLHasExecutableToken(sql string) (bool, error) {
	for i := 0; i < len(sql); {
		r, size := utf8.DecodeRuneInString(sql[i:])
		if unicode.IsSpace(r) || r == ';' {
			i += size
			continue
		}
		if r == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			i += 2
			for i < len(sql) && sql[i] != '\n' && sql[i] != '\r' {
				i++
			}
			continue
		}
		if r == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			i += 2
			depth := 1
			for i < len(sql) && depth > 0 {
				switch {
				case i+1 < len(sql) && sql[i] == '/' && sql[i+1] == '*':
					depth++
					i += 2
				case i+1 < len(sql) && sql[i] == '*' && sql[i+1] == '/':
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth != 0 {
				return false, errors.New("block comment tidak ditutup")
			}
			continue
		}
		return true, nil
	}
	return false, nil
}
