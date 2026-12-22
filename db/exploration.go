// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrIntentStateConflict marks a failed compare-and-set transition. Callers map
// it to a control-race response instead of a storage failure.
var ErrIntentStateConflict = errors.New("intent state changed concurrently")

// utf8Clean makes text safe for a PostgreSQL text column: invalid UTF-8 becomes
// U+FFFD and NUL bytes are dropped (valid UTF-8, but PostgreSQL text rejects
// them). Tool output can carry both.
func utf8Clean(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// jsonbClean strips real \u0000 escapes from marshaled JSON before it reaches a
// jsonb column, which rejects them. A real escape has an even number of
// preceding backslashes; a literal \\u0000 stays untouched.
func jsonbClean(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u0000`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	backslashes := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && backslashes%2 == 0 && i+5 < len(b) &&
			b[i+1] == 'u' && b[i+2] == '0' && b[i+3] == '0' && b[i+4] == '0' && b[i+5] == '0' {
			i += 5
			backslashes = 0
			continue
		}
		if b[i] == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
		out = append(out, b[i])
	}
	return out
}

// Node is one typed reasoning node (goal|intent|fact|finding|hint|digest).
// FindingID and FindingNodeID are populated by finding-aware reads only.
type Node struct {
	FindingID     int64           `json:"finding_id,omitempty"`
	FindingNodeID int64           `json:"finding_node_id,omitempty"`
	TrafficCount  int             `json:"traffic_count,omitempty"`
	ID            int64           `json:"id"`
	Kind          string          `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
	Priority      int             `json:"priority"`
	State         string          `json:"state"`
	Origin        string          `json:"origin,omitempty"`
	Owner         string          `json:"owner,omitempty"`
	BlockedReason string          `json:"blocked_reason,omitempty"`
	DeleteReason  string          `json:"delete_reason,omitempty"`
	Anchors       []int64         `json:"anchors,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	SourceTaskID  int64           `json:"source_task_id,omitempty"`
	Inherited     bool            `json:"inherited,omitempty"`
}

// Activity is one worker execution step.
type Activity struct {
	ID        int64           `json:"id"`
	NodeID    *int64          `json:"node_id,omitempty"`
	Worker    string          `json:"worker,omitempty"`
	Kind      string          `json:"kind,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	IsError   bool            `json:"is_error"`
	Summary   string          `json:"summary,omitempty"`
	Detail    string          `json:"-"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	CreatedAt time.Time       `json:"created_at"`

	InputTokens      *int  `json:"input_tokens,omitempty"`
	OutputTokens     *int  `json:"output_tokens,omitempty"`
	CacheReadTokens  *int  `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int  `json:"cache_write_tokens,omitempty"`
	SourceTaskID     int64 `json:"source_task_id,omitempty"`
	Inherited        bool  `json:"inherited,omitempty"`
	MainSeg          *int  `json:"main_seg,omitempty"`
}

// TokenUsage is a per-worker token aggregate.
type TokenUsage struct {
	Worker           string `json:"worker"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// SessionTokenUsage is one UI session's completed-run token total. Worker
// sessions are keyed by intent so retries stay attached to the same row.
type SessionTokenUsage struct {
	Session          string `json:"session"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// DailyTokenBucket is one UTC day's global token aggregate.
type DailyTokenBucket struct {
	Day             string `json:"day"`
	InputTokens     int    `json:"input_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
}

// TokenDailyAll aggregates result tokens per UTC day over the trailing window.
func (d *DB) TokenDailyAll(days int) ([]DailyTokenBucket, error) {
	if days <= 0 {
		days = 30
	}
	rows, err := d.Query(`
		SELECT TO_CHAR(DATE_TRUNC('day', created_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD'),
		       COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0)
		FROM activity
		WHERE kind = 'result' AND created_at >= NOW() - ($1 * INTERVAL '1 day')
		GROUP BY 1 ORDER BY 1`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyTokenBucket
	for rows.Next() {
		var bucket DailyTokenBucket
		if err := rows.Scan(&bucket.Day, &bucket.InputTokens, &bucket.OutputTokens, &bucket.CacheReadTokens); err != nil {
			return nil, err
		}
		out = append(out, bucket)
	}
	return out, rows.Err()
}

// ExplorationStore is a handle onto one exploration's graph and activity.
type ExplorationStore struct {
	db    *DB
	expID int64
}

// CreateExploration inserts an exploration root and returns its id.
func (d *DB) CreateExploration(description, goal string) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO explorations(description, goal) VALUES ($1, $2) RETURNING id`,
		description, goal).Scan(&id)
	return id, err
}

// Exploration binds a store to an exploration id.
func (d *DB) Exploration(id int64) *ExplorationStore { return &ExplorationStore{db: d, expID: id} }

func (s *ExplorationStore) ID() int64 { return s.expID }

// Root returns the exploration description and goal.
func (s *ExplorationStore) Root() (description, goal string, err error) {
	var desc sql.NullString
	err = s.db.QueryRow(`SELECT description, goal FROM explorations WHERE id=$1`, s.expID).Scan(&desc, &goal)
	return desc.String, goal, err
}

// AddNode inserts a typed node and its anchors in one transaction.
func (s *ExplorationStore) AddNode(kind string, payload map[string]any, priority int, state, origin string, anchors []int64) (int64, error) {
	raw, _ := json.Marshal(payload)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		s.expID, kind, string(raw), priority, state, origin).Scan(&id); err != nil {
		return 0, err
	}
	for _, anchor := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2)
ON CONFLICT DO NOTHING`, id, anchor); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// AddIntent writes an open intent; an empty origin defaults to the planner.
func (s *ExplorationStore) AddIntent(payload map[string]any, priority int, anchors []int64, origin string) (int64, error) {
	if origin == "" {
		origin = "planner"
	}
	return s.AddNode(KindIntent, payload, priority, "open", origin, anchors)
}

// AddGoal writes an open goal node.
func (s *ExplorationStore) AddGoal(payload map[string]any, origin string) (int64, error) {
	return s.AddNode(KindGoal, payload, 0, "open", origin, nil)
}

// OriginFactID returns the task-root origin fact, or 0 when the exploration has
// none (legacy roots or a bare test exploration).
func (s *ExplorationStore) OriginFactID() (int64, error) {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='fact' AND state='origin' ORDER BY id LIMIT 1`, s.expID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// Anchor records a node→asset provenance edge. Non-positive ids are ignored.
func (s *ExplorationStore) Anchor(nodeID, assetID int64) error {
	if nodeID <= 0 || assetID <= 0 {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2)
ON CONFLICT DO NOTHING`, nodeID, assetID)
	return err
}

// Link adds a typed edge, idempotently.
func (s *ExplorationStore) Link(from int64, rel string, to int64) error {
	_, err := s.db.Exec(`
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id) VALUES ($1,$2,$3,$4)
ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`, s.expID, from, rel, to)
	return err
}

// SetNodeState writes any node's state, clears the block reason and invalidates
// folded digests by bumping content_version.
func (s *ExplorationStore) SetNodeState(id int64, state string) error {
	_, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, blocked_reason=NULL, content_version=content_version+1
WHERE id=$2 AND exploration_id=$3`, state, id, s.expID)
	return err
}

