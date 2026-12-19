// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type ExecutionJob struct {
	ID                string     `json:"id"`
	TaskID            int64      `json:"task_id,omitempty"`
	ConversationID    int64      `json:"conversation_id,omitempty"`
	RunID             string     `json:"run_id"`
	AgentKey          string     `json:"agent_key"`
	IntentID          int64      `json:"intent_id,omitempty"`
	RuntimeAgentID    int64      `json:"runtime_agent_id,omitempty"`
	AgentGeneration   int64      `json:"agent_generation,omitempty"`
	ToolUseID         string     `json:"tool_use_id"`
	WorkingDir        string     `json:"working_dir"`
	WorkspaceKey      string     `json:"workspace_key"`
	Kind              string     `json:"kind"`
	Command           string     `json:"command"`
	Description       string     `json:"description,omitempty"`
	Status            string     `json:"status"`
	TerminationReason string     `json:"termination_reason,omitempty"`
	ExitCode          *int       `json:"exit_code"`
	StartedAt         time.Time  `json:"started_at"`
	Deadline          *time.Time `json:"deadline,omitempty"`
	EndedAt           *time.Time `json:"ended_at,omitempty"`
	OutputPath        string     `json:"output_path"`
	OutputBytes       int64      `json:"output_bytes"`
	OutputSHA256      string     `json:"output_sha256,omitempty"`
	Error             string     `json:"error,omitempty"`
}

func (d *DB) CreateExecutionJob(ctx context.Context, job *ExecutionJob) error {
	if job.ID == "" || job.RunID == "" || job.WorkingDir == "" || job.WorkspaceKey == "" || job.ToolUseID == "" || job.Status != "running" {
		return errors.New("execution job requires an owned run, workspace and tool call")
	}
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	result, err := d.ExecContext(ctx, `INSERT INTO execution_jobs (id,task_id,conversation_id,run_id,workspace_key,state,record) SELECT $1,NULLIF($2,0),NULLIF($3,0),$4,$5,$6,$7 WHERE $8::bigint=0 OR EXISTS (SELECT 1 FROM runtime_agents WHERE id=$8 AND generation=$9 AND state='running' AND lease_expires_at>now())`, job.ID, job.TaskID, job.ConversationID, job.RunID, job.WorkspaceKey, job.Status, data, job.RuntimeAgentID, job.AgentGeneration)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("runtime agent no longer owns this execution generation")
	}
	return nil
}

func (d *DB) FinishExecutionJob(ctx context.Context, job *ExecutionJob) error {
	if job.Status == "running" || job.EndedAt == nil {
		return errors.New("execution receipt is not terminal")
	}
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	result, err := d.ExecContext(ctx, `UPDATE execution_jobs SET state=$3,record=$4,updated_at=now() WHERE id=$1 AND run_id=$2 AND state='running'`, job.ID, job.RunID, job.Status, data)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("execution receipt no longer belongs to this running job")
	}
	return nil
}

func scanExecutionJob(row interface{ Scan(...any) error }) (*ExecutionJob, error) {
	var data []byte
	if err := row.Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var job ExecutionJob
	if err := json.Unmarshal(data, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

func (d *DB) GetExecutionJob(ctx context.Context, id, workspaceKey string) (*ExecutionJob, error) {
	return scanExecutionJob(d.QueryRowContext(ctx, `SELECT record FROM execution_jobs WHERE id=$1 AND workspace_key=$2`, id, workspaceKey))
}

const maxExecutionJobs = 50

func (d *DB) ListExecutionJobs(ctx context.Context, workspaceKey string) ([]ExecutionJob, error) {
	return d.ListRecentExecutionJobs(ctx, workspaceKey, maxExecutionJobs)
}

// ListRecentExecutionJobs puts running jobs first, newest first within each group.
func (d *DB) ListRecentExecutionJobs(ctx context.Context, workspaceKey string, limit int) ([]ExecutionJob, error) {
	limit = min(max(limit, 0), maxExecutionJobs)
	rows, err := d.QueryContext(ctx, `SELECT record FROM execution_jobs WHERE workspace_key=$1 ORDER BY (state='running') DESC,created_at DESC LIMIT $2`, workspaceKey, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []ExecutionJob{}
	for rows.Next() {
		job, err := scanExecutionJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, *job)
	}
	return jobs, rows.Err()
}

// A control-plane restart cannot reattach to the previous process groups.
func (d *DB) RecoverExecutionJobs(ctx context.Context) error {
	_, err := d.ExecContext(ctx, `UPDATE execution_jobs SET state='interrupted',record=record || jsonb_build_object('status','interrupted','termination_reason','control_plane_restart','ended_at',now()),updated_at=now() WHERE state='running'`)
	return err
}
