// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type OperatorOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type OperatorQuestionSpec struct {
	Question    string           `json:"question"`
	Options     []OperatorOption `json:"options"`
	Multiple    bool             `json:"multiple"`
	Recommended string           `json:"recommended,omitempty"`
}

type OperatorAnswer struct {
	Choices []string `json:"choices"`
	Note    string   `json:"note"`
}

type OperatorQuestion struct {
	ID              string               `json:"id"`
	TaskID          int64                `json:"task_id,omitempty"`
	ConversationID  int64                `json:"conversation_id,omitempty"`
	RunID           string               `json:"run_id"`
	WorkspaceKey    string               `json:"workspace_key"`
	AgentKey        string               `json:"agent_key"`
	IntentID        int64                `json:"intent_id,omitempty"`
	RuntimeAgentID  int64                `json:"runtime_agent_id,omitempty"`
	AgentGeneration int64                `json:"agent_generation,omitempty"`
	ToolUseID       string               `json:"tool_use_id"`
	Request         OperatorQuestionSpec `json:"request"`
	State           string               `json:"state"`
	Answer          *OperatorAnswer      `json:"answer"`
	AnsweredBy      string               `json:"answered_by"`
	CreatedAt       time.Time            `json:"created_at"`
	ExpiresAt       time.Time            `json:"expires_at"`
	AnsweredAt      *time.Time           `json:"answered_at"`
	DeliveredAt     *time.Time           `json:"delivered_at"`
	HasImage        bool                 `json:"has_image"`
	Image           []byte               `json:"-"`
	ImageType       string               `json:"-"`
}

var operatorOptionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

func (q *OperatorQuestionSpec) Validate() error {
	q.Question = strings.TrimSpace(q.Question)
	if q.Question == "" || len(q.Question) > 8192 {
		return errors.New("question must contain 1 to 8192 bytes")
	}
	if len(q.Options) == 1 || len(q.Options) > 5 {
		return errors.New("provide no options or 2 to 5 distinct options")
	}
	if q.Options == nil {
		q.Options = []OperatorOption{}
	}
	seen := map[string]bool{}
	for i := range q.Options {
		o := &q.Options[i]
		o.Label = strings.TrimSpace(o.Label)
		if !operatorOptionID.MatchString(o.ID) || seen[o.ID] || o.Label == "" || len(o.Label) > 256 || len(o.Description) > 1024 {
			return errors.New("options require unique short ids, labels up to 256 bytes and descriptions up to 1024 bytes")
		}
		seen[o.ID] = true
	}
	if q.Recommended != "" && !seen[q.Recommended] {
		return errors.New("recommended must name an option id")
	}
	return nil
}

func (a *OperatorAnswer) Validate(q OperatorQuestionSpec, declined bool) error {
	a.Note = strings.TrimSpace(a.Note)
	if len(a.Note) > 8192 {
		return errors.New("answer note exceeds 8192 bytes")
	}
	if a.Choices == nil {
		a.Choices = []string{}
	}
	if declined {
		if len(a.Choices) != 0 {
			return errors.New("a declined request cannot select options")
		}
		return nil
	}
	if len(a.Choices) == 0 && a.Note == "" {
		return errors.New("select an option or enter an answer")
	}
	if !q.Multiple && len(a.Choices) > 1 {
		return errors.New("select only one option")
	}
	allowed, seen := map[string]bool{}, map[string]bool{}
	for _, option := range q.Options {
		allowed[option.ID] = true
	}
	for _, id := range a.Choices {
		if !allowed[id] || seen[id] {
			return errors.New("answer contains an unknown or repeated option")
		}
		seen[id] = true
	}
	return nil
}

const operatorQuestionColumns = `id,COALESCE(task_id,0),COALESCE(conversation_id,0),run_id,agent_key,intent_id,runtime_agent_id,agent_generation,tool_use_id,request,state,answer,answered_by,created_at,expires_at,answered_at,delivered_at,image IS NOT NULL,workspace_key`

