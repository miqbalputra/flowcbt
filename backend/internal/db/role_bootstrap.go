package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// ApplicationRoleName tetap flowcbt_app karena migrasi yang sudah ter-publish,
	// termasuk 0011, memakai nama tersebut secara eksplisit.
	ApplicationRoleName           = "flowcbt_app"
	minimumBootstrapPasswordBytes = 14
)

type appBootstrapConfig struct {
	admin    postgresDSNIdentity
	app      postgresDSNIdentity
	role     string
	password string
}

func parseAppBootstrapConfig(adminURL, appURL string) (appBootstrapConfig, error) {
	var out appBootstrapConfig
	admin, err := parsePostgresDSNIdentity(adminURL)
	if err != nil {
		return out, fmt.Errorf("parse admin DSN untuk bootstrap: %w", err)
	}
	app, err := parsePostgresDSNIdentity(appURL)
	if err != nil {
		return out, fmt.Errorf("parse app DSN untuk bootstrap: %w", err)
	}
	if err := validateDistinctAppIdentities(admin, app); err != nil {
		return out, fmt.Errorf("bootstrap admin-only: %w", err)
	}
	if app.user != ApplicationRoleName {
		return out, fmt.Errorf("bootstrap migrasi FlowCBT memerlukan app role %q; DSN memakai %q", ApplicationRoleName, app.user)
	}
	if err := validateBootstrapPassword(app.password); err != nil {
		return out, fmt.Errorf("secret app role harus berasal dari DATABASE_APP_URL environment/secret manager: %w", err)
	}
	out = appBootstrapConfig{admin: admin, app: app, role: app.user, password: app.password}
	return out, nil
}

func validateBootstrapPassword(password string) error {
	if password == "" || strings.TrimSpace(password) == "" {
		return errors.New("password kosong")
	}
	if !utf8.ValidString(password) || password != strings.TrimSpace(password) || strings.ContainsRune(password, '\x00') {
		return errors.New("password mengandung encoding/whitespace tepi/NUL yang tidak valid")
	}
	switch password {
	case "app_user_dev", "flowcbt_dev", "Admin#12345", "dev-secret-change-me-in-production":
		return errors.New("password default publik tidak boleh dipakai")
	}
	if len([]byte(password)) < minimumBootstrapPasswordBytes {
		return fmt.Errorf("password terlalu pendek; minimal %d byte", minimumBootstrapPasswordBytes)
	}
	first := []rune(password)[0]
	repeated := true
	for _, r := range password {
		if r != first {
			repeated = false
			break
		}
	}
	if repeated {
		return errors.New("password tidak boleh terdiri dari satu karakter berulang")
	}
	return nil
}

const bootstrapAdminVerificationSQL = `
SELECT current_user, session_user, r.rolsuper, r.rolcreaterole
FROM pg_roles r
WHERE r.rolname = current_user`

func validateBootstrapAdmin(expected, current, session string, superuser, createRole bool) error {
	if current != expected || session != expected {
		return fmt.Errorf("bootstrap harus memakai admin DSN secara langsung: expected %q, current_user %q, session_user %q", expected, current, session)
	}
	if !superuser && !createRole {
		return errors.New("bootstrap admin-only memerlukan role admin dengan SUPERUSER atau CREATEROLE")
	}
	return nil
}

type bootstrapAdminPrivileges struct {
	superuser  bool
	createRole bool
}

func queryBootstrapAdmin(ctx context.Context, conn migrationConn, expected string) (bootstrapAdminPrivileges, error) {
	var flags bootstrapAdminPrivileges
	var current, session string
	if err := conn.QueryRow(ctx, bootstrapAdminVerificationSQL).Scan(&current, &session, &flags.superuser, &flags.createRole); err != nil {
		return flags, fmt.Errorf("verifikasi admin bootstrap: %w", err)
	}
	if err := validateBootstrapAdmin(expected, current, session, flags.superuser, flags.createRole); err != nil {
		return flags, err
	}
	return flags, nil
}

