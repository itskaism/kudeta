// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"fmt"
	"time"
)

// CommandRecord is a tool_use row paired with its tool_result. Command holds
// the raw JSON tool input.
type CommandRecord struct {
	ID        int64     `json:"id"`
	ExpID     int64     `json:"exploration_id"`
	Worker    string    `json:"worker"`
	Tool      string    `json:"tool"`
	Command   string    `json:"command"`
	Output    string    `json:"output"`
	IsError   bool      `json:"is_error"`
	CreatedAt time.Time `json:"created_at"`
}

// commandWhere builds the shared filter and its next placeholder index.
func commandWhere(expID *int64, query string) (string, []any, int) {
	where := `WHERE use.kind='tool_use'`
	args := []any{}
	index := 1
	if expID != nil {
		where += fmt.Sprintf(` AND use.exploration_id=$%d`, index)
		args = append(args, *expID)
		index++
	}
	if query != "" {
		where += fmt.Sprintf(` AND (use.tool ILIKE $%d OR use.detail ILIKE $%d)`, index, index)
		args = append(args, "%"+query+"%")
		index++
	}
	return where, args, index
}

// ToolStat is one tool's execution tally.
type ToolStat struct {
	Tool   string `json:"tool"`
	Total  int    `json:"total"`
	Errors int    `json:"errors"`
}

