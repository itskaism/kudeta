// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// LLMUsage is one always-on metering row for an LLM completion call. It stores
// attribution and token counts only — never prompt or response content — and is
// written for failures as well as successes, so spend stays accountable across
// interrupted runs. llm_records holds the optional full debug bodies.
type LLMUsage struct {
	TaskID        string `json:"task_id"`
	ExplorationID int64  `json:"exploration_id"`
	Worker        string `json:"worker"`
	Model         string `json:"model"`
	ProfileName   string `json:"profile_name"`
	LatencyMs     int    `json:"latency_ms"`
	InputTokens   int    `json:"input_tokens"`
	OutputTokens  int    `json:"output_tokens"`
	CacheRead     int    `json:"cache_read"`
	CacheWrite    int    `json:"cache_write"`
	Status        string `json:"status"`
}

const llmUsageSchema = `
CREATE TABLE IF NOT EXISTS llm_usage (
    id             BIGSERIAL PRIMARY KEY,
    ts             TIMESTAMPTZ NOT NULL DEFAULT now(),
    task_id        TEXT,
    exploration_id BIGINT,
    worker         TEXT,
    model          TEXT,
    profile_name   TEXT,
    latency_ms     INTEGER,
    input_tokens   INTEGER NOT NULL DEFAULT 0,
    output_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_read     INTEGER NOT NULL DEFAULT 0,
    cache_write    INTEGER NOT NULL DEFAULT 0,
    status         TEXT
);
CREATE INDEX IF NOT EXISTS idx_llm_usage_task  ON llm_usage(task_id);
CREATE INDEX IF NOT EXISTS idx_llm_usage_model ON llm_usage(task_id, model);
CREATE INDEX IF NOT EXISTS idx_llm_usage_exp   ON llm_usage(exploration_id);
CREATE INDEX IF NOT EXISTS idx_llm_usage_ts    ON llm_usage(ts DESC);
CREATE INDEX IF NOT EXISTS idx_llm_usage_worker_ts ON llm_usage(worker, ts DESC) WHERE worker = 'judge';
CREATE INDEX IF NOT EXISTS idx_llm_usage_task_ts_id ON llm_usage(task_id, ts DESC, id DESC);
`