func verifyBootstrapAdmin(ctx context.Context, conn migrationConn, expected string) error {
	_, err := queryBootstrapAdmin(ctx, conn, expected)
	return err
}

// PostgreSQL 16 menyimpan ADMIN OPTION per membership edge. pg_has_role pada
// 16.9 tidak menerima privilege string "ADMIN"/"ADMIN OPTION", sehingga
// preflight membaca flag katalog tersebut secara langsung.
const bootstrapAdminOptionSQL = `
SELECT COALESCE(bool_or(m.admin_option), false)
FROM pg_auth_members m
JOIN pg_roles app ON app.oid = m.roleid
JOIN pg_roles admin ON admin.oid = m.member
WHERE app.rolname = $1::name AND admin.rolname = current_user`

func hasBootstrapAdminOption(ctx context.Context, conn migrationConn, role string) (bool, error) {
	var allowed bool
	if err := conn.QueryRow(ctx, bootstrapAdminOptionSQL, role).Scan(&allowed); err != nil {
		return false, fmt.Errorf("verifikasi ADMIN OPTION app role: %w", err)
	}
	return allowed, nil
}

func bootstrapGrantAdminOptionSQL(cfg appBootstrapConfig) string {
	return fmt.Sprintf(`GRANT %s TO %s WITH ADMIN TRUE, INHERIT FALSE, SET FALSE`,
		quotePostgresIdentifier(cfg.role), quotePostgresIdentifier(cfg.admin.user))
}

func requireBootstrapAdminOption(ctx context.Context, conn migrationConn, cfg appBootstrapConfig, admin bootstrapAdminPrivileges) error {
	if admin.superuser {
		return nil
	}
	if !admin.createRole {
		return errors.New("admin non-superuser memerlukan CREATEROLE dan ADMIN OPTION pada app role")
	}
	allowed, err := hasBootstrapAdminOption(ctx, conn, cfg.role)
	if err != nil {
		return err
	}
	if allowed {
		return nil
	}
	return fmt.Errorf("admin %q mempunyai CREATEROLE tetapi tidak mempunyai ADMIN OPTION pada app role %q; sebelum migrasi minta administrator menjalankan %s",
		cfg.admin.user, cfg.role, bootstrapGrantAdminOptionSQL(cfg))
}

func ensureFreshBootstrapAdminOption(ctx context.Context, conn migrationConn, cfg appBootstrapConfig, admin bootstrapAdminPrivileges) error {
	if admin.superuser {
		return nil
	}
	allowed, err := hasBootstrapAdminOption(ctx, conn, cfg.role)
	if err != nil {
		return err
	}
	if allowed {
		return nil
	}
	// Creator PG16 seharusnya otomatis mendapat ADMIN OPTION. Fallback ini
	// hanya untuk implementasi yang tidak memberikannya secara otomatis.
	if _, err := conn.Exec(ctx, bootstrapGrantAdminOptionSQL(cfg)); err != nil {
		return fmt.Errorf("fresh creator tidak mendapat ADMIN OPTION otomatis dan GRANT eksplisit gagal; minta administrator menjalankan %s: %w", bootstrapGrantAdminOptionSQL(cfg), err)
	}
	allowed, err = hasBootstrapAdminOption(ctx, conn, cfg.role)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("fresh creator masih tanpa ADMIN OPTION setelah GRANT; minta administrator menjalankan %s", bootstrapGrantAdminOptionSQL(cfg))
	}
	return nil
}

func manualExistingRoleError(role string, err error) error {
	return fmt.Errorf("app role existing %q tidak aman: %w; ALTER atribut/containment tidak dilakukan otomatis. Minta administrator memperbaiki manual menjadi NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS, mencabut seluruh parent membership (membership berbahaya pun tidak diizinkan) dan ownership database/seluruh user schema/relasi, lalu menjalankan ulang migrasi", role, err)
}

