//go:build postgresql_integration

package students

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/auth"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/db"
	"flowcbt/backend/internal/httpx"
	"flowcbt/backend/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const studentWritePGSnapshotKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func studentWritePGIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func studentWritePGSuffix(t *testing.T) string {
	t.Helper()
	id, err := uuidV4()
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(id, "-", "")[:12]
}

type studentWritePGFixture struct {
	admin              *pgx.Conn
	adminPool          *pgxpool.Pool
	appPool            *pgxpool.Pool
	module             *Module
	schemaSQL          string
	roleSQL            string
	dropFlowCBTAppRole bool
}

// newStudentWritePGFixture memerlukan DATABASE DISPOSABLE. Tidak ada fallback
// DSN lokal/default: schema dan role unik selalu dibuat lalu dihapus.
func newStudentWritePGFixture(t *testing.T, ctx context.Context) *studentWritePGFixture {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("FLOWCBT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FLOWCBT_TEST_POSTGRES_DSN ke PostgreSQL disposable untuk student write concurrency integration")
	}
	if err := testutil.RequireDisposablePostgres(dsn); err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect disposable PostgreSQL: %v", err)
	}
	suffix := studentWritePGSuffix(t)
	fixture := &studentWritePGFixture{
		admin:     admin,
		schemaSQL: studentWritePGIdentifier("student_write_" + suffix),
		roleSQL:   studentWritePGIdentifier("student_write_app_" + suffix),
	}
	t.Cleanup(func() {
		if fixture.appPool != nil {
			fixture.appPool.Close()
		}
		if fixture.adminPool != nil {
			fixture.adminPool.Close()
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = admin.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, fixture.schemaSQL))
		_, _ = admin.Exec(cleanupCtx, fmt.Sprintf(`DROP ROLE IF EXISTS %s`, fixture.roleSQL))
		if fixture.dropFlowCBTAppRole {
			_, _ = admin.Exec(cleanupCtx, `DROP ROLE IF EXISTS flowcbt_app`)
		}
		_ = admin.Close(context.Background())
	})
	for _, statement := range []string{
		fmt.Sprintf(`CREATE SCHEMA %s`, fixture.schemaSQL),
		fmt.Sprintf(`CREATE ROLE %s WITH NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`, fixture.roleSQL),
		fmt.Sprintf(`SET search_path TO %s`, fixture.schemaSQL),
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("setup schema/role: %v", err)
		}
	}
	// Migration 0011 menyebut role bootstrap global secara eksplisit. Buat hanya
	// bila absent; cleanup tidak boleh menghapus role yang sudah dimiliki caller.
	var flowCBTAppRoleExists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='flowcbt_app')`).Scan(&flowCBTAppRoleExists); err != nil {
		t.Fatal(err)
	}
	if !flowCBTAppRoleExists {
		if _, err := admin.Exec(ctx, `CREATE ROLE flowcbt_app WITH NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`); err != nil {
			t.Fatal(err)
		}
		fixture.dropFlowCBTAppRole = true
	}
	migrations := db.EmbeddedMigrations()
	names := make([]string, 0, len(migrations))
	for name := range migrations {
		if name <= "0016_student_import_idempotency.up.sql" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if _, err := admin.Exec(ctx, migrations[name]); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	for _, statement := range []string{
		fmt.Sprintf(`GRANT USAGE ON SCHEMA %s TO %s`, fixture.schemaSQL, fixture.roleSQL),
		fmt.Sprintf(`GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA %s TO %s`, fixture.schemaSQL, fixture.roleSQL),
		fmt.Sprintf(`GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA %s TO %s`, fixture.schemaSQL, fixture.roleSQL),
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("setup app privileges: %v", err)
		}
	}

	newPool := func(maxConns int32, appRole bool) *pgxpool.Pool {
		poolConfig, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		poolConfig.MaxConns = maxConns
		poolConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if _, err := conn.Exec(ctx, fmt.Sprintf(`SET search_path TO %s`, fixture.schemaSQL)); err != nil {
				return err
			}
			if appRole {
				if _, err := conn.Exec(ctx, fmt.Sprintf(`SET ROLE %s`, fixture.roleSQL)); err != nil {
					return err
				}
			}
			return nil
		}
		pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.Ping(ctx); err != nil {
			pool.Close()
			t.Fatalf("ping pool appRole=%v: %v", appRole, err)
		}
		return pool
	}
	fixture.adminPool = newPool(6, false)
	fixture.appPool = newPool(16, true)
	fixture.module = Init(&app.App{DB: &db.DB{Admin: fixture.adminPool, App: fixture.appPool}})
	return fixture
}

type studentWritePGTenant struct {
	tenantID     string
	actorID      string
	classID      string
	otherClassID string
	planID       string
	role         string
}

func studentWritePGUUID(t *testing.T) string {
	t.Helper()
	id, err := uuidV4()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *studentWritePGFixture) seedTenant(t *testing.T, ctx context.Context, role string, maxStudents int) *studentWritePGTenant {
	t.Helper()
	tenant := &studentWritePGTenant{
		tenantID: studentWritePGUUID(t), actorID: studentWritePGUUID(t),
		classID: studentWritePGUUID(t), otherClassID: studentWritePGUUID(t),
		planID: studentWritePGUUID(t), role: role,
	}
	restriction := []string{}
	if role == "teacher" {
		restriction = append(restriction, tenant.classID)
	}
	rawRestriction, err := json.Marshal(restriction)
	if err != nil {
		t.Fatal(err)
	}
	subscriptionID := studentWritePGUUID(t)
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO tenants(id,name,status) VALUES ($1,$2,'active')`, []any{tenant.tenantID, "Write quota " + tenant.tenantID}},
		{`INSERT INTO users(id,tenant_id,name,email,password_hash,role,status,class_restriction)
		  VALUES ($1,$2,'Staff',$3,'hash',$4,'active',$5::jsonb)`,
			[]any{tenant.actorID, tenant.tenantID, tenant.actorID + "@example.invalid", role, string(rawRestriction)}},
		{`INSERT INTO plans(id,code,name,kind,min_students,max_students)
		  VALUES ($1,$2,'Write quota','monthly',0,$3)`, []any{tenant.planID, "write-" + tenant.planID, maxStudents}},
		{`INSERT INTO subscriptions(id,tenant_id,plan_id,kind,status)
		  VALUES ($1,$2,$3,'monthly','active')`, []any{subscriptionID, tenant.tenantID, tenant.planID}},
		{`INSERT INTO classes(id,tenant_id,name) VALUES ($1,$2,'X'),($3,$2,'Y')`,
			[]any{tenant.classID, tenant.tenantID, tenant.otherClassID}},
	}
	for _, statement := range statements {
		if _, err := f.admin.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed tenant: %v", err)
		}
	}
	return tenant
}

