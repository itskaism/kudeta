// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Task is one row of the task registry. Every task has exactly one exploration.
type Task struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	CategoryID    *int64     `json:"category_id,omitempty"`
	CategoryName  string     `json:"category_name,omitempty"`
	Pinned        bool       `json:"pinned"`
	PinnedAt      *time.Time `json:"pinned_at,omitempty"`
	Description   string     `json:"description"`
	Goal          string     `json:"goal"`
	ExplorationID int64      `json:"exploration_id"`
	Status        string     `json:"status"`
	Paused        bool       `json:"paused"`
	Queued        bool       `json:"queued"`
	QueuedAt      *time.Time `json:"queued_at,omitempty"`
	QueueMode     string     `json:"queue_mode,omitempty"`
	LLMProfileID  *int64     `json:"llm_profile_id,omitempty"`
	// LLMProfileID mirrors ActiveLLMProfileID for clients that still send one
	// profile id; LLMProfileIDs is the ordered chain.
	LLMProfileIDs        []int64    `json:"llm_profile_ids,omitempty"`
	ActiveLLMProfileID   *int64     `json:"active_llm_profile_id,omitempty"`
	LLMChainRevision     int64      `json:"-"`
	LLMFailoverState     string     `json:"llm_failover_state,omitempty"`
	LLMFailoverReason    string     `json:"llm_failover_reason,omitempty"`
	LLMRotate            bool       `json:"llm_rotate"`
	SourceTaskIDs        []int64    `json:"source_task_ids,omitempty"`
	CompanyIDs           []int64    `json:"company_ids,omitempty"`
	ParentRef            string     `json:"parent_ref,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	CompletedAt          *time.Time `json:"completed_at,omitempty"`
	TimeoutSeconds       int        `json:"timeout_seconds"`
	FirstRunAt           *time.Time `json:"first_run_at,omitempty"`
	DeadlineAt           *time.Time `json:"deadline_at,omitempty"`
	PlanHeartbeatSeconds int        `json:"plan_heartbeat_seconds"`
	PlanQuietMode        bool       `json:"plan_quiet_mode"`
	CoverageEnabled      bool       `json:"coverage_enabled"`
	CreatedBy            string     `json:"created_by,omitempty"`
}

// TaskDeleteResult counts related rows cleaned up by a cascade delete.
type TaskDeleteResult struct {
	AssetsDeleted     int64
	AssetsDetached    int64
	FindingsDeleted   int64
	LLMRecordsDeleted int64
}

// TaskDeletePreparation is handed to a prepare callback while the deletion
// transaction holds its exclusion locks.
type TaskDeletePreparation struct {
	ExplorationID int64
	TrafficHosts  []string
}

// IsTerminal reports whether status is a finished state.
func IsTerminal(status string) bool {
	switch status {
	case "done", "failed", "timeout":
		return true
	}
	return false
}

// MinPlanHeartbeatSeconds is the floor (and default) for the planner heartbeat.
const MinPlanHeartbeatSeconds = 600

// MaxTaskSourceCount caps direct inherited-context sources per task.
const MaxTaskSourceCount = 8

// MaxTaskCompanyCount caps company asset scopes per task.
const MaxTaskCompanyCount = 32

const taskCompanyAssetSource = "company"

var (
	ErrTaskCompanyIDsInvalid = errors.New("invalid task company ids")
	ErrTaskCompanyNotFound   = errors.New("task company not found")
)

// NormalizeTaskCompanyIDs validates company ids and drops duplicates, keeping
// the first occurrence order.
func NormalizeTaskCompanyIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	limit := len(ids)
	if limit > MaxTaskCompanyCount {
		limit = MaxTaskCompanyCount
	}
	seen := make(map[int64]struct{}, limit)
	out := make([]int64, 0, limit)
	for _, id := range ids {
		if id <= 0 {
			return nil, fmt.Errorf("%w: company id must be positive", ErrTaskCompanyIDsInvalid)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
		if len(out) > MaxTaskCompanyCount {
			return nil, fmt.Errorf("%w: got more than %d unique companies", ErrTaskCompanyIDsInvalid, MaxTaskCompanyCount)
		}
	}
	return out, nil
}

func heartbeatFloor(seconds int) int {
	if seconds < MinPlanHeartbeatSeconds {
		return MinPlanHeartbeatSeconds
	}
	return seconds
}

// TaskCreateOptions carries the data committed atomically with the create.
type TaskCreateOptions struct {
	Name                 string
	CategoryID           *int64
	SourceTaskIDs        []int64
	CompanyIDs           []int64
	LLMProfileIDs        []int64
	TimeoutSeconds       int
	PlanHeartbeatSeconds int
	// Nil switches take their default (quiet mode on, coverage on, rotation off).
	PlanQuietMode   *bool
	CoverageEnabled *bool
	InterceptRules  []TaskInterceptRuleInput
	LLMRotate       *bool
}

// CreateTask creates an exploration and a task in one transaction. A non-nil
// profile is passed through as a one-entry chain.
func (d *DB) CreateTask(description, goal string, llmProfileID *int64, timeoutSeconds, planHeartbeatSeconds int) (*Task, error) {
	var chain []int64
	if llmProfileID != nil {
		chain = []int64{*llmProfileID}
	}
	return d.CreateTaskWithOptions(description, goal, TaskCreateOptions{
		LLMProfileIDs:        chain,
		TimeoutSeconds:       timeoutSeconds,
		PlanHeartbeatSeconds: planHeartbeatSeconds,
	})
}

// CreateTaskWithOptions creates the exploration, origin node, task, source
// relations, company snapshot, LLM chain and intercept rules atomically.
func (d *DB) CreateTaskWithOptions(description, goal string, opts TaskCreateOptions) (*Task, error) {
	if len(opts.SourceTaskIDs) > MaxTaskSourceCount {
		return nil, fmt.Errorf("too many source tasks: got %d, maximum is %d", len(opts.SourceTaskIDs), MaxTaskSourceCount)
	}
	companies, err := NormalizeTaskCompanyIDs(opts.CompanyIDs)
	if err != nil {
		return nil, err
	}
	opts.CompanyIDs = companies

	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var expID int64
	err = tx.QueryRow(`INSERT INTO explorations(description, goal) VALUES ($1,$2) RETURNING id`, description, goal).Scan(&expID)
	if err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{
		"summary":     "Task origin: " + description + "; Goal: " + goal,
		"description": description,
		"goal":        goal,
	})
	if _, err := tx.Exec(`INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1,'fact',$2,0,'origin','system')`, expID, string(payload)); err != nil {
		return nil, err
	}

	if opts.TimeoutSeconds < 0 {
		opts.TimeoutSeconds = 0
	}
	opts.PlanHeartbeatSeconds = heartbeatFloor(opts.PlanHeartbeatSeconds)
	coverage := opts.CoverageEnabled == nil || *opts.CoverageEnabled

	var categoryName string
	if opts.CategoryID != nil {
		if *opts.CategoryID <= 0 {
			return nil, fmt.Errorf("%w: category id must be positive", ErrTaskCategoryInvalid)
		}
		if err := tx.QueryRow(`SELECT name FROM task_categories WHERE id=$1`, *opts.CategoryID).Scan(&categoryName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrTaskCategoryNotFound
			}
			return nil, err
		}
	}

	var active *int64
	if len(opts.LLMProfileIDs) > 0 {
		first := opts.LLMProfileIDs[0]
		active = &first
	}
	quiet := true
	if opts.PlanQuietMode != nil {
		quiet = *opts.PlanQuietMode
	}
	rotate := false
	if opts.LLMRotate != nil {
		rotate = *opts.LLMRotate
	}

	task := &Task{
		Name: opts.Name, CategoryID: opts.CategoryID, CategoryName: categoryName,
		Description: description, Goal: goal, ExplorationID: expID,
		LLMProfileID: active, ActiveLLMProfileID: active,
		LLMProfileIDs:        append([]int64(nil), opts.LLMProfileIDs...),
		SourceTaskIDs:        append([]int64(nil), opts.SourceTaskIDs...),
		CompanyIDs:           append([]int64(nil), opts.CompanyIDs...),
		TimeoutSeconds:       opts.TimeoutSeconds,
		PlanHeartbeatSeconds: opts.PlanHeartbeatSeconds,
		PlanQuietMode:        quiet,
		CoverageEnabled:      coverage,
	}
	err = tx.QueryRow(`INSERT INTO tasks(name, category_id, description, goal, exploration_id,
 llm_profile_id, active_llm_profile_id, timeout_seconds, plan_heartbeat_seconds,
 plan_quiet_mode, coverage_enabled, llm_rotate)