// bootstrapAppRole membuat role baru tanpa login/password. Existing role harus
// lolos preflight ADMIN OPTION dan safety sebelum containment/DDL. Role yang
// berbahaya menghasilkan instruksi manual dan tidak pernah diturunkan diam-diam.
func bootstrapAppRole(ctx context.Context, conn migrationConn, cfg appBootstrapConfig) error {
	if cfg.role == cfg.admin.user {
		return errors.New("containment app role tidak boleh menargetkan admin DSN")
	}
	admin, err := queryBootstrapAdmin(ctx, conn, cfg.admin.user)
	if err != nil {
		return err
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, cfg.role).Scan(&exists); err != nil {
		return fmt.Errorf("cek app role bootstrap: %w", err)
	}
	if exists {
		if err := requireBootstrapAdminOption(ctx, conn, cfg, admin); err != nil {
			return err
		}
		if err := verifyNamedAppRole(ctx, conn, cfg.role); err != nil {
			return manualExistingRoleError(cfg.role, err)
		}
		return containExistingAppRole(ctx, conn, cfg)
	}

	statement := fmt.Sprintf(`CREATE ROLE %s WITH NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`, quotePostgresIdentifier(cfg.role))
	if _, err := conn.Exec(ctx, statement); err != nil {
		return fmt.Errorf("buat app role tanpa login: %w", err)
	}
	if err := ensureFreshBootstrapAdminOption(ctx, conn, cfg, admin); err != nil {
		return err
	}
	if err := verifyNamedAppRole(ctx, conn, cfg.role); err != nil {
		return fmt.Errorf("verifikasi app role baru: %w", err)
	}
	return prepareAppRoleForDDL(ctx, conn, cfg, false)
}

// prepareAppRoleForDDL menyelesaikan containment sebelum CREATE schema_migrations
// atau file migrasi. Audit efektif/PUBLIC dilakukan SEBELUM reset hak langsung;
// hak berbahaya tidak boleh disembunyikan oleh REVOKE otomatis lalu dianggap aman.
// Grant PUBLIC tidak pernah dicabut helper ini dan memerlukan remediasi manual.
func prepareAppRoleForDDL(ctx context.Context, conn migrationConn, cfg appBootstrapConfig, resetDirect bool) error {
	if err := terminateOldAppBackends(ctx, conn, cfg.role); err != nil {
		return err
	}
	if err := verifyAppRoleGrants(ctx, conn, cfg.role); err != nil {
		return fmt.Errorf("preflight effective ACL app sebelum DDL gagal; role tetap NOLOGIN, tidak ada schema_migrations/file migrasi yang dijalankan, dan grant PUBLIC tidak diubah otomatis. Cabut hak di luar allowlist secara manual lalu ulangi maintenance: %w", err)
	}
	if resetDirect {
		if err := resetAppRolePrivileges(ctx, conn, cfg.role); err != nil {
			return fmt.Errorf("reset hak langsung setelah preflight ACL lulus: %w", err)
		}
	}
	if err := verifyNamedAppRole(ctx, conn, cfg.role); err != nil {
		return fmt.Errorf("verifikasi role/membership setelah containment/preflight: %w", err)
	}
	return nil
}

// containExistingAppRole hanya mengubah LOGIN; atribut aman yang sudah
// diverifikasi tidak diulang karena CREATEROLE tidak boleh mengubah beberapa
// atribut tersebut. Terminasi backend, audit ACL, reset yang sudah terbukti aman,
// dan verifikasi membership wajib selesai sebelum DDL.
func containExistingAppRole(ctx context.Context, conn migrationConn, cfg appBootstrapConfig) error {
	if cfg.role == cfg.admin.user {
		return errors.New("containment menolak menargetkan admin DSN")
	}
	statement := fmt.Sprintf(`ALTER ROLE %s WITH NOLOGIN`, quotePostgresIdentifier(cfg.role))
	if _, err := conn.Exec(ctx, statement); err != nil {
		return fmt.Errorf("nonaktifkan login app role sementara: %w", err)
	}
	return prepareAppRoleForDDL(ctx, conn, cfg, true)
}