func (t *studentWritePGTenant) context(ctx context.Context) context.Context {
	return ctxinfo.WithClaims(ctx, &auth.Claims{
		UserID: t.actorID, TenantID: t.tenantID, Role: t.role, Typ: "staff", SID: t.actorID,
	})
}

func studentWritePGRows(prefix string, count int) []importCommitRow {
	rows := make([]importCommitRow, 0, count)
	for index := 0; index < count; index++ {
		rows = append(rows, importCommitRow{
			Name: fmt.Sprintf("%s Student %d", prefix, index), Gender: "L", ClassName: "X",
			NIS: fmt.Sprintf("%s-%d", prefix, index),
		})
	}
	return rows
}

func studentWritePGCredentials(rows []importCommitRow) []preparedImportCredential {
	credentials := make([]preparedImportCredential, len(rows))
	for index := range rows {
		credentials[index] = preparedImportCredential{passwordHash: "hash", tempPassword: fmt.Sprintf("temp-%d", index)}
	}
	return credentials
}

func studentWritePGScope(tenant *studentWritePGTenant, key string, rows []importCommitRow) studentImportIdempotencyScope {
	payload, _ := json.Marshal(rows)
	return studentImportIdempotencyScope{
		TenantID: tenant.tenantID, UserID: tenant.actorID, Key: key, RequestHash: sha256.Sum256(payload),
	}
}