// UpdateGoalPayload replaces a goal payload with new text and an optional
// vulnerability class.
func (s *ExplorationStore) UpdateGoalPayload(id int64, text, vulnclass string) error {
	payload := map[string]any{"text": text}
	if vulnclass != "" {
		payload["vulnclass"] = vulnclass
	}
	raw, _ := json.Marshal(payload)
	res, err := s.db.Exec(`UPDATE exploration_nodes SET payload=$1
WHERE id=$2 AND exploration_id=$3 AND kind='goal'`, string(raw), id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("goal does not exist")
	}
	return nil
}

// DeleteGoal hard-deletes a goal; edges and anchors cascade.
func (s *ExplorationStore) DeleteGoal(id int64) error {
	res, err := s.db.Exec(`DELETE FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='goal'`, id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("goal does not exist")
	}
	return nil
}

// ReopenIntent reopens one unsuccessfully finished intent; done/open/running are
// untouched.
func (s *ExplorationStore) ReopenIntent(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', completed_at=NULL, blocked_reason=NULL
WHERE id=$1 AND exploration_id=$2 AND kind='intent'
  AND state IN ('blocked','exhausted','stopped')`, id, s.expID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReopenBlockedIntents reopens every blocked intent and returns the count.
func (s *ExplorationStore) ReopenBlockedIntents() (int64, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', completed_at=NULL, blocked_reason=NULL
WHERE exploration_id=$1 AND kind='intent' AND state='blocked'`, s.expID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func intentStateTerminal(state string) bool {
	switch state {
	case "done", "blocked", "exhausted", "stopped":
		return true
	}
	return false
}

// SetIntentState writes an intent state; terminal states stamp completed_at.
func (s *ExplorationStore) SetIntentState(id int64, state string) error {
	_, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, blocked_reason=NULL, content_version=content_version+1,
    completed_at = CASE WHEN $4 THEN now() ELSE NULL END
WHERE id=$2 AND exploration_id=$3 AND kind='intent'`,
		state, id, s.expID, intentStateTerminal(state))
	return err
}

// CompareAndSetIntentState transitions an intent only from expected and reports
// whether this call won.
func (s *ExplorationStore) CompareAndSetIntentState(id int64, expected, state string) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, blocked_reason=NULL, content_version=content_version+1,
    completed_at = CASE WHEN $5 THEN now() ELSE NULL END
WHERE id=$2 AND exploration_id=$3 AND kind='intent' AND state=$4`,
		state, id, s.expID, expected, intentStateTerminal(state))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// IntentCleanup summarizes the blackboard rows removed with a hard delete.
type IntentCleanup struct {
	Intents    int64 `json:"intents"`
	Facts      int64 `json:"facts"`
	Findings   int64 `json:"findings"`
	Activities int64 `json:"activities"`
}

// SoftDeleteIntent moves an open/running/paused intent to state deleted, keeps
// its lineage, and returns the prior summary for the planner notification.
func (s *ExplorationStore) SoftDeleteIntent(id int64, reason string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	var state string
	var rawPayload []byte
	if err := tx.QueryRow(`SELECT state, payload FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent' FOR UPDATE`, id, s.expID).Scan(&state, &rawPayload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("intent not found")
		}
		return "", err
	}
	if state != "running" && state != "paused" && state != "open" {
		return "", fmt.Errorf("%w: intent state %s cannot be deleted", ErrIntentStateConflict, state)
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes
SET state='deleted', delete_reason=$3, blocked_reason=NULL,
    content_version=content_version+1, completed_at=now()
WHERE id=$1 AND exploration_id=$2`, id, s.expID, reason); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE runtime_agents
SET state=$3, lease_owner='', lease_expires_at=NULL
WHERE exploration_id=$1 AND intent_id=$2`, s.expID, id, RuntimeStateStopped); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM side_question_sessions WHERE intent_id=$1`, id); err != nil {
		return "", err
	}

	var summary string
	var payload map[string]any
	if json.Unmarshal(rawPayload, &payload) == nil {
		summary, _ = payload["summary"].(string)
	}
	return summary, tx.Commit()
}

// CancelIntent hard-deletes an intent and the nodes exclusively supported by it.
// Goals and origin facts are protected; shared descendants survive. Irreversible
// token metering is preserved as per-day rollup rows.
func (s *ExplorationStore) CancelIntent(id int64) (IntentCleanup, error) {
	var out IntentCleanup
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	if err := tx.QueryRow(`SELECT 1 FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent' FOR UPDATE`, id, s.expID).Scan(new(int)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, fmt.Errorf("intent not found")
		}
		return out, err
	}

	kinds := map[int64]string{}
	protected := map[int64]bool{}
	nodeRows, err := tx.Query(`SELECT id, kind, state FROM exploration_nodes WHERE exploration_id=$1`, s.expID)
	if err != nil {
		return out, err
	}
	for nodeRows.Next() {
		var nodeID int64
		var kind, state string
		if err := nodeRows.Scan(&nodeID, &kind, &state); err != nil {
			nodeRows.Close()
			return out, err
		}
		kinds[nodeID] = kind
		if kind == KindGoal || (kind == KindFact && state == StateOrigin) {
			protected[nodeID] = true
		}
	}
	nodeRows.Close()
	if err := nodeRows.Err(); err != nil {
		return out, err
	}

	parentsOf := map[int64][]int64{}
	downOf := map[int64][]int64{}
	edgeRows, err := tx.Query(`SELECT src_id, rel, dst_id FROM exploration_edges WHERE exploration_id=$1`, s.expID)
	if err != nil {
		return out, err
	}
	for edgeRows.Next() {
		var src, dst int64
		var rel string
		if err := edgeRows.Scan(&src, &rel, &dst); err != nil {
			edgeRows.Close()
			return out, err
		}
		parentsOf[dst] = append(parentsOf[dst], src)
		if rel == RelYields || rel == RelDerivedFrom {
			downOf[src] = append(downOf[src], dst)
		}
	}
	edgeRows.Close()
	if err := edgeRows.Err(); err != nil {
		return out, err
	}

	deleted := map[int64]bool{id: true}
	for changed := true; changed; {
		changed = false
		for src := range deleted {
			for _, dst := range downOf[src] {
				if deleted[dst] || protected[dst] {
					continue
				}
				exclusive := true
				for _, parent := range parentsOf[dst] {
					if !deleted[parent] {
						exclusive = false
						break
					}
				}
				if exclusive {
					deleted[dst] = true
					changed = true
				}
			}
		}
	}

	var ids, intentIDs, findingIDs []int64
	for nodeID := range deleted {
		ids = append(ids, nodeID)
		switch kinds[nodeID] {
		case KindIntent:
			intentIDs = append(intentIDs, nodeID)
			out.Intents++
		case KindFact:
			out.Facts++
		case KindFinding:
			findingIDs = append(findingIDs, nodeID)
			out.Findings++
		}
	}

	for _, intentID := range intentIDs {
		buckets, err := intentTokenRollup(tx, s.expID, intentID)
		if err != nil {
			return out, err
		}
		res, err := tx.Exec(`DELETE FROM activity WHERE exploration_id=$1 AND node_id=$2`, s.expID, intentID)
		if err != nil {
			return out, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			out.Activities += n
		}
		for _, bucket := range buckets {
			metadata, _ := json.Marshal(map[string]any{
				"cancelled_intent_id": intentID,
				"token_day":           bucket.Day.Format(time.DateOnly),
				"token_rollup":        true,
			})
			if _, err := tx.Exec(`INSERT INTO activity(
exploration_id, worker, kind, summary, metadata,
input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at)
VALUES ($1,'token-ledger','result',$2,$3,$4,$5,$6,$7,$8)`,
				s.expID, fmt.Sprintf("Token metering for cancelled intent #%d", intentID), metadata,
				bucket.Usage.InputTokens, bucket.Usage.OutputTokens,
				bucket.Usage.CacheReadTokens, bucket.Usage.CacheWriteTokens, bucket.Day); err != nil {
				return out, err
			}
		}
		if _, err := tx.Exec(`DELETE FROM side_question_sessions WHERE intent_id=$1`, intentID); err != nil {
			return out, err
		}
	}

	for _, findingID := range findingIDs {
		if _, err := tx.Exec(`DELETE FROM findings WHERE node_id=$1`, findingID); err != nil {
			return out, err
		}
	}

	var removed int64
	for _, nodeID := range ids {
		res, err := tx.Exec(`DELETE FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, nodeID, s.expID)
		if err != nil {
			return out, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			removed += n
		}
	}
	if removed != int64(len(ids)) {
		return out, fmt.Errorf("intent cleanup changed concurrently")
	}
	return out, tx.Commit()
}

type tokenUsageBucket struct {
	Day   time.Time
	Usage TokenUsage
}

// intentTokenRollup books exactly-once usage per UTC day. An authoritative
// result is any result row carrying at least one usage column. A result without
// usage falls back to the latest cumulative usage frame, dated at the result. A
// trailing usage frame means the run was interrupted before its result.
func intentTokenRollup(tx *sql.Tx, explorationID, intentID int64) ([]tokenUsageBucket, error) {
	rows, err := tx.Query(`SELECT kind, input_tokens, output_tokens, cache_read_tokens,
cache_write_tokens, created_at FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND kind IN ('usage','result') ORDER BY id`, explorationID, intentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byDay := map[time.Time]TokenUsage{}
	add := func(at time.Time, usage TokenUsage) {
		if usage.InputTokens == 0 && usage.OutputTokens == 0 &&
			usage.CacheReadTokens == 0 && usage.CacheWriteTokens == 0 {
			return
		}
		utc := at.UTC()
		day := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
		total := byDay[day]
		total.add(usage)
		byDay[day] = total
	}

	var pending TokenUsage
	var pendingAt time.Time
	hasPending := false
	for rows.Next() {
		var kind string
		var input, output, read, write sql.NullInt64
		var createdAt time.Time
		if err := rows.Scan(&kind, &input, &output, &read, &write, &createdAt); err != nil {
			return nil, err
		}
		current := TokenUsage{
			InputTokens:      int(input.Int64),
			OutputTokens:     int(output.Int64),
			CacheReadTokens:  int(read.Int64),
			CacheWriteTokens: int(write.Int64),
		}
		hasCurrent := input.Valid || output.Valid || read.Valid || write.Valid
		if kind == "usage" {
			if hasCurrent {
				pending, pendingAt, hasPending = current, createdAt, true
			}
			continue
		}

		if hasCurrent {
			// Fill only dimensions a partially populated legacy result omits.
			if hasPending {
				if !input.Valid {
					current.InputTokens = pending.InputTokens
				}
				if !output.Valid {
					current.OutputTokens = pending.OutputTokens
				}
				if !read.Valid {
					current.CacheReadTokens = pending.CacheReadTokens
				}
				if !write.Valid {
					current.CacheWriteTokens = pending.CacheWriteTokens
				}
			}
			add(createdAt, current)
		} else if hasPending {
			add(createdAt, pending)
		}
		pending, pendingAt, hasPending = TokenUsage{}, time.Time{}, false
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if hasPending {
		add(pendingAt, pending)
	}

	buckets := make([]tokenUsageBucket, 0, len(byDay))
	for day, usage := range byDay {
		buckets = append(buckets, tokenUsageBucket{Day: day, Usage: usage})
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].Day.Before(buckets[j].Day) })
	return buckets, nil
}

func (u *TokenUsage) add(other TokenUsage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
}

const nodeCols = `id, kind, payload, priority, state, COALESCE(origin,''), COALESCE(owner,''),
COALESCE(blocked_reason,''), COALESCE(delete_reason,''), created_at`

func scanNode(row interface{ Scan(...any) error }) (*Node, error) {
	var node Node
	var payload []byte
	if err := row.Scan(&node.ID, &node.Kind, &payload, &node.Priority, &node.State,
		&node.Origin, &node.Owner, &node.BlockedReason, &node.DeleteReason, &node.CreatedAt); err != nil {
		return nil, err
	}
	node.Payload = json.RawMessage(payload)
	return &node, nil
}

func scanNodes(rows *sql.Rows) ([]*Node, error) {
	var out []*Node
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, node)
	}
	return out, rows.Err()
}

// ListByKind lists one kind newest-first.
func (s *ExplorationStore) ListByKind(kind string, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 ORDER BY id DESC LIMIT $3`, s.expID, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// IntentGoalCounts holds lightweight state counts for an exploration's intents
// and goals without loading full node payloads.
type IntentGoalCounts struct {
	RunningIntents int
	GoalsTotal     int
	GoalsMet       int
}

// CountIntentsAndGoals aggregates intent and goal state counts for expID in
// one grouped index query instead of fetching full node rows.
func (d *DB) CountIntentsAndGoals(expID int64) (IntentGoalCounts, error) {
	rows, err := d.Query(`
SELECT kind, state, COUNT(*)
FROM exploration_nodes
WHERE exploration_id = $1 AND kind IN ('intent', 'goal')
GROUP BY kind, state`, expID)
	if err != nil {
		return IntentGoalCounts{}, err
	}
	defer rows.Close()
	var counts IntentGoalCounts
	for rows.Next() {
		var kind, state string
		var n int
		if err := rows.Scan(&kind, &state, &n); err != nil {
			return IntentGoalCounts{}, err
		}
		switch kind {
		case KindIntent:
			if state == "running" {
				counts.RunningIntents += n
			}
		case KindGoal:
			counts.GoalsTotal += n
			if state == "met" {
				counts.GoalsMet += n
			}
		}
	}
	return counts, rows.Err()
}

// CountIntentsAndGoals aggregates intent and goal state counts for this store.
func (s *ExplorationStore) CountIntentsAndGoals() (IntentGoalCounts, error) {
	return s.db.CountIntentsAndGoals(s.expID)
}

// ListBlockedIntents returns only blocked intent rows for expID.
func (d *DB) ListBlockedIntents(expID int64) ([]*Node, error) {
	rows, err := d.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='blocked' ORDER BY id DESC`, expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// ListBlockedIntents returns only blocked intent rows for this exploration.
func (s *ExplorationStore) ListBlockedIntents() ([]*Node, error) {
	return s.db.ListBlockedIntents(s.expID)
}

// ListByKindPage returns one reverse page of a kind and reports older history.
func (s *ExplorationStore) ListByKindPage(kind string, before int64, limit int) ([]*Node, bool, error) {
	if limit <= 0 {
		limit = 300
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 AND ($3 <= 0 OR id < $3)
ORDER BY id DESC LIMIT $4`, s.expID, kind, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(nodes) > limit
	if hasMore {
		nodes = nodes[:limit]
	}
	return nodes, hasMore, nil
}

// listByKindPageFiltered returns a limit+1 page with an optional summary filter
// so callers can detect more history.
func (s *ExplorationStore) listByKindPageFiltered(kind string, before int64, limit int, q string) ([]*Node, error) {
	where := `exploration_id=$1 AND kind=$2 AND ($3 <= 0 OR id < $3)`
	args := []any{s.expID, kind, before}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(` AND payload->>'summary' ILIKE $%d`, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes WHERE `+where+
		` ORDER BY id DESC LIMIT $`+fmt.Sprint(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// countByKindFiltered counts a kind under the same optional summary filter.
func (s *ExplorationStore) countByKindFiltered(kind, q string) (int, error) {
	where := `exploration_id=$1 AND kind=$2`
	args := []any{s.expID, kind}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(` AND payload->>'summary' ILIKE $%d`, len(args))
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes WHERE `+where, args...).Scan(&n)
	return n, err
}

// CountFinishedIntents counts done/blocked/exhausted intents (stopped excluded).
func (s *ExplorationStore) CountFinishedIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('done','blocked','exhausted')`, s.expID).Scan(&n)
	return n, err
}

// CountOpenIntents counts claimable intents.
func (s *ExplorationStore) CountOpenIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='open'`, s.expID).Scan(&n)
	return n, err
}

