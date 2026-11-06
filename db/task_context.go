// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const IntentBlockedLLMQuota = "llm_quota_exhausted"

// TaskLLMProfile is one ordered entry of a task's explicit failover chain.
type TaskLLMProfile struct {
	ProfileID   int64      `json:"profile_id"`
	Position    int        `json:"position"`
	Status      string     `json:"status"`
	LastError   string     `json:"last_error,omitempty"`
	ExhaustedAt *time.Time `json:"exhausted_at,omitempty"`
}

// TaskSource is one directly inherited task with its exploration.
type TaskSource struct {
	TaskID        int64
	ExplorationID int64
	Description   string
	Goal          string
	Status        string
}

// TaskLLMTransition is the task-level outcome of exhausting one chain entry.
type TaskLLMTransition struct {
	PreviousProfileID int64
	NextProfileID     *int64
	ChainExhausted    bool
	Advanced          bool
	// Stale marks a result from a chain generation that has been replaced.
	Stale bool
}

func (d *DB) hydrateTaskContext(task *Task) error {
	if task == nil {
		return nil
	}
	legacy, active, revision, chain, err := d.taskLLMContext(task.ID)
	if err != nil {
		return err
	}
	sources, err := d.TaskSourceIDs(task.ID)
	if err != nil {
		return err
	}
	companies, err := d.TaskCompanyIDs(task.ID)
	if err != nil {
		return err
	}
	task.SourceTaskIDs = sources
	task.CompanyIDs = companies
	applyTaskLLMContext(task, legacy, active, revision, chain)
	return nil
}

func applyTaskLLMContext(task *Task, legacy, active *int64, revision int64, chain []TaskLLMProfile) {
	task.LLMProfileID = legacy
	task.ActiveLLMProfileID = active
	task.LLMChainRevision = revision
	task.LLMProfileIDs = make([]int64, 0, len(chain))
	task.LLMFailoverState = "default"
	task.LLMFailoverReason = ""
	var newest *TaskLLMProfile
	activeReady := false
	for index := range chain {
		entry := chain[index]
		task.LLMProfileIDs = append(task.LLMProfileIDs, entry.ProfileID)
		if active != nil && entry.ProfileID == *active && entry.Status == "ready" {
			activeReady = true
		}
		if entry.ExhaustedAt != nil && (newest == nil || entry.ExhaustedAt.After(*newest.ExhaustedAt)) {
			copied := entry
			newest = &copied
		}
	}
	if len(chain) > 0 {
		if activeReady {
			task.LLMFailoverState = "ready"
		} else {
			task.LLMFailoverState = "chain_exhausted"
		}
	}
	if newest != nil {
		task.LLMFailoverReason = newest.LastError
	}
}

type taskBatchContext struct {
	legacy     *int64
	active     *int64
	revision   int64
	chain      []TaskLLMProfile
	sourceIDs  []int64
	companyIDs []int64
}

