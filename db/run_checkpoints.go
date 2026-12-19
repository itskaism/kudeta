// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

var ErrCheckpointStale = errors.New("checkpoint belongs to a newer run or revision; read the current checkpoint before saving")

type RunCheckpoint struct {
	WorkspaceKey string          `json:"workspace_key"`
	OwnerRunID   string          `json:"owner_run_id"`
	SourceRunID  string          `json:"source_run_id"`
	Revision     int64           `json:"revision"`
	Notes        json.RawMessage `json:"agent_notes"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

func scanRunCheckpoint(row interface{ Scan(...any) error }) (*RunCheckpoint, error) {
	var checkpoint RunCheckpoint
	err := row.Scan(&checkpoint.WorkspaceKey, &checkpoint.OwnerRunID, &checkpoint.SourceRunID, &checkpoint.Revision, &checkpoint.Notes, &checkpoint.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCheckpointStale
	}
	return &checkpoint, err
}

func (d *DB) ClaimRunCheckpoint(ctx context.Context, key, runID string, started time.Time, taskID, conversationID, agentID, generation int64) (*RunCheckpoint, error) {
	if key == "" || runID == "" || started.IsZero() {
		return nil, errors.New("checkpoint requires a host-owned run")
	}
	return scanRunCheckpoint(d.QueryRowContext(ctx, `INSERT INTO run_checkpoints(workspace_key,task_id,conversation_id,owner_run_id,claimed_at)
 SELECT $1,NULLIF($2,0),NULLIF($3,0),$4,$5 WHERE $6::bigint=0 OR EXISTS(SELECT 1 FROM runtime_agents WHERE id=$6 AND generation=$7 AND state='running' AND lease_expires_at>now())
 ON CONFLICT(workspace_key) DO UPDATE SET owner_run_id=EXCLUDED.owner_run_id,claimed_at=EXCLUDED.claimed_at
 WHERE run_checkpoints.owner_run_id=EXCLUDED.owner_run_id OR run_checkpoints.claimed_at<EXCLUDED.claimed_at
 RETURNING workspace_key,owner_run_id,source_run_id,revision,notes,updated_at`, key, taskID, conversationID, runID, started, agentID, generation))
}

func (d *DB) SaveRunCheckpoint(ctx context.Context, key, runID string, revision int64, notes json.RawMessage, agentID, generation int64) (*RunCheckpoint, error) {
	if revision < 0 || len(notes) > 24576 || !json.Valid(notes) {
		return nil, errors.New("invalid checkpoint revision or notes (maximum 24 KiB)")
	}
	return scanRunCheckpoint(d.QueryRowContext(ctx, `UPDATE run_checkpoints SET source_run_id=$2,revision=revision+1,notes=$4,updated_at=now()
 WHERE workspace_key=$1 AND owner_run_id=$2 AND revision=$3 AND ($5::bigint=0 OR EXISTS(SELECT 1 FROM runtime_agents WHERE id=$5 AND generation=$6 AND state='running' AND lease_expires_at>now()))
 RETURNING workspace_key,owner_run_id,source_run_id,revision,notes,updated_at`, key, runID, revision, notes, agentID, generation))
}