// GetNode returns one node, or nil,nil when absent.
func (s *ExplorationStore) GetNode(id int64) (*Node, error) {
	node, err := scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2`, id, s.expID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return node, err
}

// Nodes lists all nodes oldest-first for graph visualization.
func (s *ExplorationStore) Nodes(limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 ORDER BY id LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// NodeFilter narrows NodesPage; zero fields include every value.
type NodeFilter struct {
	Kinds  []string
	States []string
	Query  string
	Asc    bool
}

// NodesPage returns one page and the total match count.
func (s *ExplorationStore) NodesPage(f NodeFilter, page, size int) ([]*Node, int, error) {
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = 20
	}
	if size > 200 {
		size = 200
	}

	conditions := []string{"exploration_id=$1"}
	args := []any{s.expID}
	addIn := func(column string, values []string) {
		if len(values) == 0 {
			return
		}
		marks := make([]string, 0, len(values))
		for _, value := range values {
			args = append(args, value)
			marks = append(marks, "$"+fmt.Sprint(len(args)))
		}
		conditions = append(conditions, column+" IN ("+strings.Join(marks, ",")+")")
	}
	addIn("kind", f.Kinds)
	addIn("state", f.States)
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+q+"%")
		mark := "$" + fmt.Sprint(len(args))
		matches := []string{"payload::text ILIKE " + mark, "COALESCE(origin,'') ILIKE " + mark}
		if id, err := strconv.ParseInt(strings.TrimPrefix(q, "#"), 10, 64); err == nil {
			args = append(args, id)
			matches = append(matches, "id = $"+fmt.Sprint(len(args)))
		}
		conditions = append(conditions, "("+strings.Join(matches, " OR ")+")")
	}
	where := " WHERE " + strings.Join(conditions, " AND ")

	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := "DESC"
	if f.Asc {
		order = "ASC"
	}
	args = append(args, size, (page-1)*size)
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes`+where+
		` ORDER BY id `+order+` LIMIT $`+fmt.Sprint(len(args)-1)+` OFFSET $`+fmt.Sprint(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, 0, err
	}
	return nodes, total, nil
}