// adminOnlyAppTables harus tetap berada di luar allowlist app. Setiap tabel baru
// wajib dimasukkan ke salah satu dari dua klasifikasi ini secara eksplisit.
var adminOnlyAppTables = map[string]bool{
	"schema_migrations":  true,
	"app_settings":       true,
	"push_subscriptions": true, // seluruh query modul push memakai DB.Admin.
}

// student_import_idempotency sengaja tidak admin-only: handler memerlukan
// SELECT/INSERT/UPDATE untuk claim/replay. Hanya DELETE cleanup retensi yang
// khusus Admin dan larangannya diverifikasi pada verifyAppRoleGrantsSQL.

// Hak tabel ditulis eksplisit agar tabel migrasi, secret global, dan tabel baru
// tidak otomatis dapat diakses app role. Update allowlist ini bersama migrasi
// yang memperkenalkan tabel baru; default privileges sengaja tidak dipasang.
var appTablePrivileges = map[string]string{
	"tenants":                    "SELECT, INSERT, UPDATE, DELETE",
	"users":                      "SELECT, INSERT, UPDATE, DELETE",
	"refresh_tokens":             "SELECT, INSERT, UPDATE, DELETE",
	"plans":                      "SELECT",
	"subscriptions":              "SELECT, INSERT, UPDATE, DELETE",
	"exam_credits":               "SELECT, INSERT, UPDATE, DELETE",
	"payments":                   "SELECT, INSERT, UPDATE, DELETE",
	"classes":                    "SELECT, INSERT, UPDATE, DELETE",
	"students":                   "SELECT, INSERT, UPDATE, DELETE",
	"student_class_history":      "SELECT, INSERT, UPDATE, DELETE",
	"question_sets":              "SELECT, INSERT, UPDATE, DELETE",
	"question_set_versions":      "SELECT, INSERT, UPDATE, DELETE",
	"stimuli":                    "SELECT, INSERT, UPDATE, DELETE",
	"questions":                  "SELECT, INSERT, UPDATE, DELETE",
	"exams":                      "SELECT, INSERT, UPDATE, DELETE",
	"exam_assignments":           "SELECT, INSERT, UPDATE, DELETE",
	"exam_participants":          "SELECT, INSERT, UPDATE, DELETE",
	"attempts":                   "SELECT, INSERT, UPDATE, DELETE",
	"attempt_answers":            "SELECT, INSERT, UPDATE, DELETE",
	"attempt_events":             "SELECT, INSERT",
	"attempt_violations":         "SELECT, INSERT, UPDATE, DELETE",
	"proctor_snapshots":          "SELECT, INSERT, UPDATE, DELETE",
	"audit_logs":                 "SELECT, INSERT",
	"jobs":                       "SELECT, INSERT",
	"notifications":              "SELECT, INSERT, UPDATE, DELETE",
	"media":                      "SELECT, INSERT, UPDATE, DELETE",
	"exam_cards":                 "SELECT, INSERT, UPDATE, DELETE",
	"exam_create_idempotency":    "SELECT, INSERT, UPDATE",
	"student_import_idempotency": "SELECT, INSERT, UPDATE",
	"telemetry_events":           "SELECT, INSERT",
	"student_device_checks":      "SELECT, INSERT",
}

var appSequenceTables = []string{
	"refresh_tokens",
	"student_class_history",
	"attempt_answers",
	"attempt_events",
	"attempt_violations",
	"audit_logs",
	"jobs",
}

func quotePostgresIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

