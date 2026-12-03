// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const testDSNEnv = "VERA_TEST_PG_DSN"

func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv(testDSNEnv)
	if dsn == "" {
		t.Skipf("SKIP (PostgreSQL pgstore integration): %s is not set; real PostgreSQL behavior is NOT verified by this run", testDSNEnv)
	}
	return dsn
}

func connectPool(t *testing.T, dsn string) *Pool {
	t.Helper()
	p, err := NewPool(dsn)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(p.Close)
	if err := p.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return p
}

func migrateForTest(t *testing.T, dsn string) {
	t.Helper()
	p := connectPool(t, dsn)
	if err := p.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
}

func TestMigrateThenCheck(t *testing.T) {
	dsn := testDSN(t)

	migrateForTest(t, dsn)
	migrateForTest(t, dsn) // must be idempotent

	p := connectPool(t, dsn)
	if err := p.Check(context.Background()); err != nil {
		t.Fatalf("Check after migrate = %v; want nil", err)
	}
}

func TestCheckVersionMismatch(t *testing.T) {
	dsn := testDSN(t)
	migrateForTest(t, dsn)

	p := connectPool(t, dsn)
	ctx := context.Background()
	const wrongVersion = 999999

	if _, err := p.pool.Exec(ctx, "UPDATE router.schema_migrations SET version = $1 WHERE version = $2", wrongVersion, SchemaVersion); err != nil {
		t.Fatalf("corrupt schema version: %v", err)
	}
	t.Cleanup(func() {
		if _, err := p.pool.Exec(context.Background(), "UPDATE router.schema_migrations SET version = $1 WHERE version = $2", SchemaVersion, wrongVersion); err != nil {
			t.Errorf("restore schema version: %v", err)
		}
	})

	err := p.Check(ctx)
	if !errors.Is(err, ErrSchemaVersionMismatch) {
		t.Fatalf("Check = %v; want ErrSchemaVersionMismatch", err)
	}
}

func TestCheckFormatMismatch(t *testing.T) {
	dsn := testDSN(t)
	migrateForTest(t, dsn)

	p := connectPool(t, dsn)
	ctx := context.Background()

	for _, badFormat := range []int{0, 2, -1} {
		t.Run(formatName(badFormat), func(t *testing.T) {
			if _, err := p.pool.Exec(ctx, "UPDATE router.schema_migrations SET format = $1 WHERE version = $2", badFormat, SchemaVersion); err != nil {
				t.Fatalf("corrupt schema format: %v", err)
			}
			defer func() {
				if _, err := p.pool.Exec(context.Background(), "UPDATE router.schema_migrations SET format = $1 WHERE version = $2", int(FormatV1), SchemaVersion); err != nil {
					t.Errorf("restore schema format: %v", err)
				}
			}()

			err := p.Check(ctx)
			if !errors.Is(err, ErrFormatMismatch) {
				t.Fatalf("Check with format %d = %v; want ErrFormatMismatch", badFormat, err)
			}
		})
	}
}

func TestCheckPermissionDenied(t *testing.T) {
	dsn := testDSN(t)
	migrateForTest(t, dsn)

	admin := connectPool(t, dsn)
	ctx := context.Background()
	const role = "vera_router_check_restricted"

	dropRestrictedRole(t, admin, ctx, role, databaseName(t, dsn))
	createRestrictedRole(t, admin, ctx, role, databaseName(t, dsn))
	t.Cleanup(func() {
		dropRestrictedRole(t, admin, context.Background(), role, databaseName(t, dsn))
	})

	p := connectPool(t, restrictedDSN(t, dsn, role))
	err := p.Check(ctx)
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("Check with restricted role = %v; want ErrPermissionDenied", err)
	}
}