func (d *DB) hydrateTasksContext(tasks []*Task) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(tasks))
	contexts := make(map[int64]*taskBatchContext, len(tasks))
	byID := make(map[int64]*Task, len(tasks))
	for _, task := range tasks {
		if task == nil {
			continue
		}
		ids = append(ids, task.ID)
		contexts[task.ID] = &taskBatchContext{}
		byID[task.ID] = task
	}
	if len(ids) == 0 {
		return nil
	}

	rows, err := d.Query(`
SELECT task.id, task.llm_profile_id, task.active_llm_profile_id, task.llm_chain_revision,
       entry.profile_id, entry.position, entry.status, COALESCE(entry.last_error,''), entry.exhausted_at
FROM tasks task
LEFT JOIN task_llm_profiles entry ON entry.task_id=task.id
WHERE task.id=ANY($1::bigint[])
ORDER BY task.id, entry.position NULLS LAST`, ids)
	if err != nil {
		return err
	}
	if err := collectTaskChains(rows, contexts); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	rows, err = d.Query(`
SELECT task_id, source_task_id FROM task_relations
WHERE task_id=ANY($1::bigint[])
ORDER BY task_id, created_at, source_task_id`, ids)
	if err != nil {
		return err
	}
	if err := collectIDPairs(rows, func(taskID, sourceID int64) {
		if context := contexts[taskID]; context != nil {
			context.sourceIDs = append(context.sourceIDs, sourceID)
		}
	}); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	rows, err = d.Query(`
SELECT task_id, company_id FROM task_scope
WHERE task_id=ANY($1::bigint[]) AND kind='company' AND company_id IS NOT NULL
ORDER BY task_id, id`, ids)
	if err != nil {
		return err
	}
	if err := collectIDPairs(rows, func(taskID, companyID int64) {
		if context := contexts[taskID]; context != nil {
			context.companyIDs = append(context.companyIDs, companyID)
		}
	}); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for id, context := range contexts {
		task := byID[id]
		task.SourceTaskIDs = context.sourceIDs
		task.CompanyIDs = context.companyIDs
		applyTaskLLMContext(task, context.legacy, context.active, context.revision, context.chain)
	}
	return nil
}

func collectTaskChains(rows *sql.Rows, contexts map[int64]*taskBatchContext) error {
	for rows.Next() {
		var taskID, revision int64
		var legacy, active, profileID, position sql.NullInt64
		var status, lastError sql.NullString
		var exhaustedAt sql.NullTime
		if err := rows.Scan(&taskID, &legacy, &active, &revision, &profileID, &position,
			&status, &lastError, &exhaustedAt); err != nil {
			return err
		}
		context := contexts[taskID]
		if context == nil {
			continue
		}
		context.revision = revision
		if legacy.Valid {
			value := legacy.Int64
			context.legacy = &value
		}
		if active.Valid {
			value := active.Int64
			context.active = &value
		}
		if !profileID.Valid {
			continue
		}
		entry := TaskLLMProfile{
			ProfileID: profileID.Int64,
			Position:  int(position.Int64),
			Status:    status.String,
			LastError: lastError.String,
		}
		if exhaustedAt.Valid {
			value := exhaustedAt.Time
			entry.ExhaustedAt = &value
		}
		context.chain = append(context.chain, entry)
	}
	return rows.Err()
}

func collectIDPairs(rows *sql.Rows, add func(first, second int64)) error {
	for rows.Next() {
		var first, second int64
		if err := rows.Scan(&first, &second); err != nil {
			return err
		}
		add(first, second)
	}
	return rows.Err()
}

