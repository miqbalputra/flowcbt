package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"flowcbt/backend/internal/config"

	"github.com/jackc/pgx/v5"
)

type postgresDSNEndpoint struct {
	host    string
	port    uint16
	network string
}

type postgresDSNIdentity struct {
	user      string
	password  string
	host      string
	port      string
	database  string
	endpoints []postgresDSNEndpoint
	effective *config.EffectivePostgresConfig
}

func postgresDSNIdentityFromEffective(effective *config.EffectivePostgresConfig) (postgresDSNIdentity, error) {
	var out postgresDSNIdentity
	if effective == nil || effective.ConnConfig == nil {
		return out, errors.New("konfigurasi efektif PostgreSQL nil")
	}
	cfg := effective.ConnConfig
	out = postgresDSNIdentity{
		user: cfg.User, password: cfg.Password, host: cfg.Host,
		port: fmt.Sprint(cfg.Port), database: cfg.Database, effective: effective,
	}
	for _, endpoint := range effective.Endpoints() {
		out.endpoints = append(out.endpoints, postgresDSNEndpoint{
			host: endpoint.Host, port: endpoint.Port, network: endpoint.Network,
		})
	}
	if strings.TrimSpace(out.user) == "" || strings.TrimSpace(out.host) == "" || strings.TrimSpace(out.database) == "" || cfg.Port == 0 {
		return postgresDSNIdentity{}, errors.New("user, host, port, dan database efektif wajib diisi")
	}
	if len(out.endpoints) != 1 || len(cfg.Fallbacks) != 0 {
		return postgresDSNIdentity{}, errors.New("identitas Admin/App wajib mempunyai tepat satu endpoint tanpa fallback")
	}
	return out, nil
}

func parsePostgresDSNIdentity(raw string) (postgresDSNIdentity, error) {
	effective, err := config.ParseEffectivePostgresConfig(raw)
	if err != nil {
		return postgresDSNIdentity{}, err
	}
	return postgresDSNIdentityFromEffective(effective)
}