func TestMigrateRefusesNewerVersion(t *testing.T) {
	dsn := testDSN(t)
	migrateForTest(t, dsn)

	p := connectPool(t, dsn)
	ctx := context.Background()

	if _, err := p.pool.Exec(ctx, "INSERT INTO router.schema_migrations (version, format) VALUES ($1, $2)", SchemaVersion+1, int(FormatV1)); err != nil {
		t.Fatalf("insert newer version row: %v", err)
	}
	t.Cleanup(func() {
		if _, err := p.pool.Exec(context.Background(), "DELETE FROM router.schema_migrations WHERE version = $1", SchemaVersion+1); err != nil {
			t.Errorf("remove newer version row: %v", err)
		}
	})

	err := p.Migrate(ctx)
	if !errors.Is(err, ErrSchemaVersionMismatch) {
		t.Fatalf("Migrate = %v; want ErrSchemaVersionMismatch", err)
	}

	var count int
	if err := p.pool.QueryRow(ctx, "SELECT COUNT(*) FROM router.schema_migrations WHERE version = $1", SchemaVersion+1).Scan(&count); err != nil {
		t.Fatalf("count newer version rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("newer version rows after refused Migrate = %d; want 1 (untouched)", count)
	}
}

func TestMigrateRollsBackOnFailure(t *testing.T) {
	dsn := testDSN(t)
	migrateForTest(t, dsn)

	orig := migrations
	migrations = append(append([]migration(nil), orig...), migration{
		version: SchemaVersion + 1,
		format:  FormatV1,
		statements: []string{
			"CREATE TABLE router.r01_rollback_probe (id integer)",
			"THIS IS NOT VALID SQL",
		},
	})
	t.Cleanup(func() { migrations = orig })

	p := connectPool(t, dsn)
	ctx := context.Background()

	err := p.Migrate(ctx)
	if err == nil {
		t.Fatal("Migrate = nil; want error from failing migration")
	}
	if errors.Is(err, ErrSchemaVersionMismatch) {
		t.Fatalf("Migrate = %v; want a migration failure, not version mismatch", err)
	}

	var versionRows int
	if err := p.pool.QueryRow(ctx, "SELECT COUNT(*) FROM router.schema_migrations WHERE version = $1", SchemaVersion+1).Scan(&versionRows); err != nil {
		t.Fatalf("count appended version rows: %v", err)
	}
	if versionRows != 0 {
		t.Fatalf("appended version rows = %d; want 0 (migration must roll back)", versionRows)
	}

	var probeExists bool
	if err := p.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_tables WHERE schemaname = 'router' AND tablename = 'r01_rollback_probe')").Scan(&probeExists); err != nil {
		t.Fatalf("check rollback probe table: %v", err)
	}
	if probeExists {
		t.Fatal("rollback probe table still exists; want it removed by rollback")
	}
}

// TestMigrateUpgradesAnExistingV1Database proves the v2 migration is an
// append-only upgrade on top of version 1 in a real database: version 1 alone
// has no domain table, and applying the full history afterwards reaches version
// 2 with router.managed_calls present. It uses its own scratch database so the
// shared test database is untouched.
func TestMigrateUpgradesAnExistingV1Database(t *testing.T) {
	dsn := testDSN(t)
	admin := connectPool(t, dsn)
	ctx := context.Background()

	const scratchDB = "vera_router_r02_upgrade_scratch"
	dropScratchDatabase(t, admin, ctx, scratchDB)
	if _, err := admin.pool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{scratchDB}.Sanitize()); err != nil {
		t.Fatalf("create scratch database: %v", err)
	}
	t.Cleanup(func() {
		dropScratchDatabase(t, admin, context.Background(), scratchDB)
	})

	orig := migrations
	migrations = orig[:1]
	v1 := connectPool(t, replaceDatabaseName(t, dsn, scratchDB))
	v1Err := v1.Migrate(ctx)
	migrations = orig
	if v1Err != nil {
		t.Fatalf("Migrate to version 1: %v", v1Err)
	}

	var version int
	if err := v1.pool.QueryRow(ctx, "SELECT MAX(version) FROM router.schema_migrations").Scan(&version); err != nil {
		t.Fatalf("read version after v1 migrate: %v", err)
	}
	if version != 1 {
		t.Fatalf("version after v1 migrate = %d; want 1", version)
	}
	var tableBefore bool
	if err := v1.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_tables WHERE schemaname = 'router' AND tablename = 'managed_calls')").Scan(&tableBefore); err != nil {
		t.Fatalf("check managed_calls before upgrade: %v", err)
	}
	if tableBefore {
		t.Fatal("managed_calls exists at version 1; the domain table belongs to version 2")
	}

	v2 := connectPool(t, replaceDatabaseName(t, dsn, scratchDB))
	if err := v2.Migrate(ctx); err != nil {
		t.Fatalf("Migrate v1 -> v2: %v", err)
	}
	if err := v2.Check(ctx); err != nil {
		t.Fatalf("Check after v1 -> v2: %v", err)
	}
	if err := v2.pool.QueryRow(ctx, "SELECT MAX(version) FROM router.schema_migrations").Scan(&version); err != nil {
		t.Fatalf("read version after v2 migrate: %v", err)
	}
	if version != 2 {
		t.Fatalf("version after upgrade = %d; want 2", version)
	}
	var tableAfter bool
	if err := v2.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_tables WHERE schemaname = 'router' AND tablename = 'managed_calls')").Scan(&tableAfter); err != nil {
		t.Fatalf("check managed_calls after upgrade: %v", err)
	}
	if !tableAfter {
		t.Fatal("managed_calls is missing after upgrading to version 2")
	}
}