VALUES ($1,$2,$3,$4,$5,$6,$6,$7,$8,$9,$10,$11)
RETURNING id, status, paused, created_at`,
		opts.Name, opts.CategoryID, description, goal, expID, active, opts.TimeoutSeconds,
		opts.PlanHeartbeatSeconds, quiet, coverage, rotate).
		Scan(&task.ID, &task.Status, &task.Paused, &task.CreatedAt)
	if err != nil {
		return nil, err
	}
	if err := insertTaskRelations(tx, task.ID, opts.SourceTaskIDs); err != nil {
		return nil, err
	}
	if err := insertTaskCompanies(tx, task.ID, opts.CompanyIDs); err != nil {
		return nil, err
	}
	if err := insertTaskLLMProfiles(tx, task.ID, opts.LLMProfileIDs); err != nil {
		return nil, err
	}
	if err := insertTaskInterceptRules(tx, task.ID, opts.InterceptRules); err != nil {
		return nil, err
	}
	task.LLMFailoverState = "ready"
	if len(opts.LLMProfileIDs) == 0 {
		task.LLMFailoverState = "default"
	}
	return task, tx.Commit()
}

func insertTaskRelations(tx *sql.Tx, taskID int64, sourceIDs []int64) error {
	seen := make(map[int64]bool, len(sourceIDs))
	for _, sourceID := range sourceIDs {
		if sourceID <= 0 || sourceID == taskID || seen[sourceID] {
			return fmt.Errorf("invalid or duplicate source task id %d", sourceID)
		}
		seen[sourceID] = true
		res, err := tx.Exec(`INSERT INTO task_relations(task_id, source_task_id)