func equalPostgresDSNEndpoints(left, right []postgresDSNEndpoint) bool {
	// Host dibandingkan byte-for-byte. Case folding atau menghapus trailing dot
	// dapat menyamakan nama yang resolver DNS/search-domain pilih ke cluster
	// berbeda; zona IPv6 juga dapat case-sensitive. Tidak ada alias DNS yang
	// dianggap sama sebelum resolusi dan identitas cluster dibuktikan.
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// validateDistinctAppIdentities adalah helper bersama Connect dan bootstrap.
// Role PostgreSQL bersifat cluster-wide, sementara database/endpoint harus
// identik agar Admin tidak memutasi cluster lain daripada pool App yang diaudit.
func validateDistinctAppIdentities(admin, app postgresDSNIdentity) error {
	if admin.user == app.user {
		return fmt.Errorf("admin dan app DSN harus memakai role berbeda; keduanya memakai %q", app.user)
	}
	if admin.database != app.database {
		return fmt.Errorf("admin dan app DSN harus menunjuk database efektif yang sama; admin=%q app=%q", admin.database, app.database)
	}
	if !equalPostgresDSNEndpoints(admin.endpoints, app.endpoints) {
		return errors.New("admin dan app DSN harus menunjuk seluruh endpoint efektif (network/host/port) yang sama; fallback tidak diizinkan")
	}
	return nil
}

func validateDistinctAppEffectiveConfigs(adminEffective, appEffective *config.EffectivePostgresConfig) error {
	admin, err := postgresDSNIdentityFromEffective(adminEffective)
	if err != nil {
		return fmt.Errorf("identitas efektif admin: %w", err)
	}
	app, err := postgresDSNIdentityFromEffective(appEffective)
	if err != nil {
		return fmt.Errorf("identitas efektif app: %w", err)
	}
	return validateDistinctAppIdentities(admin, app)
}

// validateDistinctAppDSN mempertahankan wrapper lama untuk caller internal;
// entrypoint produksi memakai validateDistinctAppEffectiveConfigs agar tidak
// memparse ulang string yang dapat berbeda dari konfigurasi yang diverifikasi.
func validateDistinctAppDSN(adminURL, appURL string) error {
	admin, err := parsePostgresDSNIdentity(adminURL)
	if err != nil {
		return fmt.Errorf("parse admin DSN: %w", err)
	}
	app, err := parsePostgresDSNIdentity(appURL)
	if err != nil {
		return fmt.Errorf("parse app DSN: %w", err)
	}
	return validateDistinctAppIdentities(admin, app)
}

type appRoleSafety struct {
	superuser    bool
	bypassRLS    bool
	createdb     bool
	createrole   bool
	replication  bool
	ownsDatabase bool
	// Nama field dipertahankan untuk kompatibilitas test/internal; querynya kini
	// mencakup seluruh user schema/relation, bukan hanya public.
	ownsPublicSchema bool
	ownsPublicTable  bool
}

func (s appRoleSafety) validate(role string) error {
	switch {
	case s.superuser:
		return fmt.Errorf("app role %q harus BUKAN SUPERUSER", role)
	case s.bypassRLS:
		return fmt.Errorf("app role %q harus BUKAN BYPASSRLS", role)
	case s.createdb:
		return fmt.Errorf("app role %q harus NOCREATEDB", role)
	case s.createrole:
		return fmt.Errorf("app role %q harus NOCREATEROLE", role)
	case s.replication:
		return fmt.Errorf("app role %q harus NOREPLICATION", role)
	case s.ownsDatabase:
		return fmt.Errorf("app role %q tidak boleh menjadi owner database; schema public dapat dikendalikan melalui pg_database_owner", role)
	case s.ownsPublicSchema:
		return fmt.Errorf("app role %q tidak boleh menjadi owner schema public atau user schema lain", role)
	case s.ownsPublicTable:
		return fmt.Errorf("app role %q tidak boleh menjadi owner tabel/relasi di schema public atau user schema lain; owner tabel dapat melewati RLS", role)
	default:
		return nil
	}
}

const currentAppRoleSafetySQL = `
SELECT r.rolname, session_user, r.rolsuper, r.rolbypassrls, r.rolcreatedb, r.rolcreaterole, r.rolreplication,
       EXISTS (SELECT 1 FROM pg_database d
               WHERE d.datname = current_database() AND d.datdba = r.oid),
       EXISTS (SELECT 1 FROM pg_namespace n
               WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_' AND n.nspowner = r.oid),
       EXISTS (SELECT 1 FROM pg_class c
               JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
                 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
                 AND c.relowner = r.oid)
FROM pg_roles r
WHERE r.rolname = current_user`

const namedAppRoleSafetySQL = `
SELECT r.rolsuper, r.rolbypassrls, r.rolcreatedb, r.rolcreaterole, r.rolreplication,
       EXISTS (SELECT 1 FROM pg_database d
               WHERE d.datname = current_database() AND d.datdba = r.oid),
       EXISTS (SELECT 1 FROM pg_namespace n
               WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_' AND n.nspowner = r.oid),
       EXISTS (SELECT 1 FROM pg_class c
               JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
                 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
                 AND c.relowner = r.oid)
FROM pg_roles r
WHERE r.rolname = $1`

// roleMembershipNodeSQL mengambil flags dan parent langsung untuk satu role.
// Traversal rekursif dilakukan di Go agar direct/indirect membership dan cycle
// dapat diuji sebagai graph tanpa memerlukan PostgreSQL.
const roleMembershipNodeSQL = `
SELECT r.rolsuper, r.rolbypassrls, r.rolcreatedb, r.rolcreaterole, r.rolreplication,
       EXISTS (SELECT 1 FROM pg_database d
               WHERE d.datname = current_database() AND d.datdba = r.oid),
       EXISTS (SELECT 1 FROM pg_namespace n
               WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_' AND n.nspowner = r.oid),
       EXISTS (SELECT 1 FROM pg_class c
               JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
                 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
                 AND c.relowner = r.oid),
       COALESCE((SELECT array_agg(parent.rolname::text ORDER BY parent.rolname::text)
                 FROM pg_auth_members m
                 JOIN pg_roles parent ON parent.oid = m.roleid
                 WHERE m.member = r.oid), '{}'::text[]) AS parents
FROM pg_roles r
WHERE r.rolname = $1::name`

type roleMembershipNode struct {
	safety  appRoleSafety
	parents []string
}

type roleRowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// verifyCurrentAppRole memverifikasi role yang benar-benar dipakai koneksi,
// bukan hanya nama yang tertulis pada DSN. session_user harus sama agar login
// admin tidak dapat diam-diam memakai SET ROLE lalu kembali menjadi admin.
func verifyCurrentAppRole(ctx context.Context, q roleRowQuerier, expectedRole string) error {
	if strings.TrimSpace(expectedRole) == "" {
		return errors.New("app role pada DSN kosong")
	}
	var currentRole, sessionRole string
	var safety appRoleSafety
	err := q.QueryRow(ctx, currentAppRoleSafetySQL).Scan(
		&currentRole, &sessionRole, &safety.superuser, &safety.bypassRLS,
		&safety.createdb, &safety.createrole, &safety.replication,
		&safety.ownsDatabase, &safety.ownsPublicSchema, &safety.ownsPublicTable,
	)
	if err != nil {
		return fmt.Errorf("verifikasi role app aktual: %w", err)
	}
	if currentRole != expectedRole || sessionRole != expectedRole {
		return fmt.Errorf("identitas app tidak sesuai DSN: expected %q, current_user %q, session_user %q", expectedRole, currentRole, sessionRole)
	}
	if err := safety.validate(currentRole); err != nil {
		return err
	}
	return verifyAppRoleMemberships(ctx, q, currentRole)
}

func verifyNamedAppRole(ctx context.Context, q roleRowQuerier, role string) error {
	var safety appRoleSafety
	err := q.QueryRow(ctx, namedAppRoleSafetySQL, role).Scan(
		&safety.superuser, &safety.bypassRLS, &safety.createdb, &safety.createrole, &safety.replication,
		&safety.ownsDatabase, &safety.ownsPublicSchema, &safety.ownsPublicTable,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("app role %q tidak ditemukan", role)
	}
	if err != nil {
		return fmt.Errorf("verifikasi app role %q: %w", role, err)
	}
	if err := safety.validate(role); err != nil {
		return err
	}
	return verifyAppRoleMemberships(ctx, q, role)
}

func queryRoleMembershipNode(ctx context.Context, q roleRowQuerier, role string) (roleMembershipNode, error) {
	var node roleMembershipNode
	err := q.QueryRow(ctx, roleMembershipNodeSQL, role).Scan(
		&node.safety.superuser, &node.safety.bypassRLS, &node.safety.createdb, &node.safety.createrole, &node.safety.replication,
		&node.safety.ownsDatabase, &node.safety.ownsPublicSchema, &node.safety.ownsPublicTable, &node.parents,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return roleMembershipNode{}, fmt.Errorf("role %q dalam graph membership tidak ditemukan", role)
	}
	if err != nil {
		return roleMembershipNode{}, fmt.Errorf("membaca membership role %q: %w", role, err)
	}
	return node, nil
}

// verifyAppRoleMemberships menelusuri seluruh ancestor melalui pg_auth_members.
// Semua membership diperiksa, termasuk yang tidak INHERIT, karena SET ROLE dapat
// dilakukan setelah startup. visited memutus cycle tanpa melewatkan role berbahaya.
// Untuk role app dedicated, keberadaan parent apa pun akhirnya selalu ditolak.
func verifyAppRoleMemberships(ctx context.Context, q roleRowQuerier, root string) error {
	rootNode, err := queryRoleMembershipNode(ctx, q, root)
	if err != nil {
		return err
	}
	if err := rootNode.safety.validate(root); err != nil {
		return err
	}

	visited := map[string]bool{root: true}
	var visit func(string, []string) error
	visit = func(role string, path []string) error {
		if visited[role] {
			return nil
		}
		visited[role] = true
		node, err := queryRoleMembershipNode(ctx, q, role)
		if err != nil {
			return err
		}
		currentPath := append(append([]string(nil), path...), role)
		if err := node.safety.validate(role); err != nil {
			return fmt.Errorf("app role %q memiliki membership berbahaya melalui %s: %w", root, strings.Join(currentPath, " -> "), err)
		}
		for _, parent := range node.parents {
			if err := visit(parent, currentPath); err != nil {
				return err
			}
		}
		return nil
	}

	for _, parent := range rootNode.parents {
		if err := visit(parent, []string{root}); err != nil {
			return err
		}
	}
	if len(rootNode.parents) > 0 {
		// Role app FlowCBT bersifat dedicated. Bahkan parent yang tampak aman dapat
		// memberi TRUNCATE/REFERENCES/TRIGGER atau DML luas; NOINHERIT tidak aman
		// karena SET ROLE tetap dapat dipakai setelah startup. Karena itu seluruh
		// edge parent ditolak, bukan hanya ancestor dengan atribut berbahaya.
		return fmt.Errorf("app role dedicated %q tidak boleh mempunyai parent membership sama sekali (INHERIT maupun NOINHERIT+SET): %s; cabut seluruh membership parent sebelum startup/migrasi",
			root, strings.Join(rootNode.parents, ", "))
	}
	return nil
}