// NodesByIDs loads the named nodes in id order.
func (s *ExplorationStore) NodesByIDs(ids []int64) ([]*Node, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := append([]any{s.expID}, int64Args(ids)...)
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND id IN (`+marks(2, len(ids))+`) ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// marks renders "$start,$start+1,…" for n placeholders.
func marks(start, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = "$" + strconv.Itoa(start+i)
	}
	return strings.Join(out, ",")
}

func int64Args(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// EdgesTouching returns every edge with one end among ids.
func (s *ExplorationStore) EdgesTouching(ids []int64) ([]Edge, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := append([]any{s.expID}, int64Args(ids)...)
	list := marks(2, len(ids))
	rows, err := s.db.Query(`SELECT src_id, rel, dst_id FROM exploration_edges
WHERE exploration_id=$1 AND (src_id IN (`+list+`) OR dst_id IN (`+list+`))`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEdges(rows)
}

// Edge is one exploration edge row.
type Edge struct {
	From int64
	Rel  string
	To   int64
}

func scanEdges(rows *sql.Rows) ([]Edge, error) {
	var out []Edge
	for rows.Next() {
		var edge Edge
		if err := rows.Scan(&edge.From, &edge.Rel, &edge.To); err != nil {
			return nil, err
		}
		out = append(out, edge)
	}
	return out, rows.Err()
}

// Edges lists exploration edges.
func (s *ExplorationStore) Edges(limit int) ([]Edge, error) {
	if limit <= 0 {
		limit = 5000
	}
	rows, err := s.db.Query(`SELECT src_id, rel, dst_id FROM exploration_edges
WHERE exploration_id=$1 LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEdges(rows)
}

// FactsYielded returns the fact ids an intent produced, oldest first.
func (s *ExplorationStore) FactsYielded(intentID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT n.id FROM exploration_edges e
JOIN exploration_nodes n ON n.id=e.dst_id AND n.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel=$3 AND n.kind=$4
ORDER BY n.id`, s.expID, intentID, RelYields, KindFact)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FindingLineage returns the node, every ancestor reached backwards, and the
// edges internal to that set.
func (s *ExplorationStore) FindingLineage(nodeID int64) ([]*Node, []Edge, error) {
	const ancestors = `WITH RECURSIVE anc(id) AS (
    SELECT $2::bigint
  UNION
    SELECT e.src_id FROM exploration_edges e
    JOIN anc ON e.dst_id = anc.id
    WHERE e.exploration_id = $1
)`
	nodeRows, err := s.db.Query(ancestors+`
SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id = $1 AND id IN (SELECT id FROM anc) ORDER BY id`, s.expID, nodeID)
	if err != nil {
		return nil, nil, err
	}
	defer nodeRows.Close()
	nodes, err := scanNodes(nodeRows)
	_ = nodeRows.Close()
	if err != nil {
		return nil, nil, err
	}
	if len(nodes) == 0 {
		return nil, nil, nil
	}
	edgeRows, err := s.db.Query(ancestors+`
SELECT src_id, rel, dst_id FROM exploration_edges
WHERE exploration_id = $1
  AND src_id IN (SELECT id FROM anc) AND dst_id IN (SELECT id FROM anc)`, s.expID, nodeID)
	if err != nil {
		return nil, nil, err
	}
	defer edgeRows.Close()
	edges, err := scanEdges(edgeRows)
	return nodes, edges, err
}

// FindingIntents maps each finding to its producing intent.
func (s *ExplorationStore) FindingIntents() (map[int64]int64, error) {
	return s.findingIntents(false)
}

// FindingIntentsTerminal maps only findings whose producing intent is terminal.
func (s *ExplorationStore) FindingIntentsTerminal() (map[int64]int64, error) {
	return s.findingIntents(true)
}

func (s *ExplorationStore) findingIntents(terminalOnly bool) (map[int64]int64, error) {
	query := `SELECT e.dst_id, e.src_id FROM exploration_edges e
JOIN exploration_nodes finding ON finding.id=e.dst_id AND finding.exploration_id=e.exploration_id`
	args := []any{s.expID, RelYields}
	if terminalOnly {
		query += `
JOIN exploration_nodes intent ON intent.id=e.src_id AND intent.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel=$2 AND finding.kind='finding'
  AND intent.kind='intent' AND intent.state IN ('done','blocked','exhausted','stopped')`
	} else {
		query += `
WHERE e.exploration_id=$1 AND e.rel=$2 AND finding.kind='finding'`
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var findingID, intentID int64
		if err := rows.Scan(&findingID, &intentID); err != nil {
			return nil, err
		}
		out[findingID] = intentID
	}
	return out, rows.Err()
}

// Frontier returns open intents by priority, FIFO within a priority.
func (s *ExplorationStore) Frontier(limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='open'
ORDER BY priority DESC, id ASC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// HasActiveIntent reports an open or running intent.
func (s *ExplorationStore) HasActiveIntent() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running'))`, s.expID).Scan(&exists)
	return exists, err
}

// HasOpenGoal reports an open goal.
func (s *ExplorationStore) HasOpenGoal() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND state='open')`, s.expID).Scan(&exists)
	return exists, err
}

// OpenGoalFingerprint returns the sorted open-goal ids, comma-joined.
func (s *ExplorationStore) OpenGoalFingerprint() (string, error) {
	rows, err := s.db.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND state='open' ORDER BY id`, s.expID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return strings.Join(ids, ","), rows.Err()
}

// ClaimIntent atomically moves one open intent to running and returns the
// claimed intent with its fenced identity. A nil claim means the race was lost
// or the intent is not open.
func (s *ExplorationStore) ClaimIntent(id int64, owner string) (*RuntimeIntentClaim, error) {
	return s.claimRuntimeIntent(id, owner)
}

// Stats counts nodes by kind.
func (s *ExplorationStore) Stats() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT kind, COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 GROUP BY kind`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		out[kind] = count
	}
	return out, rows.Err()
}

const activityCols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''),
COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), metadata, created_at,
input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg`

func scanActivity(row interface{ Scan(...any) error }) (Activity, error) {
	var a Activity
	err := row.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError,
		&a.Summary, &a.Metadata, &a.CreatedAt, &a.InputTokens, &a.OutputTokens,
		&a.CacheReadTokens, &a.CacheWriteTokens, &a.MainSeg)
	return a, err
}

