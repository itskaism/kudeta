// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type schemaExecFunc func(context.Context, string, ...any) (sql.Result, error)

func (f schemaExecFunc) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return f(ctx, query, args...)
}

// testDSN returns the configured DSN and skips when there is none.
func testDSN(t *testing.T) string {
	t.Helper()
	dsn, _, err := DSN()
	if err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	return dsn
}

// openTest opens the configured database. Unreachable PostgreSQL skips.
func openTest(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestDBApplySchemaRetriesOnlyDeadlocks(t *testing.T) {
	attempts := 0
	var delays []time.Duration
	err := applySchemaWithRetry(t.Context(), schemaExecFunc(func(context.Context, string, ...any) (sql.Result, error) {
		attempts++
		if attempts < 3 {
			return nil, &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
		}
		return nil, nil
	}), func(d time.Duration) { delays = append(delays, d) })
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 3 {
		t.Fatalf("attempts=%d, want 3", attempts)
	}
	if len(delays) != 2 || delays[0] != schemaDeadlockRetryDelays[0] || delays[1] != schemaDeadlockRetryDelays[1] {
		t.Fatalf("retry delays=%v", delays)
	}

	// The retry budget is finite: more deadlocks than delays surfaces the error.
	exhausted := 0
	err = applySchemaWithRetry(t.Context(), schemaExecFunc(func(context.Context, string, ...any) (sql.Result, error) {
		exhausted++
		return nil, &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
	}), func(time.Duration) {})
	if !isPostgresDeadlock(err) {
		t.Fatalf("want the deadlock error after the budget, got %v", err)
	}
	if exhausted != len(schemaDeadlockRetryDelays)+1 {
		t.Fatalf("attempts=%d, want %d", exhausted, len(schemaDeadlockRetryDelays)+1)
	}

	plain := errors.New("permission denied")
	plainAttempts := 0
	err = applySchemaWithRetry(t.Context(), schemaExecFunc(func(context.Context, string, ...any) (sql.Result, error) {
		plainAttempts++
		return nil, plain
	}), func(time.Duration) { t.Fatal("non-deadlock error must not sleep") })
	if !errors.Is(err, plain) || plainAttempts != 1 {
		t.Fatalf("non-retryable: attempts=%d err=%v", plainAttempts, err)
	}
}

func TestDBIsPostgresDeadlock(t *testing.T) {
	if !isPostgresDeadlock(&pgconn.PgError{Code: "40P01"}) {
		t.Fatal("40P01 must count as a deadlock")
	}
	if !isPostgresDeadlock(fmt.Errorf("apply: %w", &pgconn.PgError{Code: "40P01"})) {
		t.Fatal("wrapped 40P01 must count as a deadlock")
	}
	if isPostgresDeadlock(&pgconn.PgError{Code: "23505"}) {
		t.Fatal("unique violation must not count")
	}
	if isPostgresDeadlock(errors.New("40P01")) {
		t.Fatal("a plain error must not count")
	}
}

func TestDBSchemaIsEmbeddedWithFoundationObjects(t *testing.T) {
	for _, object := range []string{
		"CREATE OR REPLACE FUNCTION set_updated_at",
		"CREATE OR REPLACE FUNCTION try_inet",
		"CREATE TABLE IF NOT EXISTS settings",
		"CREATE TABLE IF NOT EXISTS agents",
		"CREATE TABLE IF NOT EXISTS exploration_nodes",
		"CREATE TABLE IF NOT EXISTS assets",
		"CREATE TABLE IF NOT EXISTS task_scopes",
		"CHECK (role IN ('goals','main','planner','worker','assistant','compactor'))",
		"CREATE INDEX IF NOT EXISTS idx_act_result_usage_cov ON activity(exploration_id, id)",
		"CREATE INDEX IF NOT EXISTS idx_server_logs_created_at ON server_logs(created_at)",
		"ALTER TABLE findings ADD COLUMN IF NOT EXISTS cvss_vector TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE findings ADD COLUMN IF NOT EXISTS cvss_score DOUBLE PRECISION",
		"ALTER TABLE findings ADD COLUMN IF NOT EXISTS cwe_id TEXT NOT NULL DEFAULT ''",
		"idx_llm_usage_task_ts_id",
	} {
		if !strings.Contains(schemaSQL, object) {
			t.Errorf("schema.sql is missing %q", object)
		}
	}
	if strings.Contains(schemaSQL, "DROP INDEX IF EXISTS idx_act_result_usage") {
		t.Errorf("schema.sql must not unconditionally drop idx_act_result_usage")
	}
	if n := strings.Count(schemaSQL, "CREATE TABLE IF NOT EXISTS"); n < 50 {
		t.Errorf("schema.sql declares only %d tables", n)
	}
}

func TestDBSuffixTestDatabase(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", "postgres://u:p@localhost:5432/kudeta", "postgres://u:p@localhost:5432/kudeta_agent"},
		{"query kept", "postgres://u@localhost:5432/kudeta?sslmode=disable", "postgres://u@localhost:5432/kudeta_agent?sslmode=disable"},
		{"leading slash", "postgres://u@localhost/kudeta", "postgres://u@localhost/kudeta_agent"},
		{"empty", "", ""},
		{"root path", "postgres://localhost/", "postgres://localhost/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("KUDETA_PG_DSN", c.in)
			SuffixTestDatabase("agent")
			if got := os.Getenv("KUDETA_PG_DSN"); got != c.want {
				t.Fatalf("KUDETA_PG_DSN=%q, want %q", got, c.want)
			}
		})
	}
}