// ToolStats tallies executions under the ListCommands filters.
func (d *DB) ToolStats(expID *int64, query string) ([]ToolStat, error) {
	where, args, _ := commandWhere(expID, query)
	rows, err := d.Query(`
SELECT COALESCE(NULLIF(use.tool,''),'-') AS tool, COUNT(*) AS total,
       COUNT(*) FILTER (WHERE COALESCE(result.is_error,false)) AS errors
FROM activity use
LEFT JOIN activity result ON result.exploration_id=use.exploration_id AND result.tool_use_id=use.tool_use_id AND result.kind='tool_result'
`+where+`
GROUP BY 1
ORDER BY total DESC, tool ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolStat{}
	for rows.Next() {
		var stat ToolStat
		if err := rows.Scan(&stat.Tool, &stat.Total, &stat.Errors); err != nil {
			return nil, err
		}
		out = append(out, stat)
	}
	return out, rows.Err()
}

// ListCommands lists tool executions with their paired result, newest first.
func (d *DB) ListCommands(expID *int64, query string, page, size int) ([]CommandRecord, int, error) {
	if size <= 0 {
		size = 50
	}
	if page < 0 {
		page = 0
	}
	where, args, index := commandWhere(expID, query)
	var total int
	if err := d.QueryRow(`SELECT COUNT(*) FROM activity use `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	dataQuery := `
SELECT use.id, use.exploration_id, COALESCE(use.worker,''), COALESCE(use.tool,''),
       COALESCE(use.detail,''), COALESCE(result.detail,''), COALESCE(result.is_error,false), use.created_at
FROM activity use
LEFT JOIN activity result ON result.exploration_id=use.exploration_id AND result.tool_use_id=use.tool_use_id AND result.kind='tool_result'
` + where + `
ORDER BY use.id DESC
LIMIT $` + fmt.Sprint(index) + ` OFFSET $` + fmt.Sprint(index+1)
	args = append(args, size, page*size)
	rows, err := d.Query(dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []CommandRecord{}
	for rows.Next() {
		var record CommandRecord
		if err := rows.Scan(&record.ID, &record.ExpID, &record.Worker, &record.Tool,
			&record.Command, &record.Output, &record.IsError, &record.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, record)
	}
	return out, total, rows.Err()
}

// LLMRecord is one recorded LLM API exchange.
type LLMRecord struct {
	ID           int64     `json:"id"`
	Ts           time.Time `json:"ts"`
	Model        string    `json:"model"`
	ProfileName  string    `json:"profile_name"`
	SessionID    string    `json:"session_id"`
	TaskID       string    `json:"task_id"`
	Worker       string    `json:"worker"`
	LatencyMs    int       `json:"latency_ms"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	CacheRead    int       `json:"cache_read"`
	CacheWrite   int       `json:"cache_write"`
	Status       string    `json:"status"`
	Error        string    `json:"error,omitempty"`
	RequestBody  string    `json:"request_body,omitempty"`
	ResponseBody string    `json:"response_body,omitempty"`
	RawRequest   string    `json:"raw_request,omitempty"`
	RawResponse  string    `json:"raw_response,omitempty"`
}

const llmRecordsSchema = `
CREATE TABLE IF NOT EXISTS llm_records (
    id            BIGSERIAL PRIMARY KEY,
    ts            TIMESTAMPTZ DEFAULT now(),
    model         TEXT,
    profile_name  TEXT,
    session_id    TEXT,
    task_id       TEXT,
    worker        TEXT,
    latency_ms    INTEGER,
    input_tokens  INTEGER,
    output_tokens INTEGER,
    cache_read    INTEGER,
    cache_write   INTEGER,
    status        TEXT,
    error         TEXT,
    request_body  TEXT,
    response_body TEXT,
    raw_request   TEXT,
    raw_response  TEXT
);
CREATE INDEX IF NOT EXISTS idx_llm_records_ts ON llm_records(ts);
CREATE INDEX IF NOT EXISTS idx_llm_records_session ON llm_records(session_id);
`

const llmRecordsMigrate = `
ALTER TABLE llm_records ADD COLUMN IF NOT EXISTS task_id TEXT;
ALTER TABLE llm_records ADD COLUMN IF NOT EXISTS worker TEXT;
ALTER TABLE llm_records ADD COLUMN IF NOT EXISTS profile_name TEXT;
ALTER TABLE llm_records ADD COLUMN IF NOT EXISTS raw_request TEXT;
ALTER TABLE llm_records ADD COLUMN IF NOT EXISTS raw_response TEXT;
CREATE INDEX IF NOT EXISTS idx_llm_records_task ON llm_records(task_id, ts DESC) WHERE task_id IS NOT NULL;
`

// EnsureLLMRecordsTable creates or widens the record table.
func (d *DB) EnsureLLMRecordsTable() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := coordinateWithSchemaMigration(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(llmRecordsSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(llmRecordsMigrate); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertLLMRecord stores one call record.
func (d *DB) InsertLLMRecord(r *LLMRecord) error {
	_, err := d.Exec(`
INSERT INTO llm_records(model, profile_name, session_id, task_id, worker, latency_ms,
 input_tokens, output_tokens, cache_read, cache_write, status, error,
 request_body, response_body, raw_request, raw_response)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		r.Model, blankToNull(r.ProfileName), r.SessionID, blankToNull(r.TaskID), blankToNull(r.Worker),
		r.LatencyMs, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheWrite, r.Status,
		blankToNull(r.Error), blankToNull(r.RequestBody), blankToNull(r.ResponseBody),
		blankToNull(r.RawRequest), blankToNull(r.RawResponse))
	return err
}

// ListLLMRecords pages records with optional model/session/task filters.
func (d *DB) ListLLMRecords(model, session, task string, page, size int) ([]LLMRecord, int, error) {
	if size <= 0 {
		size = 50
	}
	if page < 0 {
		page = 0
	}
	where := `WHERE true`
	args := []any{}
	index := 1
	if model != "" {
		where += fmt.Sprintf(` AND model=$%d`, index)
		args = append(args, model)
		index++
	}
	if session != "" {
		where += fmt.Sprintf(` AND session_id ILIKE $%d`, index)
		args = append(args, "%"+session+"%")
		index++
	}
	if task != "" {
		where += fmt.Sprintf(` AND task_id=$%d`, index)
		args = append(args, task)
		index++
	}
	var total int
	if err := d.QueryRow(`SELECT COUNT(*) FROM llm_records `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	query := `SELECT id, ts, COALESCE(model,''), COALESCE(profile_name,''), COALESCE(session_id,''),
 COALESCE(task_id,''), COALESCE(worker,''), COALESCE(latency_ms,0), COALESCE(input_tokens,0),
 COALESCE(output_tokens,0), COALESCE(cache_read,0), COALESCE(cache_write,0),
 COALESCE(status,''), COALESCE(error,'')
FROM llm_records ` + where + ` ORDER BY id DESC LIMIT $` + fmt.Sprint(index) + ` OFFSET $` + fmt.Sprint(index+1)
	args = append(args, size, page*size)
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []LLMRecord{}
	for rows.Next() {
		var record LLMRecord
		if err := rows.Scan(&record.ID, &record.Ts, &record.Model, &record.ProfileName,
			&record.SessionID, &record.TaskID, &record.Worker, &record.LatencyMs,
			&record.InputTokens, &record.OutputTokens, &record.CacheRead, &record.CacheWrite,
			&record.Status, &record.Error); err != nil {
			return nil, 0, err
		}
		out = append(out, record)
	}
	return out, total, rows.Err()
}

// ModelTokenStat is one model's token usage for a task.
type ModelTokenStat struct {
	Model            string `json:"model"`
	Calls            int    `json:"calls"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// LLMTask is a distinct recorded task id with its record count.
type LLMTask struct {
	TaskID string `json:"task_id"`
	Count  int    `json:"count"`
}

// LLMTasks lists non-empty task ids by last record id descending.
func (d *DB) LLMTasks() ([]LLMTask, error) {
	rows, err := d.Query(`SELECT task_id, COUNT(*) FROM llm_records
WHERE COALESCE(task_id,'')<>'' GROUP BY task_id ORDER BY MAX(id) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LLMTask
	for rows.Next() {
		var item LLMTask
		if err := rows.Scan(&item.TaskID, &item.Count); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// DeleteLLMRecords deletes every record for one exact task id.
func (d *DB) DeleteLLMRecords(task string) (int64, error) {
	var (
		res sql.Result
		err error
	)
	if task == "" {
		res, err = d.Exec(`DELETE FROM llm_records WHERE task_id IS NULL OR task_id = ''`)
	} else {
		res, err = d.Exec(`DELETE FROM llm_records WHERE task_id = $1`, task)
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetLLMRecord returns one record with both body views.
func (d *DB) GetLLMRecord(id int64) (*LLMRecord, error) {
	var record LLMRecord
	var requestBody, responseBody, rawRequest, rawResponse sql.NullString
	err := d.QueryRow(`SELECT id, ts, COALESCE(model,''), COALESCE(profile_name,''),
 COALESCE(session_id,''), COALESCE(task_id,''), COALESCE(worker,''), COALESCE(latency_ms,0),
 COALESCE(input_tokens,0), COALESCE(output_tokens,0), COALESCE(cache_read,0), COALESCE(cache_write,0),
 COALESCE(status,''), COALESCE(error,''), request_body, response_body, raw_request, raw_response
FROM llm_records WHERE id=$1`, id).
		Scan(&record.ID, &record.Ts, &record.Model, &record.ProfileName, &record.SessionID,
			&record.TaskID, &record.Worker, &record.LatencyMs, &record.InputTokens,
			&record.OutputTokens, &record.CacheRead, &record.CacheWrite, &record.Status,
			&record.Error, &requestBody, &responseBody, &rawRequest, &rawResponse)
	if err != nil {
		return nil, err
	}
	record.RequestBody = requestBody.String
	record.ResponseBody = responseBody.String
	record.RawRequest = rawRequest.String
	record.RawResponse = rawResponse.String
	return &record, nil
}

func blankToNull(value string) any {
	if value == "" {
		return nil
	}
	return value
}