SELECT $1, id FROM tasks WHERE id=$2 AND deleted_at IS NULL`, taskID, sourceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("source task %d not found", sourceID)
		}
	}
	return nil
}

func insertTaskLLMProfiles(tx *sql.Tx, taskID int64, profileIDs []int64) error {
	seen := make(map[int64]bool, len(profileIDs))
	for position, profileID := range profileIDs {
		if profileID <= 0 || seen[profileID] {
			return fmt.Errorf("invalid or duplicate LLM profile id %d", profileID)
		}
		seen[profileID] = true
		if _, err := tx.Exec(`INSERT INTO task_llm_profiles(task_id, profile_id, position)
VALUES ($1,$2,$3)`, taskID, profileID, position); err != nil {
			return err
		}
	}
	return nil
}

func insertTaskCompanies(tx *sql.Tx, taskID int64, companyIDs []int64) error {
	if len(companyIDs) == 0 {
		return nil
	}
	if err := lockCompanyScopeMutation(tx); err != nil {
		return err
	}
	var inserted int
	err := tx.QueryRow(`
WITH wanted AS (
    SELECT company_id, position
    FROM unnest($2::bigint[]) WITH ORDINALITY AS rows(company_id, position)
), created AS (
    INSERT INTO task_scope(task_id, kind, company_id, source, reason)
    SELECT $1, 'company', company.id, 'manual', 'associated with company at task creation'
    FROM wanted
    JOIN companies company ON company.id=wanted.company_id
    ORDER BY wanted.position
    RETURNING company_id
)
SELECT count(*) FROM created`, taskID, companyIDs).Scan(&inserted)
	if err != nil {
		return err
	}
	if inserted != len(companyIDs) {
		return fmt.Errorf("%w: one or more companies do not exist", ErrTaskCompanyNotFound)
	}
	// The task_ids update fires sync_task_asset_links, so the provenance upsert
	// runs afterwards to keep the company summary authoritative.
	if _, err := tx.Exec(`
