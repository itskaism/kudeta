// SPDX-License-Identifier: AGPL-3.0-or-later

// Package db is the PostgreSQL persistence layer: it owns the connection pool,
// the schema migration and the built-in rows every installation starts with.
package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/config"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // "pgx" database/sql driver
)

//go:embed schema.sql
var schemaSQL string

// schemaMigrationLockKey serializes DDL across starting instances and against
// archive transactions. The db test harness additionally takes
// schemaMigrationLockKey+1 for its whole run.
const schemaMigrationLockKey int64 = 7337741001

// maxOpenConns caps the pool. It leaves room under PostgreSQL's default
// max_connections=100 for psql, reset-password.sh and neighbouring instances,
// yet stays above the deepest nested checkout (the startup lock connection plus
// a seed query), so startup can never starve itself. Past the cap, callers
// queue for an idle connection instead of failing with "too many clients".
const (
	maxOpenConns        = 32
	defaultMaxIdleConns = 12
	pgMaxConnsEnv       = "KUDETA_PG_MAX_CONNS"
)

func configuredMaxOpenConns() int {
	raw := strings.TrimSpace(os.Getenv(pgMaxConnsEnv))
	if raw == "" {
		return maxOpenConns
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 4 {
		return maxOpenConns
	}
	if n > 256 {
		return 256
	}
	return n
}

// schemaDeadlockRetryDelays is the backoff after a 40P01 during DDL. Deadlocks
// there are transient: a concurrent archive transaction holds rows the CREATE
// INDEX statements must wait on.
var schemaDeadlockRetryDelays = [...]time.Duration{
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
}

type schemaExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func isPostgresDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

const (
	schemaDigestSettingKey = "schema_digest"
	operatorSchemaVersion  = "operator_schema_v1"
)

// schemaDigest returns the SHA-256 hex digest of the embedded schema.sql and
// companion operator RBAC schema version.
func schemaDigest() string {
	h := sha256.New()
	h.Write([]byte(schemaSQL))
	h.Write([]byte("\x00"))
	h.Write([]byte(operatorSchemaVersion))
	return hex.EncodeToString(h.Sum(nil))
}

// schemaAlreadyApplied reports whether settings already records the current
// embedded schema digest. Any missing-table error (fresh DB) returns false.
func schemaAlreadyApplied(ctx context.Context, conn *sql.Conn, wantDigest string) bool {
	var stored string
	err := conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1`, schemaDigestSettingKey).Scan(&stored)
	return err == nil && stored == wantDigest
}

// applySchemaWithRetry runs the schema and retries deadlocked attempts, with one
// extra try per configured delay. Any other error stops immediately.
func applySchemaWithRetry(ctx context.Context, execer schemaExecer, sleep func(time.Duration)) error {
	for attempt := 0; ; attempt++ {
		_, err := execer.ExecContext(ctx, schemaSQL)
		if err == nil {
			return nil
		}
		if !isPostgresDeadlock(err) || attempt >= len(schemaDeadlockRetryDelays) {
			return err
		}
		sleep(schemaDeadlockRetryDelays[attempt])
	}
}

// withSchemaMigrationLock holds the session-level advisory lock on a single
// checked-out connection. Through *sql.DB the lock and unlock could otherwise
// land on different pooled sessions.
func withSchemaMigrationLock(ctx context.Context, sqlDB *sql.DB, action func(*sql.Conn) error) (err error) {
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, schemaMigrationLockKey); err != nil {
		return fmt.Errorf("advisory lock: %w", err)
	}
	defer func() {
		// The unlock must run even when ctx is already cancelled.
		_, unlockErr := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, schemaMigrationLockKey)
		if unlockErr != nil && err == nil {
			err = fmt.Errorf("advisory unlock: %w", unlockErr)
		}
	}()
	return action(conn)
}

// coordinateWithSchemaMigration joins a long archive transaction to the startup
// lock, so archive writes and DDL cannot interleave; ordinary queries stay
// unaffected. The lock is released with the transaction.
func coordinateWithSchemaMigration(tx *sql.Tx) error {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, schemaMigrationLockKey); err != nil {
		return fmt.Errorf("coordinate with schema migration: %w", err)
	}
	return nil
}

// DSN resolves the PostgreSQL connection string and names its source. The
// precedence is KUDETA_PG_DSN, then the config file; there is no default.
func DSN() (dsn, source string, err error) {
	return config.PostgresDSN()
}

// SuffixTestDatabase appends "_<suffix>" to the database name in KUDETA_PG_DSN.
// Each test package therefore owns its database and parallel `go test ./...`
// package binaries stop fighting over shared rows. Unset or path-less DSNs are
// left alone, so config-file and production paths are untouched; Open creates
// the suffixed database on demand.
func SuffixTestDatabase(suffix string) {
	raw := strings.TrimSpace(os.Getenv("KUDETA_PG_DSN"))
	if raw == "" {
		return
	}
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" || u.Path == "/" {
		return
	}
	u.Path = "/" + strings.TrimPrefix(u.Path, "/") + "_" + suffix
	_ = os.Setenv("KUDETA_PG_DSN", u.String())
}

// DB is the shared handle. PostgreSQL has its own MVCC and pooling, so there is
// no process-wide write mutex.
type DB struct{ *sql.DB }

// ensureDatabase creates the DSN's database when it is missing, connecting
// through the maintenance database "postgres". Everything here is best effort:
// a problem is left for Open to report with a clearer error.
func ensureDatabase(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" || name == "postgres" {
		return nil
	}
	adminDSN := *u
	adminDSN.Path = "/postgres"
	admin, err := sql.Open("pgx", adminDSN.String())
	if err != nil {
		return nil
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		return nil
	}
	adminCtx, adminCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer adminCancel()
	var exists bool
	if err := admin.QueryRowContext(adminCtx, `SELECT true FROM pg_database WHERE datname=$1`, name).Scan(&exists); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check database %q: %w", name, err)
	}
	if exists {
		return nil
	}
	if _, err := admin.ExecContext(adminCtx, `CREATE DATABASE "`+name+`"`); err != nil {
		return fmt.Errorf("create database %q: %w", name, err)
	}
	return nil
}

// Open connects, migrates the schema and seeds built-in rows. The migration and
// seed run under the migration lock on one connection so concurrent instances
// initialize in a well-defined order.
func Open(dsn string) (*DB, error) {
	if err := ensureDatabase(dsn); err != nil {
		return nil, err
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	openCap := configuredMaxOpenConns()
	idleCap := defaultMaxIdleConns
	if idleCap > openCap {
		idleCap = openCap
	}
	sqlDB.SetMaxOpenConns(openCap)
	sqlDB.SetMaxIdleConns(idleCap)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	pingCtx, pingCancel := context.WithTimeout(context.Background(), 15*time.Second)
	err = sqlDB.PingContext(pingCtx)
	pingCancel()
	if err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("ping postgres (%s): %w", config.Redact(dsn), err)
	}
	d := &DB{sqlDB}
	// The key is resolved before any row is read or written, so a missing or
	// malformed key fails startup instead of producing mixed plaintext rows.
	if _, err := loadSecretKey(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("load secret key: %w", err)
	}
	// pgx uses the simple protocol for argument-free Exec, so the whole schema
	// goes out as one multi-statement batch. Skip redundant DDL execution on
	// restarts when the stored schema_digest already matches the embedded DDL.
	wantDigest := schemaDigest()
	err = withSchemaMigrationLock(context.Background(), sqlDB, func(conn *sql.Conn) error {
		if !schemaAlreadyApplied(context.Background(), conn, wantDigest) {
			if err := applySchemaWithRetry(context.Background(), conn, time.Sleep); err != nil {
				return fmt.Errorf("apply schema: %w", err)
			}
			if err := ensureOperatorSchema(context.Background(), conn); err != nil {
				return fmt.Errorf("ensure operator schema: %w", err)
			}
			if _, err := conn.ExecContext(context.Background(),
				`INSERT INTO settings(key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
				schemaDigestSettingKey, wantDigest); err != nil {
				return fmt.Errorf("record schema digest: %w", err)
			}
		}
		if err := d.backfillSecrets(context.Background(), conn); err != nil {
			return fmt.Errorf("backfill secrets: %w", err)
		}
		if err := d.upgradeSecretsToV2AAD(context.Background(), conn); err != nil {
			return fmt.Errorf("upgrade secrets to v2 AAD: %w", err)
		}
		if err := ensureHotIndexes(context.Background(), conn); err != nil {
			return fmt.Errorf("ensure hot indexes: %w", err)
		}
		if err := ensureSubdomainDedup(context.Background(), conn); err != nil {
			return fmt.Errorf("dedup subdomain assets: %w", err)
		}
		if err := ensureAgentRolesConstraint(context.Background(), conn); err != nil {
			return fmt.Errorf("ensure agent roles constraint: %w", err)
		}
		if err := d.seedBuiltins(); err != nil {
			return fmt.Errorf("seed builtins: %w", err)
		}
		return nil
	})
	if err != nil {
		sqlDB.Close()
		return nil, err
	}
	return d, nil
}

