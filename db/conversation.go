// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"time"
)

// ConvTokenSummary is one conversation's result-token sum used to merge chat
// usage into the dashboard token statistics.
type ConvTokenSummary struct {
	LLMProfileID     *int64 `json:"llm_profile_id"`
	CreatedAt        string `json:"created_at"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// ConversationTokenSummaries returns one row per conversation.
func (d *DB) ConversationTokenSummaries() ([]ConvTokenSummary, error) {
	rows, err := d.Query(`
SELECT conversation.llm_profile_id, conversation.created_at::text,
       COALESCE(sum(activity.input_tokens),0), COALESCE(sum(activity.output_tokens),0),
       COALESCE(sum(activity.cache_read_tokens),0), COALESCE(sum(activity.cache_write_tokens),0)
FROM conversations conversation
LEFT JOIN conversation_activities activity
       ON activity.conversation_id=conversation.id AND activity.kind='result'
GROUP BY conversation.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConvTokenSummary{}
	for rows.Next() {
		var summary ConvTokenSummary
		var profileID sql.NullInt64
		if err := rows.Scan(&profileID, &summary.CreatedAt, &summary.InputTokens,
			&summary.OutputTokens, &summary.CacheReadTokens, &summary.CacheWriteTokens); err != nil {
			return nil, err
		}
		if profileID.Valid {
			value := profileID.Int64
			summary.LLMProfileID = &value
		}
		out = append(out, summary)
	}
	return out, rows.Err()
}

// Conversation is one chat thread bound to an agent key.
type Conversation struct {
	ID           int64      `json:"id"`
	AgentKey     string     `json:"agent_key"`
	Title        string     `json:"title"`
	LLMProfileID *int64     `json:"llm_profile_id,omitempty"`
	Pinned       bool       `json:"pinned"`
	PinnedAt     *time.Time `json:"pinned_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ConversationPatch changes only the fields whose pointers are non-nil.
type ConversationPatch struct {
	Title  *string
	Pinned *bool
}

const convCols = `id, agent_key, title, llm_profile_id, pinned_at, created_at, updated_at`

func scanConv(row interface{ Scan(...any) error }) (Conversation, error) {
	var conversation Conversation
	var pinnedAt sql.NullTime
	err := row.Scan(&conversation.ID, &conversation.AgentKey, &conversation.Title,
		&conversation.LLMProfileID, &pinnedAt, &conversation.CreatedAt, &conversation.UpdatedAt)
	if pinnedAt.Valid {
		conversation.Pinned = true
		conversation.PinnedAt = &pinnedAt.Time
	}
	return conversation, err
}

// CreateConversation opens a thread; a nil profile uses the global default. The
// profile is referenced after the child row to keep the child → profile lock
// order shared with profile deletion.
func (d *DB) CreateConversation(agentKey, title string, llmProfileID *int64) (*Conversation, error) {
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	conversation, err := scanConv(tx.QueryRow(`
INSERT INTO conversations(agent_key, title, llm_profile_id) VALUES ($1,$2,NULL)
RETURNING `+convCols, agentKey, title))
	if err != nil {
		return nil, err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return nil, err
	}
	if llmProfileID != nil {
		conversation, err = scanConv(tx.QueryRow(`UPDATE conversations SET llm_profile_id=$2
WHERE id=$1 RETURNING `+convCols, conversation.ID, llmProfileID))
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &conversation, nil
}

// UpdateConversationProfile sets or clears the profile override.
func (d *DB) UpdateConversationProfile(id int64, llmProfileID *int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var locked int64
	if err := tx.QueryRow(`SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, id).Scan(&locked); err != nil {
		if errorsIsNoRows(err) {
			return tx.Commit()
		}
		return err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE conversations SET llm_profile_id=$2 WHERE id=$1`, id, llmProfileID); err != nil {
		return err
	}
	return tx.Commit()
}

func errorsIsNoRows(err error) bool { return err == sql.ErrNoRows }

// ListConversations returns pinned threads first, then most recently updated.
func (d *DB) ListConversations() ([]*Conversation, error) {
	rows, err := d.Query(`SELECT ` + convCols + ` FROM conversations
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		conversation, err := scanConv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, &conversation)
	}
	return out, rows.Err()
}

// GetConversation returns nil when the thread is absent.
func (d *DB) GetConversation(id int64) (*Conversation, error) {
	conversation, err := scanConv(d.QueryRow(`SELECT `+convCols+` FROM conversations WHERE id=$1`, id))
	if errorsIsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &conversation, nil
}