UPDATE assets
SET task_ids=CASE WHEN $1=ANY(task_ids) THEN task_ids ELSE array_append(task_ids, $1) END
WHERE company_id=ANY($2::bigint[])`, taskID, companyIDs); err != nil {
		return err
	}
	_, err = tx.Exec(`
INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
SELECT $1, asset.id, $3, 'associated with company at task creation: ' || company.name
FROM assets asset
JOIN companies company ON company.id=asset.company_id
WHERE asset.company_id=ANY($2::bigint[]) AND $1=ANY(asset.task_ids)
ON CONFLICT (task_id, asset_id) DO UPDATE
SET source=EXCLUDED.source, source_summary=EXCLUDED.source_summary, source_node_id=NULL`,
		taskID, companyIDs, taskCompanyAssetSource)
	return err
}

const taskCols = `id, COALESCE(name,''), category_id,
COALESCE((SELECT name FROM task_categories WHERE id=tasks.category_id),''),
description, goal, exploration_id, status, paused, queued, queued_at,
COALESCE(queue_mode,''), llm_profile_id, active_llm_profile_id,
COALESCE(parent_ref,''), pinned_at, created_at, completed_at,
COALESCE(timeout_seconds,0), COALESCE(plan_heartbeat_seconds,300),
COALESCE(plan_quiet_mode,true), COALESCE(coverage_enabled,true),
COALESCE(llm_rotate,false), first_run_at, deadline_at, COALESCE(created_by,'')`

func scanTask(row interface{ Scan(...any) error }) (*Task, error) {
	task := &Task{}
	err := row.Scan(
		&task.ID, &task.Name, &task.CategoryID, &task.CategoryName, &task.Description,
		&task.Goal, &task.ExplorationID, &task.Status, &task.Paused, &task.Queued,
		&task.QueuedAt, &task.QueueMode, &task.LLMProfileID, &task.ActiveLLMProfileID,
		&task.ParentRef, &task.PinnedAt, &task.CreatedAt, &task.CompletedAt,
		&task.TimeoutSeconds, &task.PlanHeartbeatSeconds, &task.PlanQuietMode,
		&task.CoverageEnabled, &task.LLMRotate, &task.FirstRunAt, &task.DeadlineAt,
		&task.CreatedBy,
	)
	if err != nil {
		return nil, err
	}
	task.Pinned = task.PinnedAt != nil
	return task, nil
}

// SetTaskCreatedBy records the operator username behind a task.
func (d *DB) SetTaskCreatedBy(id, username string) error {
	taskID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	_, err = d.Exec(`UPDATE tasks SET created_by=NULLIF($2,'') WHERE id=$1`, taskID, username)
	return err
}

// SetParentRef stores the spawning parent task id, or NULL for an empty ref.
func (d *DB) SetParentRef(id int64, parentRef string) error {
	_, err := d.Exec(`UPDATE tasks SET parent_ref=NULLIF($2,'') WHERE id=$1`, id, parentRef)
	return err
}

// ListTasks returns alive tasks, pinned first, then newest id first.
func (d *DB) ListTasks() ([]*Task, error) {
	rows, err := d.Query(`SELECT ` + taskCols + ` FROM tasks WHERE deleted_at IS NULL
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, id DESC`)
	if err != nil {
		return nil, err
	}
	var tasks []*Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if err := d.hydrateTasksContext(tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

// TaskPatch updates descriptive metadata without touching execution state.
type TaskPatch struct {
	Name          *string
	Pinned        *bool
	PlanQuietMode *bool
}

// UpdateTask applies the non-nil patch fields and returns the fresh row.
func (d *DB) UpdateTask(id int64, patch TaskPatch) (*Task, error) {
	task, err := scanTask(d.QueryRow(`UPDATE tasks SET
 name = CASE WHEN $2::boolean THEN $3 ELSE name END,
 pinned_at = CASE
   WHEN $4::boolean IS NULL THEN pinned_at
   WHEN $4::boolean THEN COALESCE(pinned_at, now())
   ELSE NULL
 END,
 plan_quiet_mode = CASE WHEN $5::boolean THEN $6 ELSE plan_quiet_mode END