// AppendActivity records one worker step and returns its id.
func (s *ExplorationStore) AppendActivity(a Activity) (int64, error) {
	metadata := a.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	var id int64
	err := s.db.QueryRow(`
INSERT INTO activity(exploration_id, node_id, worker, kind, tool, tool_use_id, is_error,
summary, detail, metadata, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg)
VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7,NULLIF($8,''),
NULLIF($9,''),$10,$11,$12,$13,$14,$15) RETURNING id`,
		s.expID, a.NodeID, utf8Clean(a.Worker), utf8Clean(a.Kind), utf8Clean(a.Tool),
		utf8Clean(a.ToolUseID), a.IsError, utf8Clean(a.Summary), utf8Clean(a.Detail),
		metadata, a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens,
		a.MainSeg).Scan(&id)
	return id, err
}

// ExplorationDiag explains a failed activity foreign key at the call site.
func (d *DB) ExplorationDiag(expID int64) (expExists bool, taskRefs int, maxExpID int64, err error) {
	err = d.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM explorations WHERE id=$1),
		(SELECT COUNT(*) FROM tasks WHERE exploration_id=$1),
		COALESCE((SELECT MAX(id) FROM explorations),0)`, expID).Scan(&expExists, &taskRefs, &maxExpID)
	return
}

// TokenTotal sums result tokens for this exploration.
func (s *ExplorationStore) TokenTotal() (TokenUsage, error) {
	var usage TokenUsage
	err := s.db.QueryRow(`SELECT COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
FROM activity WHERE exploration_id=$1 AND kind='result'`, s.expID).
		Scan(&usage.InputTokens, &usage.OutputTokens, &usage.CacheReadTokens, &usage.CacheWriteTokens)
	return usage, err
}

// TokenTotalsAll returns result token totals for every exploration.
func (d *DB) TokenTotalsAll() (map[int64]TokenUsage, error) {
	rows, err := d.Query(`SELECT exploration_id, COALESCE(SUM(input_tokens),0),
COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read_tokens),0),
COALESCE(SUM(cache_write_tokens),0)
FROM activity WHERE kind='result' GROUP BY exploration_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TokenUsage{}
	for rows.Next() {
		var explorationID int64
		var usage TokenUsage
		if err := rows.Scan(&explorationID, &usage.InputTokens, &usage.OutputTokens,
			&usage.CacheReadTokens, &usage.CacheWriteTokens); err != nil {
			return nil, err
		}
		out[explorationID] = usage
	}
	return out, rows.Err()
}