// EnsureLLMUsageTable creates the ledger table under the schema-migration lock.
func (d *DB) EnsureLLMUsageTable() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := coordinateWithSchemaMigration(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(llmUsageSchema); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertLLMUsage appends one row. Best effort by design: a metering failure must
// not fail the completion that produced it.
func (d *DB) InsertLLMUsage(u *LLMUsage) error {
	var expID any
	if u.ExplorationID > 0 {
		expID = u.ExplorationID
	}
	_, err := d.Exec(`
INSERT INTO llm_usage(task_id, exploration_id, worker, model, profile_name, latency_ms, input_tokens, output_tokens, cache_read, cache_write, status)
VALUES (NULLIF($1,''),$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),$6,$7,$8,$9,$10,$11)`,
		u.TaskID, expID, u.Worker, u.Model, u.ProfileName,
		u.LatencyMs, u.InputTokens, u.OutputTokens, u.CacheRead, u.CacheWrite, u.Status)
	return err
}

// TokenByModel aggregates one task's spend per model, busiest first. An empty
// or NULL model is reported as "(unknown)".
func (d *DB) TokenByModel(taskID string) ([]ModelTokenStat, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if taskID == "" {
		rows, err = d.Query(`
SELECT COALESCE(NULLIF(model,''),'(unknown)') AS model, COUNT(*),
       COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
       COALESCE(SUM(cache_read),0), COALESCE(SUM(cache_write),0)
FROM llm_usage
WHERE task_id IS NULL OR task_id = ''
GROUP BY COALESCE(NULLIF(model,''),'(unknown)')
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC, 1`)
	} else {
		rows, err = d.Query(`
SELECT COALESCE(NULLIF(model,''),'(unknown)') AS model, COUNT(*),
       COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
       COALESCE(SUM(cache_read),0), COALESCE(SUM(cache_write),0)
FROM llm_usage
WHERE task_id = $1
GROUP BY COALESCE(NULLIF(model,''),'(unknown)')
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC, 1`, taskID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelTokenStat{}
	for rows.Next() {
		var m ModelTokenStat
		if err := rows.Scan(&m.Model, &m.Calls, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ProfileUsage is one profile's global spend. CostEur stays nil unless the
// profile has at least one non-zero price.
type ProfileUsage struct {
	ProfileName      string   `json:"profile_name"`
	Calls            int      `json:"calls"`
	Tasks            int      `json:"tasks"`
	InputTokens      int      `json:"input_tokens"`
	OutputTokens     int      `json:"output_tokens"`
	CacheReadTokens  int      `json:"cache_read_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	CostEur          *float64 `json:"cost_eur,omitempty"`
}

// UsageByProfile aggregates the whole ledger by profile name and folds in
// archived task buckets. Results are ordered by total tokens, then name.
func (d *DB) UsageByProfile() ([]ProfileUsage, error) {
	rows, err := d.Query(`
SELECT COALESCE(profile_name,'') AS profile_name, COUNT(*),
       COUNT(DISTINCT task_id),
       COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
       COALESCE(SUM(cache_read),0), COALESCE(SUM(cache_write),0)
FROM llm_usage
GROUP BY COALESCE(profile_name,'')
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byName := map[string]ProfileUsage{}
	for rows.Next() {
		var p ProfileUsage
		if err := rows.Scan(&p.ProfileName, &p.Calls, &p.Tasks,
			&p.InputTokens, &p.OutputTokens, &p.CacheReadTokens, &p.CacheWriteTokens); err != nil {
			return nil, err
		}
		byName[p.ProfileName] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	archived, err := d.archivedTaskAggregates()
	if err != nil {
		return nil, err
	}
	for _, aggregate := range archived {
		for _, cold := range aggregate.TokenProfiles {
			current := byName[cold.ProfileName]
			current.ProfileName = cold.ProfileName
			current.Calls += cold.Calls
			current.Tasks += cold.Tasks
			current.InputTokens += cold.InputTokens
			current.OutputTokens += cold.OutputTokens
			current.CacheReadTokens += cold.CacheReadTokens
			current.CacheWriteTokens += cold.CacheWriteTokens
			byName[cold.ProfileName] = current
		}
	}

	out := make([]ProfileUsage, 0, len(byName))
	for _, current := range byName {
		out = append(out, current)
	}
	if err := applyCostEur(d, out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		left := out[i].InputTokens + out[i].OutputTokens
		right := out[j].InputTokens + out[j].OutputTokens
		if left != right {
			return left > right
		}
		return out[i].ProfileName < out[j].ProfileName
	})
	return out, nil
}

// ProfileDayUsage is one profile's token bucket on one UTC day; ts is the call
// time, not the task creation time.
type ProfileDayUsage struct {
	ProfileName     string `json:"profile_name"`
	Date            string `json:"date"`
	InputTokens     int    `json:"input_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
}

// UsageDaily returns per-profile daily buckets over the trailing window
// (default 365 days), including archived buckets inside that window.
func (d *DB) UsageDaily(days int) ([]ProfileDayUsage, error) {
	if days <= 0 {
		days = 365
	}
	rows, err := d.Query(`
SELECT COALESCE(profile_name,'') AS profile_name,
       to_char(ts AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
       COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read),0)
FROM llm_usage
WHERE ts >= now() - ($1 * interval '1 day')
GROUP BY COALESCE(profile_name,''), to_char(ts AT TIME ZONE 'UTC', 'YYYY-MM-DD')
ORDER BY 2`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byKey := map[string]ProfileDayUsage{}
	for rows.Next() {
		var p ProfileDayUsage
		if err := rows.Scan(&p.ProfileName, &p.Date, &p.InputTokens, &p.OutputTokens, &p.CacheReadTokens); err != nil {
			return nil, err
		}
		byKey[p.ProfileName+"\x00"+p.Date] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	archived, err := d.archivedTaskAggregates()
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02")
	for _, aggregate := range archived {
		for _, cold := range aggregate.TokenDaily {
			if cold.Date < cutoff {
				continue
			}
			key := cold.ProfileName + "\x00" + cold.Date
			current := byKey[key]
			current.ProfileName = cold.ProfileName
			current.Date = cold.Date
			current.InputTokens += cold.InputTokens
			current.OutputTokens += cold.OutputTokens
			current.CacheReadTokens += cold.CacheReadTokens
			byKey[key] = current
		}
	}

	out := make([]ProfileDayUsage, 0, len(byKey))
	for _, current := range byKey {
		out = append(out, current)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].ProfileName < out[j].ProfileName
	})
	return out, nil
}

// JudgeDayUsage is one day of fallback-judge spend.
type JudgeDayUsage struct {
	Date         string `json:"date"`
	Calls        int    `json:"calls"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
}

// JudgeUsage is the judge's all-time totals plus a bounded daily series.
type JudgeUsage struct {
	Calls            int             `json:"calls"`
	InputTokens      int             `json:"input_tokens"`
	OutputTokens     int             `json:"output_tokens"`
	CacheReadTokens  int             `json:"cache_read_tokens"`
	CacheWriteTokens int             `json:"cache_write_tokens"`
	Daily            []JudgeDayUsage `json:"daily"`
}

// JudgeUsageStats returns worker='judge' totals over all time and a daily
// series over the trailing window (default 30 days). The window bounds only the
// series.
func (d *DB) JudgeUsageStats(days int) (JudgeUsage, error) {
	if days <= 0 {
		days = 30
	}
	var u JudgeUsage
	err := d.QueryRow(`
SELECT COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
       COALESCE(SUM(cache_read),0), COALESCE(SUM(cache_write),0)
FROM llm_usage
WHERE worker = 'judge'`).Scan(&u.Calls, &u.InputTokens, &u.OutputTokens,
		&u.CacheReadTokens, &u.CacheWriteTokens)
	if err != nil {
		return JudgeUsage{}, err
	}
	rows, err := d.Query(`
SELECT to_char(ts AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
       COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0)
FROM llm_usage
WHERE worker = 'judge' AND ts >= now() - ($1 * interval '1 day')
GROUP BY day
ORDER BY day`, days)
	if err != nil {
		return JudgeUsage{}, err
	}
	defer rows.Close()
	u.Daily = []JudgeDayUsage{}
	for rows.Next() {
		var day JudgeDayUsage
		if err := rows.Scan(&day.Date, &day.Calls, &day.InputTokens, &day.OutputTokens); err != nil {
			return JudgeUsage{}, err
		}
		u.Daily = append(u.Daily, day)
	}
	if err := rows.Err(); err != nil {
		return JudgeUsage{}, err
	}
	return u, nil
}

// NormalizeUsageRole maps a specific llm_usage.worker value (such as
// "worker:Worker-67", "Worker-12", "main", or "judge") to its canonical role.
func NormalizeUsageRole(worker string) string {
	w := strings.TrimSpace(worker)
	if w == "" {
		return "(unknown)"
	}
	if strings.HasPrefix(w, "worker:") || isLegacyWorkerName(w) {
		return "worker"
	}
	if w == "main" {
		return "mainagent"
	}
	if role, _, ok := strings.Cut(w, ":"); ok && role != "" {
		return role
	}
	return w
}

func isLegacyWorkerName(s string) bool {
	if !strings.HasPrefix(s, "Worker-") || len(s) == len("Worker-") {
		return false
	}
	for i := len("Worker-"); i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// RoleUsage aggregates llm_usage spend and latency at the role level so
// per-worker labels ("worker:Worker-67") roll up cleanly under "worker" while
// preserving "judge", "planner", "retester", and other roles.
type RoleUsage struct {
	Role             string `json:"role"`
	Calls            int    `json:"calls"`
	AvgLatencyMs     int    `json:"avg_latency_ms"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// WorkerUsage aggregates llm_usage spend and latency per specific worker
// identity (for example "worker:Worker-67", "planner", or "judge").
type WorkerUsage struct {
	Worker           string `json:"worker"`
	Role             string `json:"role"`
	Calls            int    `json:"calls"`
	AvgLatencyMs     int    `json:"avg_latency_ms"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

const sqlNormalizeUsageRole = `
CASE
    WHEN COALESCE(NULLIF(btrim(worker), ''), '') = '' THEN '(unknown)'
    WHEN btrim(worker) LIKE 'worker:%' OR btrim(worker) ~ '^Worker-[0-9]+$' THEN 'worker'
    WHEN btrim(worker) = 'main' THEN 'mainagent'
    ELSE split_part(btrim(worker), ':', 1)
END`

// UsageByRole aggregates llm_usage by canonical role. An empty taskID queries
// all rows; a non-empty taskID filters to that task.
func (d *DB) UsageByRole(taskID string) ([]RoleUsage, error) {
	var (
		rows *sql.Rows
		err  error
	)
	query := `
SELECT ` + sqlNormalizeUsageRole + ` AS role,
       COUNT(*),
       COALESCE(ROUND(AVG(latency_ms))::int, 0),
       COALESCE(SUM(input_tokens), 0),
       COALESCE(SUM(output_tokens), 0),
       COALESCE(SUM(cache_read), 0),
       COALESCE(SUM(cache_write), 0)
FROM llm_usage`
	if taskID != "" {
		rows, err = d.Query(query+`
WHERE task_id = $1
GROUP BY 1
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC, 1`, taskID)
	} else {
		rows, err = d.Query(query + `
GROUP BY 1
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC, 1`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoleUsage{}
	for rows.Next() {
		var r RoleUsage
		if err := rows.Scan(&r.Role, &r.Calls, &r.AvgLatencyMs,
			&r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UsageByWorker aggregates llm_usage by specific worker label. An empty taskID
// queries all rows; a non-empty taskID filters to that task.
func (d *DB) UsageByWorker(taskID string) ([]WorkerUsage, error) {
	var (
		rows *sql.Rows
		err  error
	)
	query := `
SELECT COALESCE(NULLIF(btrim(worker), ''), '(unknown)') AS worker,
       COUNT(*),
       COALESCE(ROUND(AVG(latency_ms))::int, 0),
       COALESCE(SUM(input_tokens), 0),
       COALESCE(SUM(output_tokens), 0),
       COALESCE(SUM(cache_read), 0),
       COALESCE(SUM(cache_write), 0)
FROM llm_usage`
	if taskID != "" {
		rows, err = d.Query(query+`
WHERE task_id = $1
GROUP BY 1
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC, 1`, taskID)
	} else {
		rows, err = d.Query(query + `
GROUP BY 1
ORDER BY SUM(input_tokens) + SUM(output_tokens) DESC, 1`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkerUsage{}
	for rows.Next() {
		var w WorkerUsage
		if err := rows.Scan(&w.Worker, &w.Calls, &w.AvgLatencyMs,
			&w.InputTokens, &w.OutputTokens, &w.CacheReadTokens, &w.CacheWriteTokens); err != nil {
			return nil, err
		}
		if w.Worker == "(unknown)" {
			w.Role = "(unknown)"
		} else {
			w.Role = NormalizeUsageRole(w.Worker)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// TaskLLMTelemetry holds the newest metered LLM call snapshot for one task,
// used to estimate live context window fill and prompt-cache warmth.
type TaskLLMTelemetry struct {
	LastInputTokens int       `json:"last_input_tokens"`
	LastCacheRead   int       `json:"last_cache_read"`
	LastCacheWrite  int       `json:"last_cache_write"`
	LastModel       string    `json:"last_model"`
	LastProfileName string    `json:"last_profile_name"`
	LastLLMAt       time.Time `json:"last_llm_at"`
}

// LatestTaskLLMTelemetry returns the most recent successful, non-zero-token
// llm_usage row for taskID, or (nil, nil) when none exists. Primary agent calls
// are preferred over utility/retest workers (compactor, judge, vision, retester),
// falling back to utility/retest rows only when no primary call has been recorded.
func (d *DB) LatestTaskLLMTelemetry(ctx context.Context, taskID string) (*TaskLLMTelemetry, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	queryOne := func(q string) (*TaskLLMTelemetry, error) {
		var tel TaskLLMTelemetry
		err := d.QueryRowContext(ctx, q, taskID).Scan(
			&tel.LastInputTokens,
			&tel.LastCacheRead,
			&tel.LastCacheWrite,
			&tel.LastModel,
			&tel.LastProfileName,
			&tel.LastLLMAt,
		)
		if err != nil {
			return nil, err
		}
		return &tel, nil
	}
	tel, err := queryOne(`
SELECT input_tokens, cache_read, cache_write,
       COALESCE(model, ''), COALESCE(profile_name, ''), ts
FROM llm_usage
WHERE task_id = $1
  AND status = 'ok'
  AND input_tokens > 0
  AND COALESCE(worker, '') NOT IN ('compactor', 'judge', 'vision', 'retester')
ORDER BY ts DESC, id DESC
LIMIT 1`)
	if errors.Is(err, sql.ErrNoRows) {
		tel, err = queryOne(`
SELECT input_tokens, cache_read, cache_write,
       COALESCE(model, ''), COALESCE(profile_name, ''), ts
FROM llm_usage
WHERE task_id = $1
  AND status = 'ok'
  AND input_tokens > 0
ORDER BY ts DESC, id DESC
LIMIT 1`)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return nil, nil
		}
		return nil, err
	}
	return tel, nil
}

// ParseExpID converts the exploration segment of a session key into an id, or 0
// when the segment is absent, non-numeric or negative.
func ParseExpID(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// applyCostEur prices each bucket from the first llm_profiles row with its name.
// Input counters include cached tokens, so only the fresh remainder is billed at
// the input price; the remainder is clamped at zero for disjoint gateways.
func applyCostEur(d *DB, out []ProfileUsage) error {
	rows, err := d.Query(`SELECT name, COALESCE(price_input_per_m,0), COALESCE(price_output_per_m,0), COALESCE(price_cache_read_per_m,0), COALESCE(price_cache_write_per_m,0) FROM llm_profiles`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type prices struct{ in, out, cacheRead, cacheWrite float64 }
	byName := map[string]prices{}
	for rows.Next() {
		var name string
		var pr prices
		if err := rows.Scan(&name, &pr.in, &pr.out, &pr.cacheRead, &pr.cacheWrite); err != nil {
			return err
		}
		if _, seen := byName[name]; !seen {
			byName[name] = pr
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for i := range out {
		pr, ok := byName[out[i].ProfileName]
		if !ok || (pr.in == 0 && pr.out == 0 && pr.cacheRead == 0 && pr.cacheWrite == 0) {
			continue
		}
		fresh := out[i].InputTokens - out[i].CacheReadTokens
		if fresh < 0 {
			fresh = 0
		}
		cost := float64(fresh)/1e6*pr.in + float64(out[i].OutputTokens)/1e6*pr.out +
			float64(out[i].CacheReadTokens)/1e6*pr.cacheRead +
			float64(out[i].CacheWriteTokens)/1e6*pr.cacheWrite
		out[i].CostEur = &cost
	}
	return nil
}