WHERE id=$1 AND deleted_at IS NULL
RETURNING `+taskCols, id, patch.Name != nil, patch.Name, patch.Pinned, patch.PlanQuietMode != nil, patch.PlanQuietMode))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return task, nil
}

// GetTask returns one alive task hydrated with its context, nil when absent.
func (d *DB) GetTask(id int64) (*Task, error) {
	task, err := scanTask(d.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id=$1 AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := d.hydrateTaskContext(task); err != nil {
		return nil, err
	}
	return task, nil
}

// SetPaused persists the paused flag alone.
func (d *DB) SetPaused(id int64, paused bool) error {
	_, err := d.Exec(`UPDATE tasks SET paused=$1 WHERE id=$2`, paused, id)
	return err
}

// Enqueue appends a task to the persistent admission queue. Repeating it while
// queued preserves the original position and the stricter bootstrap mode.
func (d *DB) Enqueue(id int64, mode string) error {
	if mode != "bootstrap" && mode != "resume" {
		return fmt.Errorf("invalid queue mode %q", mode)
	}
	_, err := d.Exec(`UPDATE tasks SET
 queued=true,
 queued_at=CASE WHEN queued THEN COALESCE(queued_at, now()) ELSE now() END,
 queue_mode=CASE WHEN queue_mode='bootstrap' OR $2='bootstrap' THEN 'bootstrap' ELSE 'resume' END
WHERE id=$1`, id, mode)
	return err
}

// Dequeue clears the admission hold; clearMode also forgets the startup mode.
func (d *DB) Dequeue(id int64, clearMode bool) error {
	_, err := d.Exec(`UPDATE tasks SET
 queued=false,
 queued_at=NULL,
 queue_mode=CASE WHEN $2 THEN '' ELSE queue_mode END
WHERE id=$1`, id, clearMode)
	return err
}

// SetQueued is the boolean compatibility wrapper around Enqueue/Dequeue.
func (d *DB) SetQueued(id int64, queued bool) error {
	if queued {
		return d.Enqueue(id, "bootstrap")
	}
	return d.Dequeue(id, true)
}

// SetStatus changes lifecycle status and maintains completed_at.
func (d *DB) SetStatus(id int64, status string) error {
	_, err := d.Exec(`UPDATE tasks SET
 status=$1,
 completed_at=CASE WHEN $1 IN ('done','failed','timeout') THEN COALESCE(completed_at, now()) ELSE NULL END
WHERE id=$2`, status, id)
	return err
}

// SetTerminalStatusGuarded wins only against a non-terminal row.
func (d *DB) SetTerminalStatusGuarded(id int64, status string) (bool, error) {
	res, err := d.Exec(`UPDATE tasks SET
 status=$1,
 completed_at=COALESCE(completed_at, now())
WHERE id=$2 AND status NOT IN ('done','failed','timeout')`, status, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// StampFirstRun stamps the first real run and its deadline once.
func (d *DB) StampFirstRun(id int64, timeoutSeconds int) (*time.Time, error) {
	var deadline *time.Time
	err := d.QueryRow(`UPDATE tasks SET
 first_run_at=COALESCE(first_run_at, now()),
 deadline_at=CASE
   WHEN first_run_at IS NOT NULL THEN deadline_at
   WHEN $2 > 0 THEN now() + make_interval(secs => $2)
   ELSE NULL
 END