func (f *studentWritePGFixture) runImport(
	ctx context.Context,
	scope studentImportIdempotencyScope,
	rows []importCommitRow,
	prepare func(context.Context) error,
) ([]byte, bool, error) {
	crypto, err := newStudentImportResponseCrypto(studentWritePGSnapshotKey, "")
	if err != nil {
		return nil, false, err
	}
	runTx := func(ctx context.Context, fn func(studentImportIdempotencyTx) error) error {
		return f.module.a.DB.WithTenant(ctx, scope.TenantID, func(tx pgx.Tx) error {
			if err := scopeStudentImportIdempotencyUser(ctx, tx, scope.UserID); err != nil {
				return err
			}
			return fn(&studentImportPostgresTx{Tx: tx})
		})
	}
	finalize := func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
		result, err := executeStudentImportTx(ctx, tx, scope.TenantID, scope.UserID,
			0, classAccess{}, rows, 0, studentWritePGCredentials(rows))
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"data": map[string]any{
			"created": result.created, "skipped": result.skipped, "login_cards": result.loginCards,
		}})
	}
	return runStudentImportIdempotency(ctx, runTx, crypto, scope, studentImportResponseRetention, prepare, finalize)
}

// prepareWrite adalah snapshot fail-fast yang sengaja dibuat sebelum finalize,
// setara jendela billing.Quota/classAccess -> Argon2 pada handler produksi.
func (f *studentWritePGFixture) prepareWrite(
	ctx context.Context,
	tenant *studentWritePGTenant,
	requested int,
	requireClass bool,
) error {
	quota, err := f.module.billing.Quota(ctx, tenant.tenantID)
	if err != nil {
		return err
	}
	if quota == nil {
		return errors.New("quota prepare tidak tersedia")
	}
	if quota.ReadOnly {
		return errors.New("tenant read_only sebelum mutation")
	}
	if requested > quota.MaxStudents-quota.StudentsCount {
		return quotaExceededErr(quota.MaxStudents-quota.StudentsCount, requested)
	}
	access, err := f.module.classAccess(ctx, tenant.tenantID)
	if err != nil {
		return err
	}
	if requireClass {
		return access.require(tenant.classID)
	}
	return nil
}

type studentWritePGBarrier struct {
	mu      sync.Mutex
	total   int
	arrived int
	release chan struct{}
}

func newStudentWritePGBarrier(total int) *studentWritePGBarrier {
	return &studentWritePGBarrier{total: total, release: make(chan struct{})}
}

func (b *studentWritePGBarrier) Wait(ctx context.Context) error {
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.total {
		close(b.release)
	}
	arrived := b.arrived
	b.mu.Unlock()
	if arrived > b.total {
		return errors.New("barrier dipanggil melebihi total")
	}
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func studentWritePGErrorCode(err error) string {
	var apiErr *httpx.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

func (f *studentWritePGFixture) countStudents(ctx context.Context, tenantID string) int {
	var count int
	if err := f.admin.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(1) FROM %s.students
		WHERE tenant_id=$1 AND status='active' AND is_guest=false AND merged_into_id IS NULL`, f.schemaSQL), tenantID).Scan(&count); err != nil {
		panic(err)
	}
	return count
}

func (f *studentWritePGFixture) countClasses(ctx context.Context, tenantID string) int {
	var count int
	if err := f.admin.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(1) FROM %s.classes WHERE tenant_id=$1`, f.schemaSQL), tenantID).Scan(&count); err != nil {
		panic(err)
	}
	return count
}