// LastActivityAll returns each exploration's latest activity epoch.
func (d *DB) LastActivityAll() (map[int64]int64, error) {
	rows, err := d.Query(`SELECT exploration_id, EXTRACT(EPOCH FROM MAX(created_at))::bigint
FROM activity GROUP BY exploration_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var explorationID, at int64
		if err := rows.Scan(&explorationID, &at); err != nil {
			return nil, err
		}
		out[explorationID] = at
	}
	return out, rows.Err()
}

// GoalCounts is a goal total/met pair.
type GoalCounts struct{ Total, Met int }

// FindingSeverityCounts buckets findings by severity.
type FindingSeverityCounts struct{ Critical, High, Medium, Low int }

// TaskListMetrics holds task-list aggregates.
type TaskListMetrics struct {
	Tokens         TokenUsage
	LastActivity   int64
	Goals          GoalCounts
	RunningIntents int
	Findings       FindingSeverityCounts
}

// TaskListMetricsAll returns list aggregates for every live task.
func (d *DB) TaskListMetricsAll() (map[int64]TaskListMetrics, error) {
	rows, err := d.Query(`
		SELECT task.exploration_id,
		       COALESCE(token_metrics.input_tokens,0),
		       COALESCE(token_metrics.output_tokens,0),
		       COALESCE(token_metrics.cache_read_tokens,0),
		       COALESCE(token_metrics.cache_write_tokens,0),
		       COALESCE(latest_activity.created_at,0),
		       COALESCE(goal_metrics.total,0), COALESCE(goal_metrics.met,0),
		       COALESCE(intent_metrics.running,0),
		       COALESCE(finding_metrics.critical,0), COALESCE(finding_metrics.high,0),
		       COALESCE(finding_metrics.medium,0), COALESCE(finding_metrics.low,0)
		FROM tasks task
		LEFT JOIN LATERAL (
			SELECT SUM(input_tokens) AS input_tokens, SUM(output_tokens) AS output_tokens,
			       SUM(cache_read_tokens) AS cache_read_tokens, SUM(cache_write_tokens) AS cache_write_tokens
			FROM activity WHERE exploration_id=task.exploration_id AND kind='result'
		) token_metrics ON true
		LEFT JOIN LATERAL (
			SELECT EXTRACT(EPOCH FROM created_at)::bigint AS created_at
			FROM activity WHERE exploration_id=task.exploration_id
			ORDER BY created_at DESC LIMIT 1
		) latest_activity ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE state='met') AS met
			FROM exploration_nodes WHERE exploration_id=task.exploration_id AND kind='goal'
		) goal_metrics ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) AS running FROM exploration_nodes
			WHERE exploration_id=task.exploration_id AND kind='intent' AND state='running'
		) intent_metrics ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE severity='critical') AS critical,
			       COUNT(*) FILTER (WHERE severity='high') AS high,
			       COUNT(*) FILTER (WHERE severity='medium') AS medium,
			       COUNT(*) FILTER (WHERE severity='low') AS low
			FROM findings WHERE task_id=task.id
		) finding_metrics ON true
		WHERE task.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TaskListMetrics{}
	for rows.Next() {
		var explorationID int64
		var metrics TaskListMetrics
		if err := rows.Scan(&explorationID, &metrics.Tokens.InputTokens,
			&metrics.Tokens.OutputTokens, &metrics.Tokens.CacheReadTokens,
			&metrics.Tokens.CacheWriteTokens, &metrics.LastActivity, &metrics.Goals.Total,
			&metrics.Goals.Met, &metrics.RunningIntents, &metrics.Findings.Critical,
			&metrics.Findings.High, &metrics.Findings.Medium, &metrics.Findings.Low); err != nil {
			return nil, err
		}
		out[explorationID] = metrics
	}
	return out, rows.Err()
}

// TaskSessionMetric holds the lightweight per-exploration fields needed by the
// unified session index.
type TaskSessionMetric struct {
	LastActivity time.Time
	Findings     int
}

// TaskSessionMetricsAll returns latest activity and finding count for every
// live task, skipping the token, goal, and running-intent subqueries used by
// TaskListMetricsAll.
func (d *DB) TaskSessionMetricsAll() (map[int64]TaskSessionMetric, error) {
	rows, err := d.Query(`
		SELECT task.exploration_id,
		       latest_activity.created_at,
		       COALESCE(finding_metrics.total, 0)
		FROM tasks task
		LEFT JOIN LATERAL (
			SELECT created_at
			FROM activity WHERE exploration_id=task.exploration_id
			ORDER BY created_at DESC LIMIT 1
		) latest_activity ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE severity IN ('critical','high','medium','low')) AS total
			FROM findings WHERE task_id=task.id
		) finding_metrics ON true
		WHERE task.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TaskSessionMetric{}
	for rows.Next() {
		var explorationID int64
		var lastAct sql.NullTime
		var metric TaskSessionMetric
		if err := rows.Scan(&explorationID, &lastAct, &metric.Findings); err != nil {
			return nil, err
		}
		if lastAct.Valid {
			metric.LastActivity = lastAct.Time
		}
		out[explorationID] = metric
	}
	return out, rows.Err()
}

// GoalCountsAll returns goal totals per exploration.

func (d *DB) GoalCountsAll() (map[int64]GoalCounts, error) {
	rows, err := d.Query(`SELECT exploration_id, COUNT(*), COUNT(*) FILTER (WHERE state='met')
FROM exploration_nodes WHERE kind='goal' GROUP BY exploration_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]GoalCounts{}
	for rows.Next() {
		var explorationID int64
		var goals GoalCounts
		if err := rows.Scan(&explorationID, &goals.Total, &goals.Met); err != nil {
			return nil, err
		}
		out[explorationID] = goals
	}
	return out, rows.Err()
}

// TokenStatsByWorker sums result tokens per worker.
func (s *ExplorationStore) TokenStatsByWorker() ([]TokenUsage, error) {
	rows, err := s.db.Query(`SELECT COALESCE(worker,''), COALESCE(SUM(input_tokens),0),
COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read_tokens),0),
COALESCE(SUM(cache_write_tokens),0)
FROM activity WHERE exploration_id=$1 AND kind='result'
GROUP BY worker ORDER BY worker`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenUsage{}
	for rows.Next() {
		var usage TokenUsage
		if err := rows.Scan(&usage.Worker, &usage.InputTokens, &usage.OutputTokens,
			&usage.CacheReadTokens, &usage.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, usage)
	}
	return out, rows.Err()
}

// TokenStatsBySession aggregates complete run history under UI session keys.
func (s *ExplorationStore) TokenStatsBySession() ([]SessionTokenUsage, error) {
	rows, err := s.db.Query(`SELECT
		CASE
			WHEN COALESCE(a.worker,'')='mainagent' THEN 'main:' || COALESCE(a.main_seg,0)::text
			WHEN COALESCE(a.worker,'')='planner' THEN 'plan'
			WHEN n.id IS NOT NULL THEN 'intent:' || n.id::text
			ELSE ''
		END AS session_key,
		COALESCE(SUM(a.input_tokens),0), COALESCE(SUM(a.output_tokens),0),
		COALESCE(SUM(a.cache_read_tokens),0), COALESCE(SUM(a.cache_write_tokens),0)
	FROM activity a
	LEFT JOIN exploration_nodes n
	  ON n.id=a.node_id AND n.exploration_id=a.exploration_id AND n.kind='intent'
	WHERE a.exploration_id=$1 AND a.kind='result'
	  AND (COALESCE(a.worker,'') IN ('mainagent','planner') OR n.id IS NOT NULL)
	GROUP BY session_key ORDER BY session_key`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionTokenUsage{}
	for rows.Next() {
		var usage SessionTokenUsage
		if err := rows.Scan(&usage.Session, &usage.InputTokens, &usage.OutputTokens,
			&usage.CacheReadTokens, &usage.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, usage)
	}
	return out, rows.Err()
}

const terminalActivityCols = `a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
COALESCE(a.tool,''), COALESCE(a.tool_use_id,''), a.is_error, COALESCE(a.summary,''),
a.created_at, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_write_tokens`

func scanTerminalActivity(row interface{ Scan(...any) error }) (Activity, error) {
	var a Activity
	err := row.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError,
		&a.Summary, &a.CreatedAt, &a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens)
	return a, err
}

// ActivityList returns steps after the cursor, optionally node-scoped, and the
// new cursor.
func (s *ExplorationStore) ActivityList(nodeID *int64, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 300
	}
	var rows *sql.Rows
	var err error
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+activityCols+` FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND id>$3 ORDER BY id LIMIT $4`,
			s.expID, *nodeID, sinceID, limit)
	} else {
		rows, err = s.db.Query(`SELECT `+activityCols+` FROM activity
WHERE exploration_id=$1 AND id>$2 ORDER BY id LIMIT $3`, s.expID, sinceID, limit)
	}
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		activity, err := scanActivity(rows)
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