// resetAppRolePrivileges menghilangkan hak langsung yang luas tanpa memberi
// hak pengganti. Fungsi ini dipakai untuk containment sebelum DDL dan lagi
// sebelum allowlist final agar hak dari migration tidak dipercaya begitu saja.
func resetAppRolePrivileges(ctx context.Context, conn migrationConn, role string) error {
	roleSQL := quotePostgresIdentifier(role)
	statements := []string{
		fmt.Sprintf(`REVOKE ALL PRIVILEGES ON SCHEMA public FROM %s`, roleSQL),
		fmt.Sprintf(`REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM %s`, roleSQL),
		fmt.Sprintf(`REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA public FROM %s`, roleSQL),
		fmt.Sprintf(`ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL PRIVILEGES ON TABLES FROM %s`, roleSQL),
		fmt.Sprintf(`ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL PRIVILEGES ON SEQUENCES FROM %s`, roleSQL),
	}
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("reset hak app role: %w", err)
		}
	}
	return nil
}

func applyAppRoleGrants(ctx context.Context, conn migrationConn, role string) error {
	if err := resetAppRolePrivileges(ctx, conn, role); err != nil {
		return err
	}
	return grantAppRolePrivileges(ctx, conn, role)
}

const appSequenceRelationSQL = `
SELECT COALESCE((SELECT c.relkind::text
                 FROM pg_class c
                 WHERE c.oid = to_regclass($1::text)
                   AND c.relkind IN ('r', 'p')), '')`

func grantAppRolePrivileges(ctx context.Context, conn migrationConn, role string) error {
	roleSQL := quotePostgresIdentifier(role)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, roleSQL)); err != nil {
		return fmt.Errorf("grant usage schema public: %w", err)
	}

	names := make([]string, 0, len(appTablePrivileges))
	for name := range appTablePrivileges {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, "public."+name).Scan(&exists); err != nil {
			return fmt.Errorf("cek tabel untuk grant %s: %w", name, err)
		}
		if !exists {
			continue
		}
		statement := fmt.Sprintf(`GRANT %s ON TABLE public.%s TO %s`, appTablePrivileges[name], quotePostgresIdentifier(name), roleSQL)
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("grant tabel %s: %w", name, err)
		}
	}

	for _, name := range appSequenceTables {
		// pg_get_serial_sequence melempar 42P01 bila relasi belum ada. Cek
		// to_regclass/relkind lebih dulu agar DB subset/kosong tetap aman.
		var relkind string
		if err := conn.QueryRow(ctx, appSequenceRelationSQL, "public."+name).Scan(&relkind); err != nil {
			return fmt.Errorf("cek relasi untuk sequence %s: %w", name, err)
		}
		if relkind == "" {
			continue
		}
		var sequence string
		if err := conn.QueryRow(ctx, `SELECT COALESCE(pg_get_serial_sequence($1::text, 'id'), '')`, "public."+name).Scan(&sequence); err != nil {
			return fmt.Errorf("cek sequence untuk %s: %w", name, err)
		}
		if sequence == "" {
			continue
		}
		// sequence berasal dari pg_get_serial_sequence untuk nama tabel konstanta,
		// bukan input pengguna. Identitas tabel sendiri selalu di-quote di atas.
		if _, err := conn.Exec(ctx, fmt.Sprintf(`GRANT USAGE, SELECT ON SEQUENCE %s TO %s`, sequence, roleSQL)); err != nil {
			return fmt.Errorf("grant sequence untuk %s: %w", name, err)
		}
	}
	return nil
}

const verifyAppRoleGrantsSQL = `
SELECT
  CASE WHEN to_regclass('public.schema_migrations') IS NULL THEN false ELSE
    has_table_privilege($1::name, 'public.schema_migrations'::text, 'SELECT') OR
    has_table_privilege($1::name, 'public.schema_migrations'::text, 'INSERT') OR
    has_table_privilege($1::name, 'public.schema_migrations'::text, 'UPDATE') OR
    has_table_privilege($1::name, 'public.schema_migrations'::text, 'DELETE')
  END,
  CASE WHEN to_regclass('public.app_settings') IS NULL THEN false ELSE
    has_table_privilege($1::name, 'public.app_settings'::text, 'SELECT') OR
    has_table_privilege($1::name, 'public.app_settings'::text, 'INSERT') OR
    has_table_privilege($1::name, 'public.app_settings'::text, 'UPDATE') OR
    has_table_privilege($1::name, 'public.app_settings'::text, 'DELETE')
  END,
  CASE WHEN to_regclass('public.push_subscriptions') IS NULL THEN false ELSE
    has_table_privilege($1::name, 'public.push_subscriptions'::text, 'SELECT') OR
    has_table_privilege($1::name, 'public.push_subscriptions'::text, 'INSERT') OR
    has_table_privilege($1::name, 'public.push_subscriptions'::text, 'UPDATE') OR
    has_table_privilege($1::name, 'public.push_subscriptions'::text, 'DELETE')
  END,
  CASE WHEN to_regclass('public.student_import_idempotency') IS NULL THEN false ELSE
    has_table_privilege($1::name, 'public.student_import_idempotency'::text, 'DELETE')
  END`