// UpdateConversation applies non-nil patch fields; re-pinning keeps the time.
func (d *DB) UpdateConversation(id int64, patch ConversationPatch) (*Conversation, error) {
	conversation, err := scanConv(d.QueryRow(`UPDATE conversations SET
 title=CASE WHEN $2::boolean THEN $3 ELSE title END,
 pinned_at=CASE
   WHEN $4::boolean IS NULL THEN pinned_at
   WHEN $4::boolean THEN COALESCE(pinned_at, now())
   ELSE NULL
 END
WHERE id=$1
RETURNING `+convCols, id, patch.Title != nil, patch.Title, patch.Pinned))
	if errorsIsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &conversation, nil
}

// RenameConversation sets the title (used by automatic first-message naming).
func (d *DB) RenameConversation(id int64, title string) error {
	_, err := d.UpdateConversation(id, ConversationPatch{Title: &title})
	return err
}

// TouchConversation moves a thread to the top of the list.
func (d *DB) TouchConversation(id int64) error {
	_, err := d.Exec(`UPDATE conversations SET updated_at=now() WHERE id=$1`, id)
	return err
}

// DeleteConversation removes a thread and cascades its activities.
func (d *DB) DeleteConversation(id int64) error {
	_, err := d.Exec(`DELETE FROM conversations WHERE id=$1`, id)
	return err
}

// DeleteConversations deletes the present ids and returns them.
func (d *DB) DeleteConversations(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return []int64{}, nil
	}
	rows, err := d.Query(`DELETE FROM conversations WHERE id=ANY($1::bigint[]) RETURNING id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deleted := make([]int64, 0, len(ids))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		deleted = append(deleted, id)
	}
	return deleted, rows.Err()
}

// AppendConvActivity records one conversation step.
func (d *DB) AppendConvActivity(convID int64, a Activity) (int64, error) {
	var id int64
	err := d.QueryRow(`
INSERT INTO conversation_activities(conversation_id, worker, kind, tool, tool_use_id, is_error,
 summary, detail, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
VALUES ($1,NULLIF($2,''),NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),$6,NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12)
RETURNING id`, convID, utf8Clean(a.Worker), utf8Clean(a.Kind), utf8Clean(a.Tool),
		utf8Clean(a.ToolUseID), a.IsError, utf8Clean(a.Summary), utf8Clean(a.Detail),
		a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens).Scan(&id)
	return id, err
}

const convActivitySummaryCols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''),
 COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at,
 input_tokens, output_tokens, cache_read_tokens, cache_write_tokens`

func scanConvActivity(row interface{ Scan(...any) error }) (Activity, error) {
	var a Activity
	err := row.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError,
		&a.Summary, &a.CreatedAt, &a.InputTokens, &a.OutputTokens,
		&a.CacheReadTokens, &a.CacheWriteTokens)
	return a, err
}

// ConvActivityList pages forward after sinceID and returns the newest cursor.
func (d *DB) ConvActivityList(convID, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.Query(`SELECT `+convActivitySummaryCols+`
FROM conversation_activities WHERE conversation_id=$1 AND id>$2 ORDER BY id LIMIT $3`,
		convID, sinceID, limit)
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		activity, err := scanConvActivity(rows)
		if err != nil {
			return nil, sinceID, err
		}
		if activity.ID > cursor {
			cursor = activity.ID
		}
		out = append(out, activity)
	}
	return out, cursor, rows.Err()
}

// ConvActivityPage returns up to limit steps before `before` in ascending order
// and reports whether older history remains.
func (d *DB) ConvActivityPage(convID, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := d.Query(`SELECT `+convActivitySummaryCols+`
FROM conversation_activities
WHERE conversation_id=$1 AND ($2 <= 0 OR id < $2)
ORDER BY id DESC LIMIT $3`, convID, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	descending := []Activity{}
	for rows.Next() {
		activity, err := scanConvActivity(rows)
		if err != nil {
			return nil, false, err
		}
		descending = append(descending, activity)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(descending) > limit
	if more {
		descending = descending[:limit]
	}
	out := make([]Activity, len(descending))
	for index, activity := range descending {
		out[len(descending)-1-index] = activity
	}
	return out, more, nil
}

// ConvActivityDetail lazily returns one step's detail blob.
func (d *DB) ConvActivityDetail(convID, id int64) (string, error) {
	var detail sql.NullString
	err := d.QueryRow(`SELECT detail FROM conversation_activities WHERE id=$1 AND conversation_id=$2`, id, convID).
		Scan(&detail)
	if errorsIsNoRows(err) {
		return "", nil
	}
	return detail.String, err
}