func scanOperatorQuestion(row interface{ Scan(...any) error }) (*OperatorQuestion, error) {
	q := &OperatorQuestion{}
	var request, answer []byte
	err := row.Scan(&q.ID, &q.TaskID, &q.ConversationID, &q.RunID, &q.AgentKey, &q.IntentID, &q.RuntimeAgentID, &q.AgentGeneration, &q.ToolUseID, &request, &q.State, &answer, &q.AnsweredBy, &q.CreatedAt, &q.ExpiresAt, &q.AnsweredAt, &q.DeliveredAt, &q.HasImage, &q.WorkspaceKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(request, &q.Request); err != nil {
		return nil, err
	}
	if len(answer) > 0 {
		if err := json.Unmarshal(answer, &q.Answer); err != nil {
			return nil, err
		}
	}
	return q, nil
}

func (d *DB) CreateOperatorQuestion(ctx context.Context, q *OperatorQuestion) error {
	if err := q.Request.Validate(); err != nil {
		return err
	}
	if q.ID == "" || q.RunID == "" || q.ToolUseID == "" {
		return errors.New("question requires run and tool-call identity")
	}
	request, err := json.Marshal(q.Request)
	if err != nil {
		return err
	}
	return d.QueryRowContext(ctx, `INSERT INTO operator_questions (id,task_id,conversation_id,run_id,agent_key,intent_id,runtime_agent_id,agent_generation,tool_use_id,request,expires_at,image,image_type,workspace_key) VALUES ($1,NULLIF($2,0),NULLIF($3,0),$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING created_at`, q.ID, q.TaskID, q.ConversationID, q.RunID, q.AgentKey, q.IntentID, q.RuntimeAgentID, q.AgentGeneration, q.ToolUseID, request, q.ExpiresAt, q.Image, q.ImageType, q.WorkspaceKey).Scan(&q.CreatedAt)
}

func (d *DB) GetOperatorQuestion(ctx context.Context, id string, taskID, convID int64) (*OperatorQuestion, error) {
	return scanOperatorQuestion(d.QueryRowContext(ctx, `SELECT `+operatorQuestionColumns+` FROM operator_questions WHERE id=$1 AND COALESCE(task_id,0)=$2 AND COALESCE(conversation_id,0)=$3`, id, taskID, convID))
}

func (d *DB) ListOperatorQuestions(ctx context.Context, taskID, convID int64) ([]*OperatorQuestion, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+operatorQuestionColumns+` FROM operator_questions WHERE COALESCE(task_id,0)=$1 AND COALESCE(conversation_id,0)=$2 ORDER BY (state IN ('pending','answered')) DESC,created_at DESC LIMIT 100`, taskID, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*OperatorQuestion{}
	for rows.Next() {
		q, err := scanOperatorQuestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (d *DB) ResolveOperatorQuestion(ctx context.Context, q *OperatorQuestion, answer OperatorAnswer, by string, declined bool) (bool, error) {
	if err := answer.Validate(q.Request, declined); err != nil {
		return false, err
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return false, err
	}
	state := "answered"
	if declined {
		state = "declined"
	}
	res, err := d.ExecContext(ctx, `UPDATE operator_questions SET state=$3,answer=$4,answered_by=$5,answered_at=now() WHERE id=$1 AND run_id=$2 AND state='pending' AND expires_at>now() AND (runtime_agent_id=0 OR EXISTS (SELECT 1 FROM runtime_agents a WHERE a.id=runtime_agent_id AND a.generation=agent_generation AND a.state='running' AND a.lease_expires_at>now()))`, q.ID, q.RunID, state, body, by)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (d *DB) FinishOperatorQuestion(ctx context.Context, id, runID, state string) (bool, error) {
	switch state {
	case "delivered", "cancelled", "timed_out", "interrupted":
	default:
		return false, fmt.Errorf("invalid terminal question state %q", state)
	}
	res, err := d.ExecContext(ctx, `UPDATE operator_questions SET state=$3,delivered_at=CASE WHEN $3='delivered' THEN now() ELSE delivered_at END WHERE id=$1 AND run_id=$2 AND ((state IN ('pending','answered') AND $3<>'delivered') OR (state='answered' AND $3='delivered' AND expires_at>now() AND (runtime_agent_id=0 OR EXISTS (SELECT 1 FROM runtime_agents a WHERE a.id=runtime_agent_id AND a.generation=agent_generation AND a.state='running' AND a.lease_expires_at>now()))))`, id, runID, state)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (d *DB) OperatorQuestionImage(ctx context.Context, id string, taskID, convID int64) ([]byte, string, error) {
	var image []byte
	var mime string
	err := d.QueryRowContext(ctx, `SELECT image,image_type FROM operator_questions WHERE id=$1 AND COALESCE(task_id,0)=$2 AND COALESCE(conversation_id,0)=$3`, id, taskID, convID).Scan(&image, &mime)
	return image, mime, err
}