func TestMigratePermissionDeniedNoArtifacts(t *testing.T) {
	dsn := testDSN(t)
	admin := connectPool(t, dsn)
	ctx := context.Background()

	const scratchDB = "vera_router_r01_scratch"
	const role = "vera_router_migrate_restricted"

	dropScratchDatabase(t, admin, ctx, scratchDB)
	if _, err := admin.pool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{scratchDB}.Sanitize()); err != nil {
		t.Fatalf("create scratch database: %v", err)
	}
	t.Cleanup(func() {
		dropScratchDatabase(t, admin, context.Background(), scratchDB)
	})

	dropRestrictedRole(t, admin, ctx, role, scratchDB)
	createRestrictedRole(t, admin, ctx, role, scratchDB)
	t.Cleanup(func() {
		dropRestrictedRole(t, admin, context.Background(), role, scratchDB)
	})

	p := connectPool(t, replaceDatabaseName(t, restrictedDSN(t, dsn, role), scratchDB))
	err := p.Migrate(ctx)
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("Migrate with restricted role = %v; want ErrPermissionDenied", err)
	}

	var schemaExists bool
	if err := p.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'router')").Scan(&schemaExists); err != nil {
		t.Fatalf("check router schema in scratch db: %v", err)
	}
	if schemaExists {
		t.Fatal("router schema exists in scratch db; want no half-finished artifacts")
	}
}

// restrictedRolePassword is the test-only password for the restricted roles.
// The integration harness requires password (scram-sha-256) authentication and
// rejects trust, so a role without a password cannot log in.
const restrictedRolePassword = "restricted-test-password"

func createRestrictedRole(t *testing.T, admin *Pool, ctx context.Context, role, db string) {
	t.Helper()
	if _, err := admin.pool.Exec(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+" LOGIN PASSWORD '"+restrictedRolePassword+"'"); err != nil {
		t.Fatalf("create restricted role: %v", err)
	}
	if _, err := admin.pool.Exec(ctx, "GRANT CONNECT ON DATABASE "+pgx.Identifier{db}.Sanitize()+" TO "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatalf("grant connect: %v", err)
	}
}

func dropRestrictedRole(t *testing.T, admin *Pool, ctx context.Context, role, db string) {
	t.Helper()

	var exists bool
	if err := admin.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&exists); err != nil {
		t.Errorf("check restricted role: %v", err)
		return
	}
	if !exists {
		return
	}
	if _, err := admin.pool.Exec(ctx, "REVOKE CONNECT ON DATABASE "+pgx.Identifier{db}.Sanitize()+" FROM "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Errorf("revoke connect: %v", err)
		return
	}
	if _, err := admin.pool.Exec(ctx, "DROP ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Errorf("drop restricted role: %v", err)
	}
}

func dropScratchDatabase(t *testing.T, admin *Pool, ctx context.Context, db string) {
	t.Helper()
	if _, err := admin.pool.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{db}.Sanitize()+" WITH (FORCE)"); err != nil {
		t.Errorf("drop scratch database: %v", err)
	}
}

func replaceDatabaseName(t *testing.T, dsn, name string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse test DSN: %v", err)
	}
	u.Path = "/" + name
	return u.String()
}

func restrictedDSN(t *testing.T, dsn, role string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse test DSN: %v", err)
	}
	u.User = url.UserPassword(role, restrictedRolePassword)
	return u.String()
}

func databaseName(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse test DSN: %v", err)
	}
	return strings.TrimPrefix(u.Path, "/")
}

func formatName(format int) string {
	switch format {
	case 0:
		return "older"
	case 2:
		return "newer"
	case -1:
		return "negative"
	default:
		return "unknown"
	}
}