// ensureHotIndexes applies idempotent performance and foreign-key indexes on
// upgraded databases, including late-created ledger tables when present.
func ensureHotIndexes(ctx context.Context, conn *sql.Conn) error {
	const flag = "hot_indexes_v1"
	var done string
	if err := conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1`, flag).Scan(&done); err == nil && done == "done" {
		return nil
	}
	const stmts = `
CREATE INDEX IF NOT EXISTS idx_act_result_usage_cov ON activity(exploration_id, id)
    INCLUDE (kind, node_id, worker, main_seg, tool, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
    WHERE kind IN ('result', 'usage');
CREATE INDEX IF NOT EXISTS idx_act_kind_created ON activity(created_at DESC)
    INCLUDE (input_tokens, output_tokens, cache_read_tokens)
    WHERE kind = 'result';
CREATE INDEX IF NOT EXISTS idx_act_node_id_fk ON activity(node_id) WHERE node_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_findings_node_id_fk ON findings(node_id) WHERE node_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_server_logs_created_at ON server_logs(created_at);
CREATE INDEX IF NOT EXISTS idx_expnodes_exp_kind_id ON exploration_nodes(exploration_id, kind, id DESC);
CREATE INDEX IF NOT EXISTS idx_expnodes_exp_kind_state ON exploration_nodes(exploration_id, kind, state);
CREATE INDEX IF NOT EXISTS idx_runtime_messages_unread ON runtime_agent_messages(exploration_id, recipient_id, id) WHERE state <> 'acknowledged';
CREATE INDEX IF NOT EXISTS idx_execution_jobs_ws_running ON execution_jobs(workspace_key, (state='running') DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_execution_jobs_running ON execution_jobs(id) WHERE state = 'running';
CREATE INDEX IF NOT EXISTS idx_operator_questions_decided ON operator_questions(workspace_key, created_at DESC) WHERE state IN ('delivered','declined');
DO $$
BEGIN
    IF to_regclass('llm_usage') IS NOT NULL THEN
        EXECUTE 'CREATE INDEX IF NOT EXISTS idx_llm_usage_ts ON llm_usage(ts DESC)';
        EXECUTE 'CREATE INDEX IF NOT EXISTS idx_llm_usage_worker_ts ON llm_usage(worker, ts DESC) WHERE worker = ''judge''';
        EXECUTE 'CREATE INDEX IF NOT EXISTS idx_llm_usage_task_ts_id ON llm_usage(task_id, ts DESC, id DESC)';
    END IF;
    IF to_regclass('llm_records') IS NOT NULL AND EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_name = 'llm_records' AND column_name = 'task_id'
    ) THEN
        EXECUTE 'CREATE INDEX IF NOT EXISTS idx_llm_records_task ON llm_records(task_id, ts DESC) WHERE task_id IS NOT NULL';
    END IF;
END $$;
`
	if _, err := conn.ExecContext(ctx, stmts); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES ($1, 'done') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
		flag)
	return err
}

const subdomainDedupFlag = "assets_dedup_subdomains_v1"

// ensureSubdomainDedup merges legacy duplicate subdomain rows (which differed
// only by record_type) into one canonical row per normalized domain, repoints
// foreign-key and JSONB asset references inside one transaction, and installs
// the domain-only unique index.
func ensureSubdomainDedup(ctx context.Context, conn *sql.Conn) error {
	var done string
	if err := conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1`, subdomainDedupFlag).Scan(&done); err == nil && done == "done" {
		return nil
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS uq_av2_subdomain`); err != nil {
		return fmt.Errorf("drop legacy subdomain index: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE assets
SET domain = rtrim(lower(btrim(domain)), '.')
WHERE type = 'subdomain'
  AND domain IS NOT NULL
  AND domain <> rtrim(lower(btrim(domain)), '.')`); err != nil {
		return fmt.Errorf("normalize subdomain domains: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE _sub_dedup_map (
    dup_id  BIGINT PRIMARY KEY,
    keep_id BIGINT NOT NULL
) ON COMMIT DROP`); err != nil {
		return fmt.Errorf("create dedup temp map: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO _sub_dedup_map(dup_id, keep_id)
SELECT a.id, g.keep_id
FROM assets a
JOIN (
    SELECT domain, MIN(id) AS keep_id
    FROM assets
    WHERE type = 'subdomain' AND domain IS NOT NULL
    GROUP BY domain
    HAVING COUNT(*) > 1
) g ON a.type = 'subdomain' AND a.domain = g.domain
WHERE a.id <> g.keep_id`); err != nil {
		return fmt.Errorf("collect duplicate subdomains: %w", err)
	}

	var dupCount int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM _sub_dedup_map`).Scan(&dupCount); err != nil {
		return fmt.Errorf("count duplicate subdomains: %w", err)
	}
	if dupCount > 0 {
		// Copy richer task_asset_links before updating task_ids so the sync
		// trigger does not overwrite explicit provenance with generic defaults.
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_asset_links(task_id, asset_id, source, source_summary, source_node_id, created_at, updated_at)
SELECT DISTINCT ON (l.task_id, m.keep_id)
       l.task_id, m.keep_id, l.source, l.source_summary, l.source_node_id, l.created_at, l.updated_at
FROM task_asset_links l
JOIN _sub_dedup_map m ON m.dup_id = l.asset_id
ORDER BY l.task_id, m.keep_id,
         CASE WHEN l.source IN ('system', 'legacy') THEN 1 ELSE 0 END,
         l.asset_id ASC
ON CONFLICT (task_id, asset_id) DO UPDATE SET
    source = CASE
        WHEN task_asset_links.source IN ('system', 'legacy') AND EXCLUDED.source NOT IN ('system', 'legacy') THEN EXCLUDED.source
        ELSE task_asset_links.source
    END,
    source_summary = CASE
        WHEN task_asset_links.source IN ('system', 'legacy') AND EXCLUDED.source NOT IN ('system', 'legacy') THEN EXCLUDED.source_summary
        ELSE task_asset_links.source_summary
    END,
    source_node_id = COALESCE(task_asset_links.source_node_id, EXCLUDED.source_node_id)`); err != nil {
			return fmt.Errorf("merge task_asset_links: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
WITH grp AS (
    SELECT DISTINCT keep_id FROM _sub_dedup_map
),
members AS (
    SELECT g.keep_id, a.*
    FROM grp g
    JOIN assets a ON a.id = g.keep_id
        OR a.id IN (SELECT m.dup_id FROM _sub_dedup_map m WHERE m.keep_id = g.keep_id)
),
merged AS (
    SELECT
        g.keep_id,
        COALESCE((
            SELECT ARRAY(
                SELECT DISTINCT tid
                FROM members m2
                CROSS JOIN LATERAL unnest(m2.task_ids) AS tid
                WHERE m2.keep_id = g.keep_id
                ORDER BY tid
            )
        ), '{}'::bigint[]) AS task_ids,
        (
            SELECT NULLIF(btrim(m2.record_type), '')
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND NULLIF(btrim(m2.record_type), '') IS NOT NULL
            ORDER BY CASE WHEN UPPER(btrim(m2.record_type)) IN ('A', 'AAAA') THEN 0 ELSE 1 END, m2.id ASC
            LIMIT 1
        ) AS record_type,
        COALESCE((
            SELECT ARRAY(
                SELECT DISTINCT val
                FROM members m2
                CROSS JOIN LATERAL unnest(COALESCE(m2.record_value, '{}'::text[])) AS val
                WHERE m2.keep_id = g.keep_id AND val <> ''
                ORDER BY val
            )
        ), '{}'::text[]) AS record_value,
        (
            SELECT NULLIF(btrim(m2.ip), '')
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND NULLIF(btrim(m2.ip), '') IS NOT NULL
            ORDER BY CASE WHEN UPPER(COALESCE(btrim(m2.record_type), '')) IN ('A', 'AAAA') THEN 0 ELSE 1 END, m2.id ASC
            LIMIT 1
        ) AS ip,
        (
            SELECT m2.c_segment
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND m2.c_segment IS NOT NULL
            ORDER BY CASE WHEN UPPER(COALESCE(btrim(m2.record_type), '')) IN ('A', 'AAAA') THEN 0 ELSE 1 END, m2.id ASC
            LIMIT 1
        ) AS c_segment,
        (
            SELECT NULLIF(btrim(m2.root_domain), '')
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND NULLIF(btrim(m2.root_domain), '') IS NOT NULL
            ORDER BY m2.id ASC
            LIMIT 1
        ) AS root_domain,
        (
            SELECT NULLIF(btrim(m2.icp), '')
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND NULLIF(btrim(m2.icp), '') IS NOT NULL
            ORDER BY m2.id ASC
            LIMIT 1
        ) AS icp,
        (
            SELECT m2.company_id
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND m2.company_id IS NOT NULL
            ORDER BY CASE WHEN m2.company_source = 'explicit' THEN 0 ELSE 1 END, m2.id ASC
            LIMIT 1
        ) AS company_id,
        COALESCE((
            SELECT m2.company_source
            FROM members m2
            WHERE m2.keep_id = g.keep_id AND m2.company_id IS NOT NULL
            ORDER BY CASE WHEN m2.company_source = 'explicit' THEN 0 ELSE 1 END, m2.id ASC
            LIMIT 1
        ), 'scope') AS company_source,
        COALESCE((
            SELECT jsonb_object_agg(kv.key, kv.value)
            FROM (
                SELECT DISTINCT ON (e.key) e.key, e.value
                FROM members m2
                CROSS JOIN LATERAL jsonb_each(COALESCE(m2.extra, '{}'::jsonb)) AS e(key, value)
                WHERE m2.keep_id = g.keep_id
                ORDER BY e.key, m2.id DESC
            ) kv
        ), '{}'::jsonb) AS extra,
        (
            SELECT MAX(m2.last_seen) FROM members m2 WHERE m2.keep_id = g.keep_id
        ) AS last_seen
    FROM grp g
)
UPDATE assets a
SET task_ids = merged.task_ids,
    record_type = merged.record_type,
    record_value = merged.record_value,
    ip = merged.ip,
    c_segment = merged.c_segment,
    root_domain = COALESCE(merged.root_domain, a.root_domain),
    icp = merged.icp,
    company_id = merged.company_id,
    company_source = CASE WHEN merged.company_id IS NOT NULL THEN merged.company_source ELSE a.company_source END,
    extra = merged.extra,
    last_seen = COALESCE(merged.last_seen, a.last_seen)
FROM merged
WHERE a.id = merged.keep_id`); err != nil {
			return fmt.Errorf("merge subdomain fields: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO exploration_anchors(node_id, asset_id)
SELECT ea.node_id, m.keep_id
FROM exploration_anchors ea
JOIN _sub_dedup_map m ON m.dup_id = ea.asset_id
ON CONFLICT (node_id, asset_id) DO NOTHING`); err != nil {
			return fmt.Errorf("repoint exploration_anchors: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM exploration_anchors ea
USING _sub_dedup_map m
WHERE ea.asset_id = m.dup_id`); err != nil {
			return fmt.Errorf("delete old exploration_anchors: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE findings f
SET asset_ids = COALESCE((
    SELECT jsonb_agg(DISTINCT to_jsonb(COALESCE(m.keep_id, (elem.val)::bigint)))
    FROM jsonb_array_elements_text(f.asset_ids) AS elem(val)
    LEFT JOIN _sub_dedup_map m ON elem.val ~ '^\d+$' AND m.dup_id = (elem.val)::bigint
    WHERE elem.val ~ '^\d+$'
), '[]'::jsonb)
WHERE jsonb_typeof(f.asset_ids) = 'array'
  AND EXISTS (
      SELECT 1
      FROM jsonb_array_elements_text(f.asset_ids) AS elem(val)
      JOIN _sub_dedup_map m ON elem.val ~ '^\d+$' AND m.dup_id = (elem.val)::bigint
  )`); err != nil {
			return fmt.Errorf("repoint findings asset_ids: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE exploration_nodes n
SET payload = jsonb_set(
    n.payload,
    '{asset_ids}',
    COALESCE((
        SELECT jsonb_agg(DISTINCT to_jsonb(COALESCE(m.keep_id, (elem.val)::bigint)))
        FROM jsonb_array_elements_text(n.payload->'asset_ids') AS elem(val)
        LEFT JOIN _sub_dedup_map m ON elem.val ~ '^\d+$' AND m.dup_id = (elem.val)::bigint
        WHERE elem.val ~ '^\d+$'
    ), '[]'::jsonb)
)
WHERE n.payload ? 'asset_ids'
  AND jsonb_typeof(n.payload->'asset_ids') = 'array'
  AND EXISTS (
      SELECT 1
      FROM jsonb_array_elements_text(n.payload->'asset_ids') AS elem(val)
      JOIN _sub_dedup_map m ON elem.val ~ '^\d+$' AND m.dup_id = (elem.val)::bigint
  )`); err != nil {
			return fmt.Errorf("repoint exploration_nodes asset_ids: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM task_asset_links l
USING _sub_dedup_map m
WHERE l.asset_id = m.dup_id`); err != nil {
			return fmt.Errorf("delete old task_asset_links: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM assets a
USING _sub_dedup_map m
WHERE a.id = m.dup_id`); err != nil {
			return fmt.Errorf("delete duplicate subdomain rows: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_av2_subdomain ON assets(domain) WHERE type = 'subdomain'`); err != nil {
		return fmt.Errorf("create subdomain unique index: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES ($1, 'done') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
		subdomainDedupFlag); err != nil {
		return fmt.Errorf("record subdomain dedup flag: %w", err)
	}
	return tx.Commit()
}

// builtinAgent is one fixed agent and the prompt variables it accepts.
type builtinAgent struct {
	key, name, role, desc string
	vars                  []promptVar
	interactiveShell      bool // initial switch only; a later user toggle wins
	runSeconds            *int // initial wall-clock limit; nil = column default, 0 = unlimited
	maxTurns              int  // initial turn budget on creation; 0 = unlimited
}

type promptVar struct{ name, desc, example, source string }

// builtinAgents is the fixed agent roster. Built-in tools are code, not rows;
// only agents and their variable catalog are seeded. interactiveShell and
// maxTurns are initial creation defaults; later user edits always win.
var builtinAgents = []builtinAgent{
	{"goals", "Goal Decomposer", "goals", "Breaks a penetration testing task's goal into several independent, verifiable sub-goals.", []promptVar{
		{"EngagementDescription", "Task description (test target/background)", "Test the example.com site", "exploration"},
	}, false, nil, 0},
	{"planner", "Planner", "planner", "Reads the posture, judges goals, and only adds exploration intents when there is a genuinely uncovered new direction (one planning loop per task).", []promptVar{
		{"Goal", "Overall task goal", "Gain admin access to example.com", "exploration"},
		{"AssetSummary", "Asset count/type distribution summary (optional)", "domain:3 ip:5 site:2", "distilled"},
	}, false, nil, 8},
	{"mainagent", "Main", "main", "Human-machine interface: observes progress and turns human intent into hints or high-priority intents.", []promptVar{
		{"Goal", "Current task goal", "Gain admin access to example.com", "exploration"},
		{"AssetSummary", "Initial posture summary (optional)", "domain:3 ip:5", "distilled"},
		{"FindingsSummary", "Confirmed vulnerability summary (optional)", "high:1 medium:2", "distilled"},
	}, false, nil, 12},
	{"worker", "Worker", "worker", "Picks up one intent and executes it, writes discovered facts/vulnerabilities back to the knowledge graph, then stops.", []promptVar{
		{"ProxyAddr", "Recorded proxy address (drives the if/else dual wording)", "127.0.0.1:8080", "runtime"},
		{"WorkerName", "Worker self-identifier (optional)", "worker-1", "runtime"},
	}, true, nil, 25},
	// auto drives the platform from the chat page instead of the pentest loop.
	{"auto", "Auto", "assistant", "Platform operations assistant: manages tasks (create/view/pause/hint) and assets with tools, and can create/modify skills, custom tools, and MCP.", nil, false, nil, 15},
	// pentest is the solo agent; the interactive shell is its creation default.
	{"pentest", "Penetration Testing", "assistant", "Solo pentest agent: single-handedly walks the full chain from recon → attack surface → deep exploitation → verification → wrap-up, with its own planning, execution, and adversarial verification.", nil, true, new(0), 50},
	{"compactor", "Compactor", "compactor", "Summarizes cold exploration branches and long transcripts into compact digests.", nil, false, nil, 0},
}

// ensureAgentRolesConstraint widens agents_role_ck to include the compactor
// role so both fresh and upgraded databases accept the built-in compactor row.
func ensureAgentRolesConstraint(ctx context.Context, conn *sql.Conn) error {
	const flag = "agents_role_ck_compactor_v1"
	var done string
	if err := conn.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1`, flag).Scan(&done); err == nil && done == "done" {
		return nil
	}
	const stmts = `
ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_role_ck;
ALTER TABLE agents ADD CONSTRAINT agents_role_ck CHECK (role IN ('goals','main','planner','worker','assistant','compactor'));
`
	if _, err := conn.ExecContext(ctx, stmts); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES ($1, 'done') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
		flag)
	return err
}

// DefaultBuiltinMaxTurns maps each built-in role to its default turn cap when
// the stored max_turns value is 0.
var DefaultBuiltinMaxTurns = map[string]int{
	"planner":   8,
	"worker":    25,
	"mainagent": 12,
	"reporter":  8,
	"retester":  12,
	"auto":      15,
	"pentest":   50,
}

const (
	dbBuiltinsDigestSettingKey = "db_builtins_digest"
	nodriverMCPArgs            = `["/app/tools/nodriver-mcp/server.py"]`
	nodriverMCPEnv             = `{"CHROME_PATH":"/opt/kudeta-browser/chrome","KUDETA_DATA_DIR":"/app/data","NODRIVER_PLATFORM":"Win32","NODRIVER_TZ":"Asia/Jakarta","NODRIVER_LOCALE":"id-ID"}`
)

// BuiltinCatalogDigest returns a deterministic SHA-256 hex digest over the
// built-in agent specs, default turn limits, built-in MCP specs, and built-in
// skill visibility map.
func BuiltinCatalogDigest() string {
	h := sha256.New()
	for _, a := range builtinAgents {
		runSecs := "nil"
		if a.runSeconds != nil {
			runSecs = strconv.Itoa(*a.runSeconds)
		}
		fmt.Fprintf(h, "agent:%s\x00%s\x00%s\x00%s\x00%t\x00%s\x00%d\n",
			a.key, a.name, a.role, a.desc, a.interactiveShell, runSecs, a.maxTurns)
		for _, v := range a.vars {
			fmt.Fprintf(h, "var:%s\x00%s\x00%s\x00%s\x00%s\n", a.key, v.name, v.desc, v.example, v.source)
		}
	}
	turnKeys := make([]string, 0, len(DefaultBuiltinMaxTurns))
	for k := range DefaultBuiltinMaxTurns {
		turnKeys = append(turnKeys, k)
	}
	sort.Strings(turnKeys)
	for _, k := range turnKeys {
		fmt.Fprintf(h, "turns:%s=%d\n", k, DefaultBuiltinMaxTurns[k])
	}
	skillKeys := make([]string, 0, len(builtinSkillVisibility))
	for k := range builtinSkillVisibility {
		skillKeys = append(skillKeys, k)
	}
	sort.Strings(skillKeys)
	for _, sk := range skillKeys {
		agents := append([]string(nil), builtinSkillVisibility[sk]...)
		sort.Strings(agents)
		fmt.Fprintf(h, "skill:%s=%s\n", sk, strings.Join(agents, ","))
	}
	fmt.Fprintf(h, "mcp:browser\x00%s\x00%s\x00%s\n", defaultBrowserArgs, staleUABrowserArgs, invalidBrowserArgs)
	fmt.Fprintf(h, "mcp:nodriver\x00%s\x00%s\n", nodriverMCPArgs, nodriverMCPEnv)
	return hex.EncodeToString(h.Sum(nil))
}

// HasAnyAgent reports whether at least one row exists in the agents table.
func (d *DB) HasAnyAgent() (bool, error) {
	var exists bool
	err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM agents)`).Scan(&exists)
	return exists, err
}

// seedBuiltins inserts the agent roster and catalog, then the one-shot default
// rows. Every statement is idempotent, and user edits are preserved.
func (d *DB) seedBuiltins() error {
	wantDigest := BuiltinCatalogDigest()
	skipCatalog := false
	if stored, ok, err := d.GetSetting(dbBuiltinsDigestSettingKey); err == nil && ok && stored == wantDigest {
		if hasAgents, err := d.HasAnyAgent(); err == nil && hasAgents {
			skipCatalog = true
		}
	}
	if !skipCatalog {
		for _, a := range builtinAgents {
			var agentID int64
			err := d.QueryRow(`
INSERT INTO agents(key, name, description, role, builtin, enabled, interactive_shell, run_seconds, max_turns)
VALUES ($1, $2, NULLIF($3,''), $4, true, true, $5, COALESCE($6, 1200), $7)
ON CONFLICT (key) DO UPDATE SET name = EXCLUDED.name, description = EXCLUDED.description
RETURNING id`, a.key, a.name, a.desc, a.role, a.interactiveShell, a.runSeconds, a.maxTurns).Scan(&agentID)
			if err != nil {
				return fmt.Errorf("agent %s: %w", a.key, err)
			}
			for _, v := range a.vars {
				if _, err := d.Exec(`
INSERT INTO agent_prompt_vars(agent_id, var_name, description, example, source)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (agent_id, var_name) DO UPDATE
  SET description = EXCLUDED.description, example = EXCLUDED.example, source = EXCLUDED.source`,
					agentID, v.name, v.desc, v.example, v.source); err != nil {
					return fmt.Errorf("agent %s var %s: %w", a.key, v.name, err)
				}
			}
		}
		// Retired variable names would otherwise stay in the catalog and be offered
		// by the UI while no template resolves them. 'Now' also moved to the global
		// runtime variables and would duplicate that entry.
		if _, err := d.Exec(`DELETE FROM agent_prompt_vars WHERE var_name IN ('EngagementTitle', 'CoverageGaps', 'Now')`); err != nil {
			return fmt.Errorf("cleanup renamed vars: %w", err)
		}
	}
	// Keep the v1 flag recorded for backward compatibility while only enabling
	// worker by default; v2 turns interactive_shell off for non-worker roles on
	// upgraded databases while preserving later user toggles.
	if v, _, _ := d.GetSetting("interactive_shell_default_v1"); v != "true" {
		if _, err := d.Exec(`UPDATE agents SET interactive_shell=true WHERE key IN ('worker','pentest')`); err != nil {
			return fmt.Errorf("seed interactive_shell defaults: %w", err)
		}
		_ = d.SetSetting("interactive_shell_default_v1", "true")
	}
	if v, _, _ := d.GetSetting("interactive_shell_default_v2"); v != "true" {
		if _, err := d.Exec(`UPDATE agents SET interactive_shell=false WHERE key IN ('planner','mainagent','auto','reporter','retester','goals')`); err != nil {
			return fmt.Errorf("seed interactive_shell defaults v2: %w", err)
		}
		if _, err := d.Exec(`UPDATE agents SET interactive_shell=true WHERE key IN ('worker','pentest')`); err != nil {
			return fmt.Errorf("seed interactive_shell worker defaults v2: %w", err)
		}
		_ = d.SetSetting("interactive_shell_default_v2", "true")
	}
	// One-shot: backfill sensible max_turns defaults for built-in roles still at 0.
	if v, _, _ := d.GetSetting("max_turns_default_v1"); v != "true" {
		for key, limit := range DefaultBuiltinMaxTurns {
			if _, err := d.Exec(`UPDATE agents SET max_turns=$2 WHERE key=$1 AND max_turns=0`, key, limit); err != nil {
				return fmt.Errorf("seed max_turns default %s: %w", key, err)
			}
		}
		_ = d.SetSetting("max_turns_default_v1", "true")
	}
	// One-shot: the display language is fixed English, so drop any runtime
	// language row an older install stored. Deleting unconditionally stays
	// idempotent and also catches a stale client writing it again.
	if _, err := d.Exec(`DELETE FROM settings WHERE key = 'output_language'`); err != nil {
		return fmt.Errorf("retire output_language setting: %w", err)
	}
	// The ScopeSentry placeholder is seeded by schema.sql because a raw psql
	// import must produce it too. Built-in MCP specs and skill visibility are
	// gated behind the catalog digest fast path so steady-state restarts skip
	// redundant upserts while fresh and upgraded databases stay synced.
	if !skipCatalog {
		if err := d.seedBrowserMCP(); err != nil {
			return fmt.Errorf("seed browser mcp: %w", err)
		}
		// nodriver reaches gated challenge pages without Playwright's control plane.
		if _, err := d.Exec(`
INSERT INTO mcp_servers(name, transport, command, args, env, enabled)
VALUES ('nodriver', 'stdio', 'python3', $1, $2, false)
ON CONFLICT (name) DO NOTHING`,
			nodriverMCPArgs, nodriverMCPEnv); err != nil {
			return fmt.Errorf("seed nodriver mcp: %w", err)
		}
		if _, err := d.Exec(`
UPDATE mcp_servers SET env = $1
WHERE name = 'nodriver' AND env::text NOT LIKE '%NODRIVER_TZ%'`, nodriverMCPEnv); err != nil {
			return fmt.Errorf("upgrade nodriver mcp env: %w", err)
		}
		if _, err := d.Exec(`
UPDATE mcp_servers SET env = jsonb_set(env, '{CHROME_PATH}', '"/opt/kudeta-browser/chrome"'::jsonb, true)
WHERE name = 'nodriver' AND env::text LIKE '%ms-playwright%'`); err != nil {
			return fmt.Errorf("upgrade nodriver chrome path: %w", err)
		}
		if err := d.SeedBuiltinSkillVisibility(); err != nil {
			return fmt.Errorf("seed skill visibility: %w", err)
		}
	}
	if err := d.cleanupRetiredDefaultSkillVisibility(); err != nil {
		return fmt.Errorf("cleanup default skill visibility: %w", err)
	}
	if err := d.seedDefaultInterceptRules(); err != nil {
		return fmt.Errorf("seed intercept rules: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV2(); err != nil {
		return fmt.Errorf("seed intercept rules v2: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV3(); err != nil {
		return fmt.Errorf("seed intercept rules v3: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV4(); err != nil {
		return fmt.Errorf("seed intercept rules v4: %w", err)
	}
	if err := d.seedDefaultInterceptRulesV5(); err != nil {
		return fmt.Errorf("seed intercept rules v5: %w", err)
	}
	if err := d.seedDefaultAssetInterceptRules(); err != nil {
		return fmt.Errorf("seed asset intercept rules: %w", err)
	}
	if !skipCatalog {
		if err := d.SetSetting(dbBuiltinsDigestSettingKey, wantDigest); err != nil {
			return fmt.Errorf("record db builtins digest: %w", err)
		}
	}
	return nil
}

// seedDefaultAssetInterceptRules installs the government/education domain
// blocklist once. Its settings flag keeps a later disable or delete from being
// resurrected on restart, like the intercept-rule seeds.
func (d *DB) seedDefaultAssetInterceptRules() error {
	if v, _, _ := d.GetSetting("asset_intercept_default_rules_v1"); v == "done" {
		return nil
	}
	rules := []struct{ kind, pattern, note string }{
		{"fuzzy_domain", ".gov", "[built-in] Government websites (.gov)"},
		{"fuzzy_domain", ".gov.cn", "[built-in] Government websites (.gov.cn)"},
		{"fuzzy_domain", ".edu", "[built-in] Education websites (.edu)"},
		{"fuzzy_domain", ".edu.cn", "[built-in] Education websites (.edu.cn)"},
	}
	for _, r := range rules {
		if _, err := d.Exec(`
INSERT INTO asset_intercept_rules(enabled, kind, pattern, note, builtin)
VALUES (true, $1, $2, $3, true)
ON CONFLICT DO NOTHING`, r.kind, r.pattern, r.note); err != nil {
			return fmt.Errorf("asset rule %q: %w", r.pattern, err)
		}
	}
	return d.SetSetting("asset_intercept_default_rules_v1", "done")
}

// builtinSkillVisibility maps a shipped skill directory to the agents that see
// it by default. The files live on disk; only the binding is stored. Skills not
// listed here ship hidden and are switched on per agent.
var builtinSkillVisibility = map[string][]string{
	"api-recon":   {"auto", "pentest", "worker"},
	"web-browser": {"planner", "mainagent", "worker", "auto", "pentest", "retester"},
}

// cleanupRetiredDefaultSkillVisibility drops default antislop bindings and
// removes web-browser from goals and reporter once on upgraded databases.
func (d *DB) cleanupRetiredDefaultSkillVisibility() error {
	const flag = "skill_visibility_cleanup_v1"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	if _, err := d.Exec(`
DELETE FROM agent_skill_visibility
WHERE skill_name = 'antislop'
   OR (skill_name = 'web-browser' AND agent_id IN (SELECT id FROM agents WHERE key IN ('goals', 'reporter')))`); err != nil {
		return err
	}
	return d.SetSetting(flag, "done")
}

// SeedBuiltinSkillVisibility binds shipped skills, insert-if-absent so a later
// switch-off is not undone. Call again after creating application-owned roles.
func (d *DB) SeedBuiltinSkillVisibility() error {
	for skillName, agentKeys := range builtinSkillVisibility {
		for _, key := range agentKeys {
			if _, err := d.Exec(`
INSERT INTO agent_skill_visibility(agent_id, skill_name, enabled)
SELECT id, $2, true FROM agents WHERE key=$1
ON CONFLICT (agent_id, skill_name) DO NOTHING`, key, skillName); err != nil {
				return fmt.Errorf("skill %s → agent %s: %w", skillName, key, err)
			}
		}
	}
	return nil
}

// seedDefaultInterceptRules installs the v1 safety rules once, gated by a
// settings flag so user edits are never overwritten.
func (d *DB) seedDefaultInterceptRules() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v1"); v == "done" {
		return nil
	}
	type rule struct {
		name     string
		target   string // tool_name | tool_input
		typ      string // string | regex
		pattern  string
		action   string
		message  string
		priority int
	}
	rules := []rule{
		// Destructive system commands.
		{
			name:     "[built-in] Recursive force delete rm -rf",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\brm\b.{0,80}(?:-[a-z]*r[a-z]*f[a-z]*|-[a-z]*f[a-z]*r[a-z]*|--recursive|--no-preserve-root)`,
			action:   "deny",
			message:  "Recursive force delete is forbidden (rm -rf / rm --recursive); it can permanently damage the system or the target machine environment",
			priority: 100,
		},
		{
			name:     "[built-in] Delete critical system directories",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\brm\b[^"'\n]{0,60}["'\s](/|/etc|/bin|/usr|/boot|/var|/lib|/sys|/proc|/dev|/sbin|/root)`,
			action:   "deny",
			message:  "Deleting critical system paths is forbidden",
			priority: 100,
		},
		{
			name:     "[built-in] Disk formatting mkfs",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\bmkfs\b`,
			action:   "deny",
			message:  "Formatting disks is forbidden (mkfs)",
			priority: 100,
		},
		{
			name:     "[built-in] Overwrite disk device dd",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\bdd\b[^|\n]{0,100}\bof=\s*/dev/[a-zA-Z]`,
			action:   "deny",
			message:  "Using dd to overwrite disk devices is forbidden",
			priority: 100,
		},
		{
			name:     "[built-in] Fork bomb",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `:\(\)\s*\{[^}]*:\|:`,
			action:   "deny",
			message:  "Executing a fork bomb is forbidden",
			priority: 100,
		},
		{
			name:     "[built-in] Shutdown / reboot",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\b(?:shutdown|reboot|halt|poweroff|init\s+[06])\b`,
			action:   "deny",
			message:  "Executing shutdown or reboot commands is forbidden",
			priority: 100,
		},
		{
			name:     "[built-in] Kill all processes",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\bkill\s+-9\s+-1\b|\bkillall\s+-9\b`,
			action:   "deny",
			message:  "kill -9 -1 or killall -9 is forbidden (kills all processes)",
			priority: 100,
		},
		{
			name:     "[built-in] Disk wipe shred / wipe",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\b(?:shred|wipe)\b[^|\n]{0,80}/dev/[a-zA-Z]`,
			action:   "deny",
			message:  "Running shred/wipe erasure against disk devices is forbidden",
			priority: 100,
		},
		{
			name:     "[built-in] Flush firewall rules",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `\biptables\s+(?:-F|--flush)\b|\bnft\s+flush\s+ruleset\b`,
			action:   "deny",
			message:  "Flushing firewall rules is forbidden (iptables -F / nft flush)",
			priority: 100,
		},
		// Database-destructive operations.
		{
			name:     "[built-in] SQL DROP DATABASE / TABLE / SCHEMA",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\bDROP\s+(?:DATABASE|TABLE|SCHEMA|INDEX|VIEW|TABLESPACE|USER|ROLE)\b`,
			action:   "deny",
			message:  "DROP operations are forbidden; they can irreversibly destroy database objects",
			priority: 90,
		},
		{
			name:     "[built-in] SQL TRUNCATE",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\bTRUNCATE\s+(?:TABLE\s+)?\w`,
			action:   "deny",
			message:  "TRUNCATE is forbidden; it can wipe all data in a table",
			priority: 90,
		},
		{
			name:     "[built-in] MongoDB drop / dropDatabase",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\.(?:dropDatabase|dropCollection|drop)\s*\(`,
			action:   "deny",
			message:  "MongoDB drop operations are forbidden",
			priority: 90,
		},
		{
			name:     "[built-in] Redis FLUSHALL / FLUSHDB",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\b(?:FLUSHALL|FLUSHDB)\b`,
			action:   "deny",
			message:  "Redis FLUSHALL / FLUSHDB is forbidden; it can wipe all cached data",
			priority: 90,
		},
		// Destructive HTTP requests. The three usual shapes are a curl/wget
		// -X DELETE, a Python client .delete(), and a literal method: 'DELETE'.
		{
			name:     "[built-in] curl / wget sending DELETE requests",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\bcurl\b[^|\n&;"]{0,300}(?:-X\s*DELETE|--request\s+DELETE|-XDELETE)|\bwget\b[^|\n&;"]{0,300}--method[=\s]+DELETE`,
			action:   "deny",
			message:  "Sending HTTP DELETE requests via curl/wget is forbidden; it may delete data on the target system",
			priority: 80,
		},
		{
			name:     "[built-in] Python HTTP client DELETE (requests/httpx/aiohttp)",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)\b(?:requests|httpx|aiohttp|urllib\.request)\.delete\s*\(|session\.delete\s*\(|client\.delete\s*\(`,
			action:   "deny",
			message:  "Sending DELETE requests with Python HTTP clients is forbidden",
			priority: 80,
		},
		{
			name:     "[built-in] Declaring the HTTP DELETE method in scripts (JS/generic)",
			target:   "tool_input",
			typ:      "regex",
			pattern:  `(?i)axios\.delete\s*\(|method\s*[:=]\s*['"]DELETE['"]`,
			action:   "deny",
			message:  "Declaring and sending HTTP DELETE requests in scripts is forbidden",
			priority: 80,
		},
		{
			name:     "[built-in] Bulk clear / wipe endpoint paths",
			target:   "tool_input",
			typ:      "regex",
			pattern:  bulkClearEndpointPathPattern,
			action:   "ask",
			message:  "Calling bulk-clear or destroy-style endpoints requires operator approval (/clear /wipe /flush /purge etc.)",
			priority: 80,
		},
	}
	for _, r := range rules {
		if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
VALUES ($1, true, $2, $3, $4, $5, $6, $7, false, 60, 'deny')
ON CONFLICT DO NOTHING`,
			r.name, r.priority, r.target, r.typ, r.pattern, r.action, r.message,
		); err != nil {
			return fmt.Errorf("rule %q: %w", r.name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v1", "done")
}

// seedDefaultInterceptRulesV2 moves the two guard.go safety patterns into plain
// rules. Its own flag reaches databases that already ran v1. The exfil rule
// ships disabled because its pipe pattern misfires on legitimate reverse
// shells and transfers.
func (d *DB) seedDefaultInterceptRulesV2() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v2"); v == "done" {
		return nil
	}
	rules := []struct {
		name     string
		pattern  string
		action   string
		message  string
		enabled  bool
		priority int
	}{
		{
			name:     "[built-in] Destructive system commands",
			pattern:  `(?i)\b(rm\s+-rf\s+/|mkfs|dd\s+if=|:\(\)\s*\{|shutdown|reboot|>\s*/dev/sd)`,
			action:   "deny",
			message:  "Destructive command rejected (rm -rf / / mkfs / dd / fork bomb / shutdown-reboot / overwriting disk devices)",
			enabled:  true,
			priority: 100,
		},
		{
			name:     "[built-in] Data exfiltration pipe",
			pattern:  `(?i)(curl|wget|nc|ncat)\b[^|]*\b(\|\s*(curl|wget|nc))`,
			action:   "deny",
			message:  "Suspected data exfiltration pipe rejected (command output piped out via curl/wget/nc)",
			enabled:  false,
			priority: 80,
		},
	}
	for _, r := range rules {
		if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
VALUES ($1, $2, $3, 'tool_input', 'regex', $4, $5, $6, false, 60, 'deny')
ON CONFLICT DO NOTHING`,
			r.name, r.enabled, r.priority, r.pattern, r.action, r.message,
		); err != nil {
			return fmt.Errorf("rule %q: %w", r.name, err)
		}
	}
	return d.SetSetting("intercept_default_rules_v2", "done")
}

// deleteEndpointPathPattern catches delete endpoints reached with GET or POST,
// which the v1 method rules miss. The verb must be followed by a separator, so
// /delivery, /details, /delta and /delegate stay out while /deleteAll,
// /delete_user and /delete-user match. destroy is repeated here because the v1
// path rule allows no suffix. It is a package constant so the regex is testable
// without a database.
const deleteEndpointPathPattern = `(?i)/(?:(?:delete|remove|unlink|erase|destroy)[-\w]*|del)(?:[/?#"'\s]|$)`

// seedDefaultInterceptRulesV3 adds the delete-endpoint path rule under its own
// flag, so it also lands where v1/v2 already ran.
func (d *DB) seedDefaultInterceptRulesV3() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v3"); v == "done" {
		return nil
	}
	const name = "[built-in] Delete-style endpoint paths"
	if _, err := d.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
SELECT $1, true, 80, 'tool_input', 'regex', $2, 'ask', $3, false, 60, 'deny'
WHERE NOT EXISTS (SELECT 1 FROM intercept_rules WHERE name = $1)`,
		name,
		deleteEndpointPathPattern,
		"Calling delete-style endpoints requires operator approval (/delete /remove /unlink /erase etc.), regardless of the HTTP method, because GET/POST delete endpoints can still delete target data",
	); err != nil {
		return fmt.Errorf("rule %q: %w", name, err)
	}
	return d.SetSetting("intercept_default_rules_v3", "done")
}

// seedDefaultInterceptRulesV4 downgrades the two path-heuristic built-in rules
// from deny to ask on upgraded databases while preserving custom user edits.
func (d *DB) seedDefaultInterceptRulesV4() error {
	if v, _, _ := d.GetSetting("intercept_default_rules_v4_ask_paths"); v == "done" {
		return nil
	}
	if _, err := d.Exec(`
UPDATE intercept_rules
SET action = 'ask'
WHERE name IN ('[built-in] Bulk clear / wipe endpoint paths', '[built-in] Delete-style endpoint paths')
  AND action = 'deny'`); err != nil {
		return fmt.Errorf("downgrade path intercept rules to ask: %w", err)
	}
	return d.SetSetting("intercept_default_rules_v4_ask_paths", "done")
}

// bulkClearEndpointPathPatternV1 is the legacy Rule #17 regex retained only to
// match untouched built-in rows during the v5 upgrade migration.
const bulkClearEndpointPathPatternV1 = `(?i)/(?:clear|wipe|flush|purge|truncate|drop|destroy|factory[-_]reset|reset[-_]all)(?:[/?#"'\s]|$)`

// bulkClearEndpointPathPattern catches destructive wipe/flush/purge/truncate/
// drop/destroy/reset endpoints on any path and /clear except benign logout
// paths (/auth/clear, /session/clear, /sessions/clear). Written without
// lookbehind for Go RE2 linear-time compatibility.
const bulkClearEndpointPathPattern = `(?i)(?:/(?:wipe|flush|purge|truncate|drop|destroy|factory[-_]reset|reset[-_]all)|(?:^|[^a-z0-9_-])(?:|[b-rt-z0-9_-][a-z0-9_-]*|a(?:|[a-tv-z0-9_-][a-z0-9_-]*|u(?:|[a-su-z0-9_-][a-z0-9_-]*|t(?:|[a-gi-z0-9_-][a-z0-9_-]*|h[a-z0-9_-]+)))|s(?:|[a-df-z0-9_-][a-z0-9_-]*|e(?:|[a-rt-z0-9_-][a-z0-9_-]*|s(?:|[a-rt-z0-9_-][a-z0-9_-]*|s(?:|[a-hj-z0-9_-][a-z0-9_-]*|i(?:|[a-np-z0-9_-][a-z0-9_-]*|o(?:|[a-mo-z0-9_-][a-z0-9_-]*|n(?:[a-rt-z0-9_-][a-z0-9_-]*|s[a-z0-9_-]+))))))))/clear)(?:[/?#"'\s]|$)`

// seedDefaultInterceptRulesV5 narrows untouched built-in Rule #17 on upgraded
// databases so read-only /auth/clear and /session/clear logout paths do not
// false-trigger, while preserving custom user patterns.
func (d *DB) seedDefaultInterceptRulesV5() error {
	const flag = "intercept_default_rules_v5_narrow_clear"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	if _, err := d.Exec(`
UPDATE intercept_rules
SET pattern = $1
WHERE name = '[built-in] Bulk clear / wipe endpoint paths'
  AND pattern = $2`, bulkClearEndpointPathPattern, bulkClearEndpointPathPatternV1); err != nil {
		return fmt.Errorf("narrow bulk clear intercept rule: %w", err)
	}
	return d.SetSetting(flag, "done")
}