func (f *studentWritePGFixture) countAudit(ctx context.Context, tenantID string) int {
	var count int
	if err := f.admin.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(1) FROM %s.audit_logs WHERE tenant_id=$1`, f.schemaSQL), tenantID).Scan(&count); err != nil {
		panic(err)
	}
	return count
}

func (f *studentWritePGFixture) requireCounts(t *testing.T, ctx context.Context, tenant *studentWritePGTenant, students, classes, audit int) {
	t.Helper()
	if got := f.countStudents(ctx, tenant.tenantID); got != students {
		t.Errorf("students=%d want=%d", got, students)
	}
	if got := f.countClasses(ctx, tenant.tenantID); got != classes {
		t.Errorf("classes=%d want=%d", got, classes)
	}
	if got := f.countAudit(ctx, tenant.tenantID); got != audit {
		t.Errorf("audit=%d want=%d", got, audit)
	}
}

func TestPostgreSQLStudentWriteAuthorization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	fixture := newStudentWritePGFixture(t, ctx)

	t.Run("concurrent imports with different keys never exceed quota", func(t *testing.T) {
		tenant := fixture.seedTenant(t, ctx, "owner", 2)
		tenantCtx := tenant.context(ctx)
		rows := [][]importCommitRow{studentWritePGRows("import-a", 2), studentWritePGRows("import-b", 2)}
		scopes := []studentImportIdempotencyScope{
			studentWritePGScope(tenant, "concurrent-key-a", rows[0]),
			studentWritePGScope(tenant, "concurrent-key-b", rows[1]),
		}
		barrier := newStudentWritePGBarrier(2)
		start := make(chan struct{})
		type outcome struct {
			response []byte
			err      error
		}
		outcomes := make([]outcome, 2)
		var wg sync.WaitGroup
		for index := 0; index < 2; index++ {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				<-start
				prepare := func(ctx context.Context) error {
					if err := fixture.prepareWrite(ctx, tenant, len(rows[index]), false); err != nil {
						return err
					}
					return barrier.Wait(ctx)
				}
				outcomes[index].response, _, outcomes[index].err = fixture.runImport(tenantCtx, scopes[index], rows[index], prepare)
			}(index)
		}
		close(start)
		wg.Wait()
		successes := 0
		for index, outcome := range outcomes {
			if outcome.err == nil {
				successes++
				if len(outcome.response) == 0 {
					t.Errorf("import %d sukses tanpa response", index)
				}
				continue
			}
			if code := studentWritePGErrorCode(outcome.err); code != "QUOTA_EXCEEDED" {
				t.Errorf("import %d error=%v code=%q want QUOTA_EXCEEDED", index, outcome.err, code)
			}
		}
		if successes != 1 {
			t.Fatalf("successful imports=%d want 1: %+v", successes, outcomes)
		}
		fixture.requireCounts(t, ctx, tenant, 2, 2, 1)
		var complete, processing int
		if err := fixture.admin.QueryRow(ctx, fmt.Sprintf(`SELECT
			COUNT(1) FILTER (WHERE status='complete'),
			COUNT(1) FILTER (WHERE status='processing')
			FROM %s.student_import_idempotency WHERE tenant_id=$1`, fixture.schemaSQL), tenant.tenantID).Scan(&complete, &processing); err != nil {
			t.Fatal(err)
		}
		if complete != 1 || processing != 1 {
			t.Fatalf("idempotency complete=%d processing=%d want 1/1", complete, processing)
		}
	})

	t.Run("same key has one effect and identical replay", func(t *testing.T) {
		tenant := fixture.seedTenant(t, ctx, "owner", 2)
		tenantCtx := tenant.context(ctx)
		rows := studentWritePGRows("same-key", 2)
		scope := studentWritePGScope(tenant, "same-key-replay", rows)
		const goroutines = 4
		barrier := newStudentWritePGBarrier(goroutines)
		start := make(chan struct{})
		type outcome struct {
			response []byte
			replayed bool
			err      error
		}
		outcomes := make([]outcome, goroutines)
		var wg sync.WaitGroup
		for index := 0; index < goroutines; index++ {
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				<-start
				prepare := func(ctx context.Context) error {
					if err := fixture.prepareWrite(ctx, tenant, len(rows), false); err != nil {
						return err
					}
					return barrier.Wait(ctx)
				}
				outcomes[index].response, outcomes[index].replayed, outcomes[index].err = fixture.runImport(tenantCtx, scope, rows, prepare)
			}(index)
		}
		close(start)
		wg.Wait()
		replayCount := 0
		for index, outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf("same-key %d: %v", index, outcome.err)
			}
			if !bytes.Equal(outcome.response, outcomes[0].response) {
				t.Fatalf("response same-key %d berbeda", index)
			}
			if outcome.replayed {
				replayCount++
			}
		}
		if replayCount != goroutines-1 {
			t.Fatalf("replay=%d want=%d", replayCount, goroutines-1)
		}
		fixture.requireCounts(t, ctx, tenant, 2, 2, 1)
		var records, complete int
		if err := fixture.admin.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(1),COUNT(1) FILTER (WHERE status='complete')
			FROM %s.student_import_idempotency WHERE tenant_id=$1`, fixture.schemaSQL), tenant.tenantID).Scan(&records, &complete); err != nil {
			t.Fatal(err)
		}
		if records != 1 || complete != 1 {
			t.Fatalf("record same-key records=%d complete=%d want 1/1", records, complete)
		}
	})

	t.Run("concurrent import versus create never exceed quota", func(t *testing.T) {
		tenant := fixture.seedTenant(t, ctx, "owner", 2)
		tenantCtx := tenant.context(ctx)
		rows := studentWritePGRows("versus-import", 2)
		scope := studentWritePGScope(tenant, "versus-create-key", rows)
		barrier := newStudentWritePGBarrier(2)
		start := make(chan struct{})
		var importErr error
		var createErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			prepare := func(ctx context.Context) error {
				if err := fixture.prepareWrite(ctx, tenant, len(rows), false); err != nil {
					return err
				}
				return barrier.Wait(ctx)
			}
			_, _, importErr = fixture.runImport(tenantCtx, scope, rows, prepare)
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := fixture.prepareWrite(tenantCtx, tenant, 1, true); err != nil {
				createErr = err
				return
			}
			if err := barrier.Wait(tenantCtx); err != nil {
				createErr = err
				return
			}
			_, _, createErr = fixture.module.insertStudentTx(tenantCtx, tenant.tenantID, tenant.actorID, &insertStudentArgs{
				name: "Versus Create", gender: "L", classID: tenant.classID, nis: "versus-create",
				phoneSelf: "0800000000", tempPassword: "temp", passwordHash: "hash",
			})
		}()
		close(start)
		wg.Wait()
		successes := 0
		if importErr == nil {
			successes++
		} else if code := studentWritePGErrorCode(importErr); code != "QUOTA_EXCEEDED" {
			t.Errorf("import error=%v code=%q want QUOTA_EXCEEDED", importErr, code)
		}
		if createErr == nil {
			successes++
		} else if code := studentWritePGErrorCode(createErr); code != "QUOTA_EXCEEDED" {
			t.Errorf("create error=%v code=%q want QUOTA_EXCEEDED", createErr, code)
		}
		if successes != 1 {
			t.Fatalf("successful writers=%d want 1 (import=%v create=%v)", successes, importErr, createErr)
		}
		wantStudents := 1
		if importErr == nil {
			wantStudents = 2
		}
		fixture.requireCounts(t, ctx, tenant, wantStudents, 2, 1)
		if got := fixture.countStudents(ctx, tenant.tenantID); got > 2 {
			t.Fatalf("quota terlampaui: students=%d max=2", got)
		}
	})

	staleCases := []struct {
		name        string
		role        string
		maxStudents int
		importRows  int
		wantCode    string
		mutate      func(context.Context, *studentWritePGFixture, *studentWritePGTenant) error
	}{
		{
			name: "tenant read only", role: "owner", maxStudents: 2, importRows: 2, wantCode: "READ_ONLY",
			mutate: func(ctx context.Context, f *studentWritePGFixture, tenant *studentWritePGTenant) error {
				_, err := f.admin.Exec(ctx, `UPDATE tenants SET status='read_only' WHERE id=$1`, tenant.tenantID)
				return err
			},
		},
		{
			name: "tenant suspended", role: "owner", maxStudents: 2, importRows: 2, wantCode: "TENANT_SUSPENDED",
			mutate: func(ctx context.Context, f *studentWritePGFixture, tenant *studentWritePGTenant) error {
				_, err := f.admin.Exec(ctx, `UPDATE tenants SET status='suspended' WHERE id=$1`, tenant.tenantID)
				return err
			},
		},
		{
			name: "actor suspended", role: "owner", maxStudents: 2, importRows: 2, wantCode: "ACCOUNT_SUSPENDED",
			mutate: func(ctx context.Context, f *studentWritePGFixture, tenant *studentWritePGTenant) error {
				_, err := f.admin.Exec(ctx, `UPDATE users SET status='suspended' WHERE id=$1`, tenant.actorID)
				return err
			},
		},
		{
			name: "owner demoted", role: "owner", maxStudents: 2, importRows: 2, wantCode: "ROLE_CHANGED",
			mutate: func(ctx context.Context, f *studentWritePGFixture, tenant *studentWritePGTenant) error {
				_, err := f.admin.Exec(ctx, `UPDATE users SET role='teacher',class_restriction='[]'::jsonb WHERE id=$1`, tenant.actorID)
				return err
			},
		},
		{
			name: "class restriction changed", role: "teacher", maxStudents: 2, importRows: 2, wantCode: "CLASS_RESTRICTED",
			mutate: func(ctx context.Context, f *studentWritePGFixture, tenant *studentWritePGTenant) error {
				raw, _ := json.Marshal([]string{tenant.otherClassID})
				_, err := f.admin.Exec(ctx, `UPDATE users SET class_restriction=$1::jsonb WHERE id=$2`, string(raw), tenant.actorID)
				return err
			},
		},
		{
			name: "plan and monthly status changed", role: "owner", maxStudents: 1, importRows: 1, wantCode: "QUOTA_EXCEEDED",
			mutate: func(ctx context.Context, f *studentWritePGFixture, tenant *studentWritePGTenant) error {
				if _, err := f.admin.Exec(ctx, `UPDATE plans SET max_students=0 WHERE id=$1`, tenant.planID); err != nil {
					return err
				}
				_, err := f.admin.Exec(ctx, `UPDATE subscriptions SET kind='per_exam' WHERE tenant_id=$1`, tenant.tenantID)
				return err
			},
		},
	}
	for _, tc := range staleCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, operation := range []string{"import", "create"} {
				t.Run(operation, func(t *testing.T) {
					tenant := fixture.seedTenant(t, ctx, tc.role, tc.maxStudents)
					tenantCtx := tenant.context(ctx)
					mutate := func() error { return tc.mutate(ctx, fixture, tenant) }
					var err error
					key := ""
					if operation == "import" {
						rows := studentWritePGRows("stale-"+operation, tc.importRows)
						key = "stale-" + tc.name + "-" + operation
						scope := studentWritePGScope(tenant, key, rows)
						prepare := func(ctx context.Context) error {
							if err := fixture.prepareWrite(ctx, tenant, len(rows), false); err != nil {
								return err
							}
							return mutate()
						}
						_, _, err = fixture.runImport(tenantCtx, scope, rows, prepare)
					} else {
						if prepareErr := fixture.prepareWrite(tenantCtx, tenant, 1, true); prepareErr != nil {
							t.Fatalf("early prepare: %v", prepareErr)
						}
						if mutateErr := mutate(); mutateErr != nil {
							t.Fatalf("mutate: %v", mutateErr)
						}
						_, _, err = fixture.module.insertStudentTx(tenantCtx, tenant.tenantID, tenant.actorID, &insertStudentArgs{
							name: "Stale Create", gender: "L", classID: tenant.classID, nis: "stale-create-" + tc.name,
							tempPassword: "temp", passwordHash: "hash",
						})
					}
					if code := studentWritePGErrorCode(err); code != tc.wantCode {
						t.Fatalf("error=%v code=%q want=%s", err, code, tc.wantCode)
					}
					fixture.requireCounts(t, ctx, tenant, 0, 2, 0)
					if operation == "import" {
						var status string
						var ciphertextBytes int
						if queryErr := fixture.admin.QueryRow(ctx, fmt.Sprintf(`SELECT status,COALESCE(octet_length(response_ciphertext),0)
							FROM %s.student_import_idempotency WHERE tenant_id=$1 AND user_id=$2 AND idempotency_key=$3`, fixture.schemaSQL),
							tenant.tenantID, tenant.actorID, key).Scan(&status, &ciphertextBytes); queryErr != nil {
							t.Fatal(queryErr)
						}
						if status != "processing" || ciphertextBytes != 0 {
							t.Fatalf("claim setelah abort status=%s ciphertext=%d want processing/0", status, ciphertextBytes)
						}
					}
				})
			}
		})
	}
}