func verifyAppRoleGrants(ctx context.Context, conn roleRowQuerier, role string) error {
	var migrationAccessible, settingsAccessible, pushAccessible, studentImportDeleteAccessible bool
	if err := conn.QueryRow(ctx, verifyAppRoleGrantsSQL, role).Scan(&migrationAccessible, &settingsAccessible, &pushAccessible, &studentImportDeleteAccessible); err != nil {
		return fmt.Errorf("verifikasi hak app role: %w", err)
	}
	if migrationAccessible {
		return errors.New("app role tidak boleh mempunyai hak pada schema_migrations")
	}
	if settingsAccessible {
		return errors.New("app role tidak boleh mempunyai hak pada app_settings berisi secret global")
	}
	if pushAccessible {
		return errors.New("app role tidak boleh mempunyai hak pada push_subscriptions yang admin-only")
	}
	if studentImportDeleteAccessible {
		return errors.New("app role tidak boleh mempunyai DELETE pada student_import_idempotency; cleanup hanya Admin")
	}
	return verifyAppRoleEffectiveACLs(ctx, conn, role)
}

// finishAppRoleBootstrap adalah tahap grant/verify setelah seluruh file
// migrasi. quote_literal dilakukan server-side agar password tidak perlu
// dirangkai manual ke SQL dan tidak pernah ditulis ke log oleh package ini.
func finishAppRoleBootstrap(ctx context.Context, conn migrationConn, cfg appBootstrapConfig) error {
	if err := applyAppRoleGrants(ctx, conn, cfg.role); err != nil {
		return err
	}
	if err := verifyNamedAppRole(ctx, conn, cfg.role); err != nil {
		return fmt.Errorf("verifikasi akhir app role: %w", err)
	}
	if err := verifyAppRoleGrants(ctx, conn, cfg.role); err != nil {
		return err
	}
	var passwordLiteral string
	if err := conn.QueryRow(ctx, `SELECT quote_literal($1::text)`, cfg.password).Scan(&passwordLiteral); err != nil {
		return fmt.Errorf("siapkan rotasi secret app role: %w", err)
	}
	statement := fmt.Sprintf(
		`ALTER ROLE %s WITH LOGIN PASSWORD %s`,
		quotePostgresIdentifier(cfg.role), passwordLiteral,
	)
	if _, err := conn.Exec(ctx, statement); err != nil {
		return fmt.Errorf("aktifkan login dan rotasi secret app role: %w", err)
	}
	var canLogin bool
	loginErr := conn.QueryRow(ctx, appRoleLoginStateSQL, cfg.role).Scan(&canLogin)
	if loginErr != nil {
		loginErr = fmt.Errorf("verifikasi login app role: %w", loginErr)
	}
	var loginStateErr error
	if loginErr == nil && !canLogin {
		loginStateErr = errors.New("app role masih NOLOGIN setelah bootstrap")
	}
	verifyErr := verifyNamedAppRole(ctx, conn, cfg.role)
	if verifyErr != nil {
		verifyErr = fmt.Errorf("verifikasi role/membership setelah finish ALTER: %w", verifyErr)
	}
	return errors.Join(loginErr, loginStateErr, verifyErr)
}
