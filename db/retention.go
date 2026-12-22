// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"errors"
	"time"
)

// ExpiredTask identifies a terminal task selected by retention. Callers use it
// to remove the matching on-disk workspace after the row is gone.
type ExpiredTask struct {
	ID            int64
	ExplorationID int64
	CompletedAt   time.Time
}

// TerminalTasksBefore lists terminal tasks whose completion predates cutoff,
// oldest first. Archived, deleted and running tasks are excluded.
func (d *DB) TerminalTasksBefore(cutoff time.Time) ([]ExpiredTask, error) {
	rows, err := d.Query(`SELECT id, exploration_id, COALESCE(completed_at, created_at)
FROM tasks
WHERE deleted_at IS NULL AND archived_at IS NULL
  AND status IN ('done','failed','timeout')
  AND COALESCE(completed_at, created_at) < $1
ORDER BY COALESCE(completed_at, created_at), id`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExpiredTask
	for rows.Next() {
		var task ExpiredTask
		if err := rows.Scan(&task.ID, &task.ExplorationID, &task.CompletedAt); err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

// DeleteTerminalTasksBefore hard-deletes terminal tasks older than cutoff while
// skipping ids named in skip (live task handles). It returns the rows it did
// delete so the caller can clean their files. Individual failures do not stop
// the sweep; they are joined into the error.
func (d *DB) DeleteTerminalTasksBefore(cutoff time.Time, skip []int64) ([]ExpiredTask, error) {
	tasks, err := d.TerminalTasksBefore(cutoff)
	if err != nil {
		return nil, err
	}
	skipped := make(map[int64]bool, len(skip))
	for _, id := range skip {
		skipped[id] = true
	}
	var (
		deleted []ExpiredTask
		errs    []error
	)
	for _, task := range tasks {
		if skipped[task.ID] {
			continue
		}
		if err := d.DeleteTask(task.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		deleted = append(deleted, task)
	}
	return deleted, errors.Join(errs...)
}

// DeleteLLMRecordsBefore prunes recorded LLM request/response debug bodies
// older than cutoff. Returns the deleted row count.
func (d *DB) DeleteLLMRecordsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := d.ExecContext(ctx, `DELETE FROM llm_records WHERE ts < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteServerLogsBefore prunes persisted server_logs rows older than cutoff.
// Returns the deleted row count.
func (d *DB) DeleteServerLogsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := d.ExecContext(ctx, `DELETE FROM server_logs WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