// taskLLMContext reads the compatibility cursor, active cursor, revision and
// chain in one statement so they describe one snapshot.
func (d *DB) taskLLMContext(taskID int64) (*int64, *int64, int64, []TaskLLMProfile, error) {
	rows, err := d.Query(`
SELECT task.llm_profile_id, task.active_llm_profile_id, task.llm_chain_revision,
       entry.profile_id, entry.position, entry.status, COALESCE(entry.last_error,''), entry.exhausted_at
FROM tasks task
LEFT JOIN task_llm_profiles entry ON entry.task_id=task.id
WHERE task.id=$1
ORDER BY entry.position NULLS LAST`, taskID)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	defer rows.Close()
	var (
		legacy   *int64
		active   *int64
		revision int64
		chain    []TaskLLMProfile
		found    bool
	)
	for rows.Next() {
		var rowLegacy, rowActive, profileID, position sql.NullInt64
		var rowRevision int64
		var status, lastError sql.NullString
		var exhaustedAt sql.NullTime
		if err := rows.Scan(&rowLegacy, &rowActive, &rowRevision, &profileID, &position,
			&status, &lastError, &exhaustedAt); err != nil {
			return nil, nil, 0, nil, err
		}
		if !found {
			found = true
			revision = rowRevision
			if rowLegacy.Valid {
				value := rowLegacy.Int64
				legacy = &value
			}
			if rowActive.Valid {
				value := rowActive.Int64
				active = &value
			}
		}
		if !profileID.Valid {
			continue
		}
		entry := TaskLLMProfile{
			ProfileID: profileID.Int64,
			Position:  int(position.Int64),
			Status:    status.String,
			LastError: lastError.String,
		}
		if exhaustedAt.Valid {
			value := exhaustedAt.Time
			entry.ExhaustedAt = &value
		}
		chain = append(chain, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, 0, nil, err
	}
	if !found {
		return nil, nil, 0, nil, sql.ErrNoRows
	}
	return legacy, active, revision, chain, nil
}

// TaskSourceIDs lists direct source task ids in creation order.
func (d *DB) TaskSourceIDs(taskID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT source_task_id FROM task_relations WHERE task_id=$1
ORDER BY created_at, source_task_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanInt64s(rows)
}

// TaskCompanyIDs lists the company scopes attached to a task.
func (d *DB) TaskCompanyIDs(taskID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT company_id FROM task_scope
WHERE task_id=$1 AND kind='company' AND company_id IS NOT NULL ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanInt64s(rows)
}

func scanInt64s(rows *sql.Rows) ([]int64, error) {
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// TaskSources returns the live source tasks in creation order.
func (d *DB) TaskSources(taskID int64) ([]TaskSource, error) {
	rows, err := d.Query(`
SELECT source.id, source.exploration_id, source.description, source.goal, source.status
FROM task_relations relation
JOIN tasks source ON source.id=relation.source_task_id AND source.deleted_at IS NULL
WHERE relation.task_id=$1
ORDER BY relation.created_at, relation.source_task_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskSource
	for rows.Next() {
		var item TaskSource
		if err := rows.Scan(&item.TaskID, &item.ExplorationID, &item.Description, &item.Goal, &item.Status); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// TaskLLMProfiles returns the ordered chain with its entry state.
func (d *DB) TaskLLMProfiles(taskID int64) ([]TaskLLMProfile, error) {
	rows, err := d.Query(`SELECT profile_id, position, status, COALESCE(last_error,''), exhausted_at
FROM task_llm_profiles WHERE task_id=$1 ORDER BY position`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskLLMProfile
	for rows.Next() {
		var entry TaskLLMProfile
		if err := rows.Scan(&entry.ProfileID, &entry.Position, &entry.Status, &entry.LastError, &entry.ExhaustedAt); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

// ReplaceTaskLLMProfiles replaces the chain atomically. Terminal tasks stay
// editable because their main conversation still resolves through the chain.
func (d *DB) ReplaceTaskLLMProfiles(taskID int64, profileIDs []int64, activeProfileID int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked int64
	if err := tx.QueryRow(`SELECT id FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, taskID).
		Scan(&locked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("task %d not found", taskID)
		}
		return err
	}
	if _, err := tx.Exec(`DELETE FROM task_llm_profiles WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	if err := insertTaskLLMProfiles(tx, taskID, profileIDs); err != nil {
		return err
	}
	if len(profileIDs) == 0 {
		activeProfileID = 0
	} else if activeProfileID == 0 {
		activeProfileID = profileIDs[0]
	}
	if activeProfileID > 0 {
		contained := false
		for _, id := range profileIDs {
			if id == activeProfileID {
				contained = true
			}
		}
		if !contained {
			return fmt.Errorf("active LLM profile %d is not in the task chain", activeProfileID)
		}
	}
	var active any
	if activeProfileID > 0 {
		active = activeProfileID
	}
	_, err = tx.Exec(`UPDATE tasks
SET active_llm_profile_id=$2, llm_profile_id=$2, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, taskID, active)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// MarkTaskLLMProfileQuotaExhausted records a quota failure on the current chain.
func (d *DB) MarkTaskLLMProfileQuotaExhausted(taskID, profileID int64, reason string) (TaskLLMTransition, error) {
	return d.exhaustProfile(taskID, profileID, 0, false, reason)
}

// MarkTaskLLMProfileQuotaExhaustedAtRevision ignores failures from an older
// chain generation.
func (d *DB) MarkTaskLLMProfileQuotaExhaustedAtRevision(taskID, profileID, revision int64, reason string) (TaskLLMTransition, error) {
	return d.exhaustProfile(taskID, profileID, revision, true, reason)
}

func (d *DB) exhaustProfile(taskID, profileID, revision int64, checkRevision bool, reason string) (TaskLLMTransition, error) {
	var out TaskLLMTransition
	out.PreviousProfileID = profileID
	tx, err := d.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	var cursor sql.NullInt64
	var currentRevision int64
	if err := tx.QueryRow(`SELECT active_llm_profile_id, llm_chain_revision FROM tasks WHERE id=$1 FOR UPDATE`, taskID).
		Scan(&cursor, &currentRevision); err != nil {
		return out, err
	}
	if checkRevision && revision != currentRevision {
		out.Stale = true
		return out, tx.Commit()
	}
	var (
		position int
		status   string
	)
	if err := tx.QueryRow(`SELECT position, status FROM task_llm_profiles WHERE task_id=$1 AND profile_id=$2`, taskID, profileID).
		Scan(&position, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, tx.Commit()
		}
		return out, err
	}
	if !cursor.Valid {
		out.ChainExhausted = true
		return out, tx.Commit()
	}
	reason = truncateUTF8(strings.TrimSpace(reason), 1000)
	if status != "quota_exhausted" {
		if _, err := tx.Exec(`UPDATE task_llm_profiles
SET status='quota_exhausted', last_error=$3, exhausted_at=now()
WHERE task_id=$1 AND profile_id=$2`, taskID, profileID, reason); err != nil {
			return out, err
		}
	}
	if cursor.Int64 != profileID {
		next := cursor.Int64
		out.NextProfileID = &next
		return out, tx.Commit()
	}
	var successor int64
	err = tx.QueryRow(`SELECT profile_id FROM task_llm_profiles
WHERE task_id=$1 AND position>$2 AND status='ready' ORDER BY position LIMIT 1`, taskID, position).Scan(&successor)
	switch {
	case err == nil:
		out.Advanced = true
		out.NextProfileID = &successor
		if _, err := tx.Exec(`UPDATE tasks
SET active_llm_profile_id=$2, llm_profile_id=$2, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, taskID, successor); err != nil {
			return out, err
		}
	case errors.Is(err, sql.ErrNoRows):
		out.Advanced = true
		out.ChainExhausted = true
		if _, err := tx.Exec(`UPDATE tasks
SET active_llm_profile_id=NULL, llm_profile_id=NULL, llm_chain_revision=llm_chain_revision+1
WHERE id=$1`, taskID); err != nil {
			return out, err
		}
	default:
		return out, err
	}
	return out, tx.Commit()
}

func truncateUTF8(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	value = strings.ToValidUTF8(value, "\uFFFD")
	if len(value) <= maxBytes {
		return value
	}
	end := maxBytes
	for end > 0 && !utf8.ValidString(value[:end]) {
		end--
	}
	return value[:end]
}

// SetIntentBlockedReason marks one intent blocked with a reason.
func (s *ExplorationStore) SetIntentBlockedReason(id int64, reason string) error {
	_, err := s.db.Exec(`UPDATE exploration_nodes
SET state='blocked', blocked_reason=NULLIF($1,''), completed_at=now()
WHERE id=$2 AND exploration_id=$3 AND kind='intent'`, reason, id, s.expID)
	return err
}

// ReopenIntentsByBlockedReason reopens intents blocked for the exact reason.
func (s *ExplorationStore) ReopenIntentsByBlockedReason(reason string) (int64, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', blocked_reason=NULL, completed_at=NULL
WHERE exploration_id=$1 AND kind='intent' AND state='blocked' AND blocked_reason=$2`, s.expID, reason)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