// ActivityListForTerminalIntent reads an inherited worker trace while its intent
// is terminal, excluding model-reasoning and accounting rows.
func (s *ExplorationStore) ActivityListForTerminalIntent(nodeID, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 300
	}
	rows, err := s.db.Query(`SELECT `+terminalActivityCols+` FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.node_id=$2 AND a.id>$3
  AND n.kind='intent' AND n.state IN ('done','blocked','exhausted','stopped')
  AND a.kind NOT IN ('thinking','usage')
ORDER BY a.id LIMIT $4`, s.expID, nodeID, sinceID, limit)
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		activity, err := scanTerminalActivity(rows)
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

// ActivitySessionFilter selects one session in an activity stream. Exactly one
// selector is meaningful; the zero value selects the whole task.
type ActivitySessionFilter struct {
	Worker  string
	NodeID  *int64
	Main    bool
	MainSeg *int
}

func (f ActivitySessionFilter) cond(argStart int) (string, []any) {
	switch {
	case f.NodeID != nil:
		return fmt.Sprintf(" AND node_id=$%d", argStart), []any{*f.NodeID}
	case f.Main:
		seg := 0
		if f.MainSeg != nil {
			seg = *f.MainSeg
		}
		if seg == 0 {
			return " AND worker='mainagent' AND (main_seg IS NULL OR main_seg = 0)", nil
		}
		return fmt.Sprintf(" AND worker='mainagent' AND main_seg=$%d", argStart), []any{seg}
	case f.Worker != "":
		return fmt.Sprintf(" AND worker=$%d", argStart), []any{f.Worker}
	default:
		return "", nil
	}
}