func TestDBDSNUsesEnvironment(t *testing.T) {
	const want = "postgres://someone@127.0.0.1:5432/kudeta?sslmode=disable"
	t.Setenv("KUDETA_PG_DSN", "  "+want+"  ")
	dsn, source, err := DSN()
	if err != nil {
		t.Fatal(err)
	}
	if dsn != want {
		t.Fatalf("dsn=%q, want %q", dsn, want)
	}
	if source == "" {
		t.Fatal("source label is empty")
	}
}

func TestDBOpenSeedsAndStaysIdempotent(t *testing.T) {
	d := openTest(t)

	var agents int
	if err := d.QueryRow(`SELECT count(*) FROM agents WHERE builtin`).Scan(&agents); err != nil {
		t.Fatal(err)
	}
	if agents != len(builtinAgents) {
		t.Fatalf("builtin agents=%d, want %d", agents, len(builtinAgents))
	}

	var plannerVars, wantPlannerVars int
	for _, a := range builtinAgents {
		if a.key == "planner" {
			wantPlannerVars = len(a.vars)
		}
	}
	if err := d.QueryRow(`
SELECT count(*) FROM agent_prompt_vars v
JOIN agents a ON a.id = v.agent_id
WHERE a.key = 'planner'`).Scan(&plannerVars); err != nil {
		t.Fatal(err)
	}
	if plannerVars < wantPlannerVars {
		t.Fatalf("planner vars=%d, want at least %d", plannerVars, wantPlannerVars)
	}

	// Seeded MCP rows: the disabled-by-default browsers plus the ScopeSentry
	// placeholder from schema.sql.
	var mcp int
	if err := d.QueryRow(`SELECT count(*) FROM mcp_servers WHERE name IN ('browser','nodriver','ScopeSentry')`).Scan(&mcp); err != nil {
		t.Fatal(err)
	}
	if mcp != 3 {
		t.Fatalf("seeded mcp servers=%d, want 3", mcp)
	}

	// Every seed gate is recorded so later runs leave user edits alone.
	for _, key := range []string{
		"interactive_shell_default_v1",
		"interactive_shell_default_v2",
		"max_turns_default_v1",
		"skill_visibility_cleanup_v1",
		"intercept_default_rules_v1",
		"intercept_default_rules_v2",
		"intercept_default_rules_v3",
		"intercept_default_rules_v4_ask_paths",
		"intercept_default_rules_v5_narrow_clear",
		"asset_intercept_default_rules_v1",
		"hot_indexes_v1",
	} {
		if v, ok, err := d.GetSetting(key); err != nil || !ok || v == "" {
			t.Fatalf("seed gate %s: value=%q ok=%v err=%v", key, v, ok, err)
		}
	}

	// A second Open must not duplicate anything.
	d2 := openTest(t)
	if err := d2.QueryRow(`SELECT count(*) FROM agents WHERE builtin`).Scan(&agents); err != nil {
		t.Fatal(err)
	}
	if agents != len(builtinAgents) {
		t.Fatalf("after re-open builtin agents=%d, want %d", agents, len(builtinAgents))
	}
	if err := d2.QueryRow(`SELECT count(*) FROM mcp_servers WHERE name IN ('browser','nodriver','ScopeSentry')`).Scan(&mcp); err != nil {
		t.Fatal(err)
	}
	if mcp != 3 {
		t.Fatalf("after re-open seeded mcp servers=%d, want 3", mcp)
	}
}

