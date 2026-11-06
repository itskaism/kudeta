// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"strings"
	"time"
)

// SkillUsage is one skill invocation. Only dimensions are stored, never the
// caller's arguments; rows outlive their task because there are no foreign keys.
type SkillUsage struct {
	Skill         string `json:"skill"`
	AgentKey      string `json:"agent_key"`
	TaskID        int64  `json:"task_id"`
	ExplorationID int64  `json:"exploration_id"`
	IntentID      int64  `json:"intent_id"`
	SessionID     string `json:"session_id"`
	ArgsLen       int    `json:"args_len"`
	Found         bool   `json:"found"`
}

// InsertSkillUsage appends one best-effort ledger row.
func (d *DB) InsertSkillUsage(usage *SkillUsage) error {
	_, err := d.Exec(`
INSERT INTO skill_usage(skill, agent_key, task_id, exploration_id, intent_id,
session_id, args_len, found)
VALUES ($1, NULLIF($2,''), $3, $4, $5, NULLIF($6,''), $7, $8)`,
		usage.Skill, usage.AgentKey, nullIfZero(usage.TaskID), nullIfZero(usage.ExplorationID),
		nullIfZero(usage.IntentID), usage.SessionID, usage.ArgsLen, usage.Found)
	return err
}

func nullIfZero(value int64) any {
	if value > 0 {
		return value
	}
	return nil
}

// SkillStat is one skill's aggregate.
type SkillStat struct {
	Skill    string     `json:"skill"`
	Calls    int        `json:"calls"`
	Tasks    int        `json:"tasks"`
	Agents   []string   `json:"agents"`
	LastUsed *time.Time `json:"last_used"`
}

func scanSkillStats(rows *sql.Rows, withTasks bool) ([]SkillStat, error) {
	out := []SkillStat{}
	for rows.Next() {
		var stat SkillStat
		var agents string
		var lastUsed sql.NullTime
		var err error
		if withTasks {
			err = rows.Scan(&stat.Skill, &stat.Calls, &stat.Tasks, &agents, &lastUsed)
		} else {
			err = rows.Scan(&stat.Skill, &stat.Calls, &agents, &lastUsed)
		}
		if err != nil {
			return nil, err
		}
		stat.Agents = []string{}
		if agents != "" {
			stat.Agents = strings.Split(agents, ",")
		}
		if lastUsed.Valid {
			t := lastUsed.Time
			stat.LastUsed = &t
		}
		out = append(out, stat)
	}
	return out, rows.Err()
}

// SkillStats aggregates resolved calls by skill, most-used first, then merges
// archived task aggregates.
func (d *DB) SkillStats() ([]SkillStat, error) {
	rows, err := d.Query(`
SELECT skill, COUNT(*), COUNT(DISTINCT task_id),
       COALESCE(STRING_AGG(DISTINCT agent_key, ','), ''), MAX(ts)
FROM skill_usage WHERE found
GROUP BY skill ORDER BY COUNT(*) DESC, skill`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, err := scanSkillStats(rows, true)
	if err != nil {
		return nil, err
	}
	archived, err := d.archivedTaskAggregates()
	if err != nil {
		return nil, err
	}
	return mergeArchivedSkillStats(out, archived, false), nil
}

// MissingSkillStats returns requested-but-missing names, most-requested first.
func (d *DB) MissingSkillStats(limit int) ([]SkillStat, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := d.Query(`
SELECT skill, COUNT(*), COALESCE(STRING_AGG(DISTINCT agent_key, ','), ''), MAX(ts)
FROM skill_usage WHERE NOT found
GROUP BY skill ORDER BY COUNT(*) DESC, skill`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, err := scanSkillStats(rows, false)
	if err != nil {
		return nil, err
	}
	archived, err := d.archivedTaskAggregates()
	if err != nil {
		return nil, err
	}
	out = mergeArchivedSkillStats(out, archived, true)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SkillCall is one recent-call row.
type SkillCall struct {
	TS        time.Time `json:"ts"`
	AgentKey  string    `json:"agent_key"`
	TaskID    int64     `json:"task_id"`
	SessionID string    `json:"session_id"`
	ArgsLen   int       `json:"args_len"`
}

// RecentSkillCalls returns one skill's newest resolved calls.
func (d *DB) RecentSkillCalls(skill string, limit int) ([]SkillCall, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`SELECT ts, COALESCE(agent_key,''), COALESCE(task_id,0),
COALESCE(session_id,''), args_len FROM skill_usage
WHERE skill=$1 AND found ORDER BY ts DESC LIMIT $2`, skill, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillCall{}
	for rows.Next() {
		var call SkillCall
		if err := rows.Scan(&call.TS, &call.AgentKey, &call.TaskID, &call.SessionID,
			&call.ArgsLen); err != nil {
			return nil, err
		}
		out = append(out, call)
	}
	return out, rows.Err()
}

// SkillCallsByTask counts a task's resolved skill loads.
func (d *DB) SkillCallsByTask(taskID int64) ([]SkillStat, error) {
	rows, err := d.Query(`SELECT skill, COUNT(*), MAX(ts) FROM skill_usage
WHERE task_id=$1 AND found GROUP BY skill ORDER BY COUNT(*) DESC, skill`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillStat{}
	for rows.Next() {
		var stat SkillStat
		var lastUsed sql.NullTime
		if err := rows.Scan(&stat.Skill, &stat.Calls, &lastUsed); err != nil {
			return nil, err
		}
		stat.Agents = []string{}
		if lastUsed.Valid {
			t := lastUsed.Time
			stat.LastUsed = &t
		}
		out = append(out, stat)
	}
	return out, rows.Err()
}