// ActivityPage returns one newest-first window, reversed to id order, and
// whether older history exists.
func (s *ExplorationStore) ActivityPage(f ActivitySessionFilter, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	args := []any{s.expID}
	cond, condArgs := f.cond(len(args) + 1)
	args = append(args, condArgs...)
	beforeCond := ""
	if before > 0 {
		beforeArg := len(args) + 1
		args = append(args, before)
		beforeCond = fmt.Sprintf(" AND id < $%d", beforeArg)
	}
	limitArg := len(args) + 1
	args = append(args, limit+1)
	rows, err := s.db.Query(fmt.Sprintf(`SELECT `+activityCols+` FROM activity
WHERE exploration_id=$1%s%s
ORDER BY id DESC LIMIT $%d`, cond, beforeCond, limitArg), args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	desc := []Activity{}
	for rows.Next() {
		activity, err := scanActivity(rows)
		if err != nil {
			return nil, false, err
		}
		desc = append(desc, activity)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	out := make([]Activity, len(desc))
	for i, activity := range desc {
		out[len(desc)-1-i] = activity
	}
	return out, hasMore, nil
}

// ActivityPageForTerminalIntent is the inherited page boundary.
func (s *ExplorationStore) ActivityPageForTerminalIntent(nodeID, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	args := []any{s.expID, nodeID}
	beforeCond := ""
	if before > 0 {
		args = append(args, before)
		beforeCond = "\n  AND a.id < $3"
	}
	args = append(args, limit+1)
	rows, err := s.db.Query(fmt.Sprintf(`SELECT `+terminalActivityCols+` FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.node_id=$2
  AND n.kind='intent' AND n.state IN ('done','blocked','exhausted','stopped')
  AND a.kind NOT IN ('thinking','usage')%s
ORDER BY a.id DESC LIMIT $%d`, beforeCond, len(args)), args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	desc := []Activity{}
	for rows.Next() {
		activity, err := scanTerminalActivity(rows)
		if err != nil {
			return nil, false, err
		}
		desc = append(desc, activity)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	out := make([]Activity, len(desc))
	for i, activity := range desc {
		out[len(desc)-1-i] = activity
	}
	return out, hasMore, nil
}

// ActivityMaxID returns the task-level SSE snapshot cursor.
func (s *ExplorationStore) ActivityMaxID() (int64, error) {
	var max sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(id) FROM activity WHERE exploration_id=$1`, s.expID).Scan(&max)
	return max.Int64, err
}

// MainSession is one resettable main-agent conversation segment.
type MainSession struct {
	Seq       int       `json:"seq"`
	CreatedAt time.Time `json:"created_at"`
}

// CurrentMainSeg returns the highest explicit segment (0 when none).
func (s *ExplorationStore) CurrentMainSeg() (int, error) {
	var seg int
	err := s.db.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM main_sessions
WHERE exploration_id=$1`, s.expID).Scan(&seg)
	return seg, err
}

// ListMainSessions returns stored segments newest-first plus implicit segment 0.
func (s *ExplorationStore) ListMainSessions() ([]MainSession, error) {
	rows, err := s.db.Query(`SELECT seq, created_at FROM main_sessions
WHERE exploration_id=$1 ORDER BY seq DESC`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MainSession{}
	for rows.Next() {
		var session MainSession
		if err := rows.Scan(&session.Seq, &session.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return append(out, MainSession{Seq: 0}), nil
}

// NewMainSession creates the next explicit segment.
func (s *ExplorationStore) NewMainSession() (MainSession, error) {
	var session MainSession
	err := s.db.QueryRow(`INSERT INTO main_sessions(exploration_id, seq)
VALUES ($1, COALESCE((SELECT MAX(seq) FROM main_sessions WHERE exploration_id=$1),0)+1)
RETURNING seq, created_at`, s.expID).Scan(&session.Seq, &session.CreatedAt)
	return session, err
}

// ActivityDetail returns one step's full detail, or "" when absent.
func (s *ExplorationStore) ActivityDetail(id int64) (string, error) {
	var detail sql.NullString
	err := s.db.QueryRow(`SELECT detail FROM activity WHERE id=$1 AND exploration_id=$2`,
		id, s.expID).Scan(&detail)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return detail.String, err
}

const traceCols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''),
is_error, COALESCE(summary,'')`

func scanTrace(rows *sql.Rows) ([]Activity, error) {
	out := []Activity{}
	for rows.Next() {
		var activity Activity
		if err := rows.Scan(&activity.ID, &activity.NodeID, &activity.Worker, &activity.Kind,
			&activity.Tool, &activity.IsError, &activity.Summary); err != nil {
			return nil, err
		}
		out = append(out, activity)
	}
	return out, rows.Err()
}

// ActivityTrace lists one work's steps, summaries only.
func (s *ExplorationStore) ActivityTrace(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+traceCols+` FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND kind NOT IN ('thinking','usage')
ORDER BY id LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceForTerminalIntent lists an inherited work trace.
func (s *ExplorationStore) ActivityTraceForTerminalIntent(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.node_id=$2 AND n.kind='intent'
  AND n.state IN ('done','blocked','exhausted','stopped')
  AND a.kind NOT IN ('thinking','usage')
ORDER BY a.id LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceSearch searches summaries and details; a nil node searches all
// worker traces.
func (s *ExplorationStore) ActivityTraceSearch(nodeID *int64, q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	var rows *sql.Rows
	var err error
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+traceCols+` FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $3 OR detail ILIKE $3) ORDER BY id LIMIT $4`, s.expID, *nodeID, like, limit)
	} else {
		rows, err = s.db.Query(`SELECT `+traceCols+` FROM activity
WHERE exploration_id=$1 AND node_id IS NOT NULL AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $2 OR detail ILIKE $2) ORDER BY id LIMIT $3`, s.expID, like, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceSearchForTerminalIntent searches one inherited work.
func (s *ExplorationStore) ActivityTraceSearchForTerminalIntent(nodeID int64, q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.node_id=$2 AND n.kind='intent'
  AND n.state IN ('done','blocked','exhausted','stopped')
  AND a.kind NOT IN ('thinking','usage')
  AND (a.summary ILIKE $3 OR a.detail ILIKE $3)
ORDER BY a.id LIMIT $4`, s.expID, nodeID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceSearchTerminalIntents searches every terminal worker trace.
func (s *ExplorationStore) ActivityTraceSearchTerminalIntents(q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND n.kind='intent'
  AND n.state IN ('done','blocked','exhausted','stopped')
  AND a.kind NOT IN ('thinking','usage')
  AND (a.summary ILIKE $2 OR a.detail ILIKE $2)
ORDER BY a.id LIMIT $3`, s.expID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// AssetRef is a compact node anchored to an asset.
type AssetRef struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	State        string `json:"state"`
	Summary      string `json:"summary"`
	SourceTaskID int64  `json:"source_task_id,omitempty"`
	Inherited    bool   `json:"inherited,omitempty"`
}

// AssetRefs returns this exploration's intent/fact/finding refs to an asset,
// newest first.
func (s *ExplorationStore) AssetRefs(assetID int64) ([]AssetRef, error) {
	if assetID <= 0 {
		return []AssetRef{}, nil
	}
	rows, err := s.db.Query(`SELECT en.id, en.kind, en.state, en.payload
FROM exploration_anchors ea
JOIN exploration_nodes en ON en.id = ea.node_id
WHERE ea.asset_id = $1 AND en.exploration_id = $2
  AND en.kind IN ('intent','fact','finding')
ORDER BY en.id DESC`, assetID, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AssetRef{}
	for rows.Next() {
		var ref AssetRef
		var payload []byte
		if err := rows.Scan(&ref.ID, &ref.Kind, &ref.State, &payload); err != nil {
			return nil, err
		}
		var fields map[string]any
		_ = json.Unmarshal(payload, &fields)
		for _, key := range []string{"summary", "text"} {
			if value, ok := fields[key].(string); ok && strings.TrimSpace(value) != "" {
				ref.Summary = value
				break
			}
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// ActivityTraceSearchExcluding searches all worker traces except one owner.
func (s *ExplorationStore) ActivityTraceSearchExcluding(excludeNodeID int64, q string, limit int) ([]Activity, error) {
	if excludeNodeID <= 0 {
		return s.ActivityTraceSearch(nil, q, limit)
	}
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	rows, err := s.db.Query(`SELECT `+traceCols+` FROM activity
WHERE exploration_id=$1 AND node_id IS NOT NULL AND node_id <> $2
AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $3 OR detail ILIKE $3) ORDER BY id LIMIT $4`,
		s.expID, excludeNodeID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

const detailCols = `id, node_id, COALESCE(kind,''), COALESCE(tool,''), is_error, COALESCE(detail,'')`

func scanDetails(rows *sql.Rows) ([]Activity, error) {
	out := []Activity{}
	for rows.Next() {
		var activity Activity
		if err := rows.Scan(&activity.ID, &activity.NodeID, &activity.Kind,
			&activity.Tool, &activity.IsError, &activity.Detail); err != nil {
			return nil, err
		}
		out = append(out, activity)
	}
	return out, rows.Err()
}

// ActivityByIDs loads full details for specific steps, skipping thinking rows.
func (s *ExplorationStore) ActivityByIDs(ids []int64) ([]Activity, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := append([]any{s.expID}, int64Args(ids)...)
	rows, err := s.db.Query(`SELECT `+detailCols+` FROM activity
WHERE exploration_id=$1 AND kind<>'thinking' AND id IN (`+marks(2, len(ids))+`)
ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDetails(rows)
}

// ActivityByIDsForTerminalIntents loads inherited details, skipping thinking and
// usage rows and requiring a terminal intent.
func (s *ExplorationStore) ActivityByIDsForTerminalIntents(ids []int64) ([]Activity, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := append([]any{s.expID}, int64Args(ids)...)
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.kind,''), COALESCE(a.tool,''),
a.is_error, COALESCE(a.detail,'')
FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.kind NOT IN ('thinking','usage') AND n.kind='intent'
  AND n.state IN ('done','blocked','exhausted','stopped')
  AND a.id IN (`+marks(2, len(ids))+`) ORDER BY a.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDetails(rows)
}

// AddStandaloneFinding writes a finding row that survives task deletion.
func (s *ExplorationStore) AddStandaloneFinding(taskID, nodeID int64, vulnclass, name, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	return s.db.AddFinding(taskID, nodeID, vulnclass, name, severity, summary, evidence, worker, assetIDs)
}

// TaskScope returns the exploration's compiled scope and digest.
func (s *ExplorationStore) TaskScope() (source, digest string, err error) {
	return s.db.GetTaskScope(s.expID)
}