func TestDBEnsureDatabaseCreatesMissing(t *testing.T) {
	dsn := testDSN(t)
	u, err := url.Parse(dsn)
	if err != nil || u.Path == "" || u.Path == "/" {
		t.Skipf("DSN has no database name: %q", dsn)
	}
	name := strings.TrimPrefix(u.Path, "/") + "_ensure_" + fmt.Sprint(time.Now().UnixNano())
	created := *u
	created.Path = "/" + name
	t.Cleanup(func() {
		admin, err := sql.Open("pgx", dsn)
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`)
	})
	if err := ensureDatabase(created.String()); err != nil {
		t.Fatal(err)
	}

	probe, err := sql.Open("pgx", created.String())
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	var one int
	if err := probe.QueryRow(`SELECT 1`).Scan(&one); err != nil || one != 1 {
		t.Fatalf("suffixed database is not usable: %v", err)
	}
	// An existing database is a no-op.
	if err := ensureDatabase(created.String()); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
}

func TestDBWithSchemaMigrationLockHoldsSessionLock(t *testing.T) {
	d := openTest(t)
	ctx := t.Context()

	err := withSchemaMigrationLock(ctx, d.DB, func(*sql.Conn) error {
		var free bool
		if err := d.QueryRow(`SELECT pg_try_advisory_lock($1)`, schemaMigrationLockKey).Scan(&free); err != nil {
			return err
		}
		if free {
			_, _ = d.Exec(`SELECT pg_advisory_unlock($1)`, schemaMigrationLockKey)
			return errors.New("migration lock was not held while the action ran")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var free bool
	if err := d.QueryRow(`SELECT pg_try_advisory_lock($1)`, schemaMigrationLockKey).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Fatal("migration lock still held after the action returned")
	}
	_, _ = d.Exec(`SELECT pg_advisory_unlock($1)`, schemaMigrationLockKey)
}

func TestDBCoordinateWithSchemaMigrationUsesTransactionLock(t *testing.T) {
	d := openTest(t)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := coordinateWithSchemaMigration(tx); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := d.QueryRow(`SELECT pg_try_advisory_lock($1)`, schemaMigrationLockKey).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free {
		t.Fatal("the transaction lock did not exclude another session")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT pg_try_advisory_lock($1)`, schemaMigrationLockKey).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Fatal("commit did not release the transaction lock")
	}
	_, _ = d.Exec(`SELECT pg_advisory_unlock($1)`, schemaMigrationLockKey)
}