WHERE id=$1
RETURNING deadline_at`, id, timeoutSeconds).Scan(&deadline)
	return deadline, err
}

// DeleteTask removes the task and its exploration graph, keeping assets.
func (d *DB) DeleteTask(id int64) error {
	_, err := d.DeleteTaskCascade(id, false, false)
	return err
}

// DeleteTaskCascade hard-deletes a task and optionally its exclusive assets,
// findings and LLM records. The LLM-record flag is variadic for compatibility.
func (d *DB) DeleteTaskCascade(id int64, deleteAssets, deleteFindings bool, deleteLLMRecords ...bool) (TaskDeleteResult, error) {
	withRecords := len(deleteLLMRecords) > 0 && deleteLLMRecords[0]
	return d.DeleteTaskCascadePrepared(id, deleteAssets, deleteFindings, withRecords, nil)
}

// DeleteTaskCascadePrepared runs the cascade while optionally staging external
// traffic deletion under the same exclusion locks.
func (d *DB) DeleteTaskCascadePrepared(
	id int64,
	deleteAssets, deleteFindings, deleteLLMRecords bool,
	prepare func(TaskDeletePreparation) error,
) (TaskDeleteResult, error) {
	var result TaskDeleteResult
	tx, err := d.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	var expID int64
	if err := tx.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 FOR UPDATE`, id).Scan(&expID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return result, nil
		}
		return result, err
	}
	if deleteAssets || prepare != nil {
		if _, err := tx.Exec(`LOCK TABLE assets, exploration_anchors IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return result, err
		}
	}
	if prepare != nil {
		hosts, err := hostsForTaskDeletion(tx, id, expID)
		if err != nil {
			return result, err
		}
		if err := prepare(TaskDeletePreparation{ExplorationID: expID, TrafficHosts: hosts}); err != nil {
			return result, err
		}
	}
	if deleteAssets {
		res, err := tx.Exec(`
WITH candidates AS (
  SELECT id FROM assets WHERE task_ids @> ARRAY[$1]::bigint[]
  UNION
  SELECT anchor.asset_id FROM exploration_anchors anchor
  JOIN exploration_nodes node ON node.id=anchor.node_id
  WHERE node.exploration_id=$2
), removable AS (
  SELECT asset.id
  FROM assets asset
  JOIN candidates ON candidates.id=asset.id
  WHERE NOT EXISTS (
    SELECT 1 FROM tasks other
    WHERE other.id<>$1 AND other.deleted_at IS NULL AND other.id=ANY(asset.task_ids)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM exploration_anchors anchor
    JOIN exploration_nodes node ON node.id=anchor.node_id
    JOIN tasks other ON other.exploration_id=node.exploration_id
    WHERE anchor.asset_id=asset.id AND other.id<>$1 AND other.deleted_at IS NULL
  )
)
DELETE FROM assets USING removable WHERE assets.id=removable.id`, id, expID)
		if err != nil {
			return result, err
		}
		result.AssetsDeleted, _ = res.RowsAffected()
		res, err = tx.Exec(`UPDATE assets SET task_ids=array_remove(task_ids,$1) WHERE task_ids @> ARRAY[$1]::bigint[]`, id)
		if err != nil {
			return result, err
		}
		result.AssetsDetached, _ = res.RowsAffected()
	}
	if deleteFindings {
		res, err := tx.Exec(`DELETE FROM findings WHERE task_id=$1`, id)
		if err != nil {
			return result, err
		}
		result.FindingsDeleted, _ = res.RowsAffected()
	}
	if deleteLLMRecords {
		res, err := tx.Exec(`DELETE FROM llm_records WHERE task_id=$1`, strconv.FormatInt(id, 10))
		if err != nil {
			return result, err
		}
		result.LLMRecordsDeleted, _ = res.RowsAffected()
	}
	if _, err := tx.Exec(`DELETE FROM tasks WHERE id=$1`, id); err != nil {
		return result, err
	}
	if _, err := tx.Exec(`DELETE FROM explorations WHERE id=$1`, expID); err != nil {
		return result, err
	}
	return result, tx.Commit()
}