func TestSettingsRoundTrip(t *testing.T) {
	d := openTest(t)
	key := fmt.Sprintf("test.settings.%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key) })

	if _, ok, err := d.GetSetting(key); err != nil || ok {
		t.Fatalf("unset key: ok=%v err=%v", ok, err)
	}
	if err := d.SetSetting(key, "first"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := d.GetSetting(key); err != nil || !ok || v != "first" {
		t.Fatalf("read back: value=%q ok=%v err=%v", v, ok, err)
	}
	if err := d.SetSetting(key, "second"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.GetSetting(key); v != "second" {
		t.Fatalf("update did not overwrite: %q", v)
	}
}

func TestSettingsBoolHelpers(t *testing.T) {
	d := openTest(t)
	key := fmt.Sprintf("test.settings.bool.%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key) })

	if !d.GetBool(key, true) || d.GetBool(key, false) {
		t.Fatal("missing key must return the caller default")
	}
	if err := d.SetBool(key, true); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.GetSetting(key); v != "true" {
		t.Fatalf("SetBool(true) stored %q", v)
	}
	if !d.GetBool(key, false) {
		t.Fatal("GetBool must read a stored true")
	}
	if err := d.SetBool(key, false); err != nil {
		t.Fatal(err)
	}
	if d.GetBool(key, true) {
		t.Fatal("GetBool must read a stored false")
	}
}

func TestSettingsInsertIfAbsentKeepsFirstValue(t *testing.T) {
	d := openTest(t)
	key := fmt.Sprintf("test.settings.absent.%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key) })

	inserted, err := d.InsertSettingIfAbsent(key, "first")
	if err != nil || !inserted {
		t.Fatalf("first insert: inserted=%v err=%v", inserted, err)
	}
	inserted, err = d.InsertSettingIfAbsent(key, "second")
	if err != nil || inserted {
		t.Fatalf("second insert: inserted=%v err=%v", inserted, err)
	}
	if v, ok, err := d.GetSetting(key); err != nil || !ok || v != "first" {
		t.Fatalf("value=%q ok=%v err=%v", v, ok, err)
	}
}

func TestDBSchemaDigestFastPath(t *testing.T) {
	digest := schemaDigest()
	if len(digest) != 64 {
		t.Fatalf("schemaDigest len=%d, want 64 hex chars", len(digest))
	}
	if digest != schemaDigest() {
		t.Fatal("schemaDigest must be deterministic")
	}

	d := openTest(t)
	stored, ok, err := d.GetSetting(schemaDigestSettingKey)
	if err != nil || !ok || stored != digest {
		t.Fatalf("stored schema_digest=%q ok=%v err=%v, want %q", stored, ok, err, digest)
	}
	// Re-opening must succeed immediately via the matching-digest fast path.
	d2, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("second Open via schema_digest fast path failed: %v", err)
	}
	_ = d2.Close()
}

func TestDBInterceptDefaultRulesV4AskPaths(t *testing.T) {
	d := openTest(t)

	const (
		bulkName   = "[built-in] Bulk clear / wipe endpoint paths"
		deleteName = "[built-in] Delete-style endpoint paths"
	)

	getAction := func(name string) string {
		t.Helper()
		var action string
		if err := d.QueryRow(`SELECT action FROM intercept_rules WHERE name=$1`, name).Scan(&action); err != nil {
			t.Fatalf("query action for %q: %v", name, err)
		}
		return action
	}

	// Freshly seeded rules default to ask.
	if got := getAction(bulkName); got != "ask" {
		t.Fatalf("%q action=%q, want ask", bulkName, got)
	}
	if got := getAction(deleteName); got != "ask" {
		t.Fatalf("%q action=%q, want ask", deleteName, got)
	}

	// Simulate an upgraded DB where both rows still had deny and v4 has not run.
	if _, err := d.Exec(`UPDATE intercept_rules SET action='deny' WHERE name IN ($1,$2)`, bulkName, deleteName); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_default_rules_v4_ask_paths'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`UPDATE intercept_rules SET action='ask' WHERE name IN ($1,$2)`, bulkName, deleteName)
		_ = d.SetSetting("intercept_default_rules_v4_ask_paths", "done")
	})

	if err := d.seedDefaultInterceptRulesV4(); err != nil {
		t.Fatalf("seedDefaultInterceptRulesV4: %v", err)
	}
	if got := getAction(bulkName); got != "ask" {
		t.Fatalf("after v4 %q action=%q, want ask", bulkName, got)
	}
	if got := getAction(deleteName); got != "ask" {
		t.Fatalf("after v4 %q action=%q, want ask", deleteName, got)
	}

	// Custom non-deny action must be preserved if v4 runs.
	if _, err := d.Exec(`UPDATE intercept_rules SET action='allow' WHERE name=$1`, bulkName); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_default_rules_v4_ask_paths'`); err != nil {
		t.Fatal(err)
	}
	if err := d.seedDefaultInterceptRulesV4(); err != nil {
		t.Fatalf("seedDefaultInterceptRulesV4 custom: %v", err)
	}
	if got := getAction(bulkName); got != "allow" {
		t.Fatalf("custom action overwritten: %q, want allow", got)
	}
}

func TestDBInterceptDefaultRulesV5NarrowClear(t *testing.T) {
	d := openTest(t)
	const bulkName = "[built-in] Bulk clear / wipe endpoint paths"

	getPattern := func() string {
		t.Helper()
		var pat string
		if err := d.QueryRow(`SELECT pattern FROM intercept_rules WHERE name=$1`, bulkName).Scan(&pat); err != nil {
			t.Fatalf("query pattern: %v", err)
		}
		return pat
	}

	if got := getPattern(); got != bulkClearEndpointPathPattern {
		t.Fatalf("seeded pattern=%q, want narrowed pattern", got)
	}

	// Simulate an upgraded DB still carrying the legacy v1 pattern.
	if _, err := d.Exec(`UPDATE intercept_rules SET pattern=$1 WHERE name=$2`, bulkClearEndpointPathPatternV1, bulkName); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_default_rules_v5_narrow_clear'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`UPDATE intercept_rules SET pattern=$1 WHERE name=$2`, bulkClearEndpointPathPattern, bulkName)
		_ = d.SetSetting("intercept_default_rules_v5_narrow_clear", "done")
	})

	if err := d.seedDefaultInterceptRulesV5(); err != nil {
		t.Fatalf("seedDefaultInterceptRulesV5: %v", err)
	}
	if got := getPattern(); got != bulkClearEndpointPathPattern {
		t.Fatalf("after v5 pattern=%q, want narrowed pattern", got)
	}

	// Custom user-edited patterns must be preserved untouched.
	const customPat = `(?i)/custom-wipe$`
	if _, err := d.Exec(`UPDATE intercept_rules SET pattern=$1 WHERE name=$2`, customPat, bulkName); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_default_rules_v5_narrow_clear'`); err != nil {
		t.Fatal(err)
	}
	if err := d.seedDefaultInterceptRulesV5(); err != nil {
		t.Fatalf("seedDefaultInterceptRulesV5 custom: %v", err)
	}
	if got := getPattern(); got != customPat {
		t.Fatalf("custom pattern overwritten: %q, want %q", got, customPat)
	}
}
