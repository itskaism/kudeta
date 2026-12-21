// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Runtime agent states. A worker identity moves queued -> running -> idle (or
// paused); stopped retires it. The planner Coordinator uses the same states but
// has no intent and an uncapped generation.
const (
	RuntimeStateQueued  = "queued"
	RuntimeStateRunning = "running"
	RuntimeStateIdle    = "idle"
	RuntimeStatePaused  = "paused"
	RuntimeStateBlocked = "blocked"
	RuntimeStateStopped = "stopped"

	RuntimeKeyPlanner   = "planner"
	RuntimeKeyMainAgent = "mainagent"
	RuntimeKeyWorker    = "worker"

	RuntimeKindMessage = "message"
	RuntimeKindResult  = "result"

	RuntimeMessageQueued       = "queued"
	RuntimeMessageDelivered    = "delivered"
	RuntimeMessageAcknowledged = "acknowledged"
)

// Conservative runtime caps. They are exposed to the UI verbatim and enforced
// under engagement locks; exceeding one is always an explicit error, never a
// silent truncation or drop.
const (
	RuntimeMaxConcurrentWorkers = 4
	RuntimeMaxDepth             = 2
	RuntimeMaxLifetimeInstances = 32
	RuntimeMaxTurns             = 12
	RuntimeMaxGenerations       = 4
	RuntimeMaxMessageBytes      = 8192
	// A completion result is a summary of a whole run, not a chat line: it may
	// carry a 8192-token run output. It is still bounded for storage safety.
	RuntimeMaxResultBytes      = 32768
	RuntimeMaxContextBytes     = 16384
	RuntimeMaxAdmittedMessages = 200
	RuntimeMaxReplyHops        = 8
	RuntimeMaxNameBytes        = 64
	RuntimeMaxToolNames        = 32
	RuntimeMaxContextNodes     = 64

	// runtimeLeaseTTL bounds a stranded planner run; a planner renews it on
	// every round claim.
	runtimeLeaseTTL = 15 * time.Minute

	runtimeCoordinatorName = "Coordinator"
	runtimeMainAgentName   = "MainAgent"
)

// runtimeAutoNamePattern is the deterministic implicit-claim namespace. Named
// spawns may not take it: the claim insert must never collide with a guess.
var runtimeAutoNamePattern = regexp.MustCompile(`^Worker-[0-9]+$`)

// ErrRuntimeLimit marks an admission rejected by a cap.
var ErrRuntimeLimit = errors.New("runtime limit reached")

// ErrRuntimeConflict marks a state conflict: a conflicting client replay, a
// duplicate name, a stopped recipient or an invalid reply direction.
var ErrRuntimeConflict = errors.New("runtime state conflict")

// ErrRuntimeLease marks a stale generation, a lost lease or a foreign planner.
var ErrRuntimeLease = errors.New("runtime generation or lease is stale")

// ErrRuntimePaused marks a paused recipient without an explicit resume.
var ErrRuntimePaused = errors.New("runtime agent is paused; resume explicitly")

// ErrRuntimeInvalid marks malformed input that is not a cap or state conflict.
var ErrRuntimeInvalid = errors.New("invalid runtime request")

// RuntimeLimits is the caps DTO served next to the roster.
type RuntimeLimits struct {
	MaxConcurrentWorkers int `json:"max_concurrent_workers"`
	MaxDepth             int `json:"max_depth"`
	MaxLifetimeInstances int `json:"max_lifetime_instances"`
	MaxTurns             int `json:"max_turns"`
	MaxGenerations       int `json:"max_generations"`
	MaxMessageBytes      int `json:"max_message_bytes"`
	MaxContextBytes      int `json:"max_context_bytes"`
	MaxAdmittedMessages  int `json:"max_admitted_messages"`
	MaxReplyHops         int `json:"max_reply_hops"`
}

// DefaultRuntimeLimits returns the compiled caps.
func DefaultRuntimeLimits() RuntimeLimits {
	return RuntimeLimits{
		MaxConcurrentWorkers: RuntimeMaxConcurrentWorkers,
		MaxDepth:             RuntimeMaxDepth,
		MaxLifetimeInstances: RuntimeMaxLifetimeInstances,
		MaxTurns:             RuntimeMaxTurns,
		MaxGenerations:       RuntimeMaxGenerations,
		MaxMessageBytes:      RuntimeMaxMessageBytes,
		MaxContextBytes:      RuntimeMaxContextBytes,
		MaxAdmittedMessages:  RuntimeMaxAdmittedMessages,
		MaxReplyHops:         RuntimeMaxReplyHops,
	}
}

// RuntimeAgent is one stable durable identity. A worker owns exactly one intent
// for its lifetime; the planner Coordinator owns none.
type RuntimeAgent struct {
	ID                int64      `json:"id"`
	ExplorationID     int64      `json:"exploration_id"`
	ParentID          int64      `json:"parent_id,omitempty"`
	IntentID          int64      `json:"intent_id,omitempty"`
	Name              string     `json:"name"`
	AgentKey          string     `json:"agent_key"`
	State             string     `json:"state"`
	Generation        int64      `json:"generation"`
	Depth             int        `json:"depth"`
	Brief             string     `json:"brief"`
	Context           string     `json:"context"`
	ContextNodeIDs    []int64    `json:"context_node_ids"`
	ToolNames         []string   `json:"tool_names"`
	MaxTurns          int        `json:"max_turns"`
	ReasoningEffort   string     `json:"reasoning_effort,omitempty"`
	Result            string     `json:"result"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ClientID          string     `json:"client_id,omitempty"`
	QueuedMessages    int        `json:"queued_messages"`
	DeliveredMessages int        `json:"delivered_messages"`
	Acknowledged      int        `json:"acknowledged_messages"`
	LastMessageAt     *time.Time `json:"last_message_at,omitempty"`
	LeaseOwner        string     `json:"-"`
	LeaseExpiresAt    *time.Time `json:"-"`
}

// RuntimeActor identifies the mutating instance. Operator is set only by
// authenticated server code; model calls leave it empty and are fenced by the
// exact generation. Operator calls may carry AgentID to act on one identity.
type RuntimeActor struct {
	AgentID    int64
	Generation int64
	Operator   string
}

func (a RuntimeActor) operator() bool { return a.Operator != "" }

// SpawnRuntimeAgentInput is the accepted spawn request.
type SpawnRuntimeAgentInput struct {
	ClientID       string   `json:"client_id"`
	Name           string   `json:"name"`
	Brief          string   `json:"brief"`
	Context        string   `json:"context"`
	ParentID       int64    `json:"parent_id,omitempty"`
	ContextNodeIDs []int64  `json:"context_node_ids"`
	ToolNames       []string `json:"tool_names"`
	MaxTurns        int      `json:"max_turns"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
}

// NormalizeRuntimeEffort validates an optional per-child reasoning effort tier.
func NormalizeRuntimeEffort(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "low", "medium", "high", "max":
		return v, nil
	default:
		return "", fmt.Errorf("%w: reasoning_effort must be one of low, medium, high, max (got %q)", ErrRuntimeInvalid, raw)
	}
}

// RuntimeIntentClaim is the result of a won intent claim.
type RuntimeIntentClaim struct {
	Intent *Node
	Agent  RuntimeAgent
}

const runtimeAgentCols = `a.id, a.exploration_id, COALESCE(a.parent_id,0), COALESCE(a.intent_id,0),
a.name, a.agent_key, a.state, a.generation, a.depth, a.brief, a.context, a.context_node_ids,
a.tool_names, a.max_turns, COALESCE(a.reasoning_effort,''), a.result, a.lease_owner, a.lease_expires_at, a.created_at, a.updated_at,
a.client_id`

// scanRuntimeAgent reads the base agent columns.
func scanRuntimeAgent(row interface{ Scan(...any) error }) (RuntimeAgent, error) {
	var a RuntimeAgent
	var contextNodes, toolNames []byte
	var leaseExpires sql.NullTime
	err := row.Scan(&a.ID, &a.ExplorationID, &a.ParentID, &a.IntentID, &a.Name, &a.AgentKey,
		&a.State, &a.Generation, &a.Depth, &a.Brief, &a.Context, &contextNodes,
		&toolNames, &a.MaxTurns, &a.ReasoningEffort, &a.Result, &a.LeaseOwner, &leaseExpires, &a.CreatedAt,
		&a.UpdatedAt, &a.ClientID)
	if err != nil {
		return a, err
	}
	if leaseExpires.Valid {
		a.LeaseExpiresAt = &leaseExpires.Time
	}
	if err := json.Unmarshal(contextNodes, &a.ContextNodeIDs); err != nil {
		return a, fmt.Errorf("context_node_ids: %w", err)
	}
	if err := json.Unmarshal(toolNames, &a.ToolNames); err != nil {
		return a, fmt.Errorf("tool_names: %w", err)
	}
	return a, nil
}

// loadRuntimeAgent reads one identity inside the store's engagement.
func (s *ExplorationStore) loadRuntimeAgent(q interface {
	QueryRow(string, ...any) *sql.Row
}, id int64, forUpdate bool) (RuntimeAgent, error) {
	query := `SELECT ` + runtimeAgentCols + ` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.id=$2`
	if forUpdate {
		query += ` FOR UPDATE OF a`
	}
	a, err := scanRuntimeAgent(q.QueryRow(query, s.expID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return RuntimeAgent{}, sql.ErrNoRows
	}
	return a, err
}

// lockEngagement serializes admissions of one engagement. All cap checks and
// client idempotency lookups run under this row lock.
func (s *ExplorationStore) lockEngagement(tx *sql.Tx) error {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM explorations WHERE id=$1 FOR UPDATE`, s.expID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	return err
}

// resolveActor validates the caller and returns the acted-on identity. A zero
// agent with an operator is the authenticated operator. Model calls must match
// the current generation; allowResting admits an idle or paused identity for
// idempotent completion (send and delivery stay restricted to a running run).
func (s *ExplorationStore) resolveActor(tx *sql.Tx, actor RuntimeActor, allowResting bool) (RuntimeAgent, error) {
	if actor.operator() && actor.AgentID == 0 {
		return RuntimeAgent{}, nil
	}
	if actor.AgentID <= 0 {
		return RuntimeAgent{}, fmt.Errorf("%w: missing agent identity", ErrRuntimeInvalid)
	}
	a, err := s.loadRuntimeAgent(tx, actor.AgentID, true)
	if err != nil {
		return RuntimeAgent{}, err
	}
	if !actor.operator() {
		if actor.Generation != a.Generation {
			return RuntimeAgent{}, fmt.Errorf("%w: agent %d generation %d, actor %d",
				ErrRuntimeLease, a.ID, a.Generation, actor.Generation)
		}
		resting := a.State == RuntimeStateIdle || a.State == RuntimeStatePaused ||
			a.State == RuntimeStateStopped
		if a.State != RuntimeStateRunning && !(allowResting && resting) {
			return RuntimeAgent{}, fmt.Errorf("%w: agent %d is %s", ErrRuntimeConflict, a.ID, a.State)
		}
	}
	return a, nil
}

// EnsureRuntimeCoordinator returns the engagement's single Coordinator,
// creating it queued when absent. It does not claim or lease it.
func (s *ExplorationStore) EnsureRuntimeCoordinator() (RuntimeAgent, error) {
	if _, err := s.db.Exec(`INSERT INTO runtime_agents
(exploration_id, name, agent_key, state, depth, max_turns)
VALUES($1,$2,$3,$4,0,0)
ON CONFLICT (exploration_id) WHERE agent_key='planner' DO NOTHING`,
		s.expID, runtimeCoordinatorName, RuntimeKeyPlanner, RuntimeStateQueued); err != nil {
		return RuntimeAgent{}, err
	}
	a, err := scanRuntimeAgent(s.db.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.agent_key=$2`, s.expID, RuntimeKeyPlanner))
	if err != nil {
		return RuntimeAgent{}, err
	}
	return a, nil
}

// EnsureRuntimeMainAgent returns the engagement's MainAgent identity, creating
// it queued on first conversational turn so MainAgent can delegate and exchange
// durable messages with subagents directly.
func (s *ExplorationStore) EnsureRuntimeMainAgent() (RuntimeAgent, error) {
	if _, err := s.db.Exec(`INSERT INTO runtime_agents
(exploration_id, name, agent_key, state, depth, max_turns)
VALUES($1,$2,$3,$4,0,0)
ON CONFLICT (exploration_id) WHERE agent_key='mainagent' DO NOTHING`,
		s.expID, runtimeMainAgentName, RuntimeKeyMainAgent, RuntimeStateQueued); err != nil {
		return RuntimeAgent{}, err
	}
	a, err := scanRuntimeAgent(s.db.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.agent_key=$2`, s.expID, RuntimeKeyMainAgent))
	if err != nil {
		return RuntimeAgent{}, err
	}
	return a, nil
}

// ClaimRuntimeMainAgent starts or renews a MainAgent conversation turn.
// Generation increments on every claim and has no cap.
func (s *ExplorationStore) ClaimRuntimeMainAgent(runner string) (RuntimeAgent, error) {
	if strings.TrimSpace(runner) == "" {
		return RuntimeAgent{}, fmt.Errorf("%w: missing runner", ErrRuntimeInvalid)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return RuntimeAgent{}, err
	}
	defer tx.Rollback()

	a, err := scanRuntimeAgent(tx.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.agent_key=$2 FOR UPDATE OF a`, s.expID, RuntimeKeyMainAgent))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RuntimeAgent{}, fmt.Errorf("%w: mainagent not ensured", sql.ErrNoRows)
		}
		return RuntimeAgent{}, err
	}
	if a.LeaseOwner != "" && a.LeaseOwner != runner && a.LeaseExpiresAt != nil && a.LeaseExpiresAt.After(time.Now()) {
		return RuntimeAgent{}, fmt.Errorf("%w: mainagent leased by %s", ErrRuntimeLease, a.LeaseOwner)
	}
	a, err = scanRuntimeAgent(tx.QueryRow(`UPDATE runtime_agents a
SET generation=a.generation+1, state=$3, lease_owner=$4,
    lease_expires_at=now()+make_interval(secs => $5)
WHERE a.exploration_id=$1 AND a.id=$2
RETURNING `+runtimeAgentCols, s.expID, a.ID, RuntimeStateRunning, runner, runtimeLeaseTTL.Seconds()))
	if err != nil {
		return RuntimeAgent{}, err
	}
	return a, tx.Commit()
}

// ClaimRuntimeCoordinator starts or renews a planner run. Generation increments
// on every claim and has no cap; a live foreign lease loses.
func (s *ExplorationStore) ClaimRuntimeCoordinator(runner string) (RuntimeAgent, error) {
	if strings.TrimSpace(runner) == "" {
		return RuntimeAgent{}, fmt.Errorf("%w: missing runner", ErrRuntimeInvalid)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return RuntimeAgent{}, err
	}
	defer tx.Rollback()

	a, err := scanRuntimeAgent(tx.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.agent_key=$2 FOR UPDATE OF a`, s.expID, RuntimeKeyPlanner))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RuntimeAgent{}, fmt.Errorf("%w: coordinator not ensured", sql.ErrNoRows)
		}
		return RuntimeAgent{}, err
	}
	if a.LeaseOwner != "" && a.LeaseOwner != runner && a.LeaseExpiresAt != nil && a.LeaseExpiresAt.After(time.Now()) {
		return RuntimeAgent{}, fmt.Errorf("%w: coordinator leased by %s", ErrRuntimeLease, a.LeaseOwner)
	}
	a, err = scanRuntimeAgent(tx.QueryRow(`UPDATE runtime_agents a
SET generation=a.generation+1, state=$3, lease_owner=$4,
    lease_expires_at=now()+make_interval(secs => $5)
WHERE a.exploration_id=$1 AND a.id=$2
RETURNING `+runtimeAgentCols, s.expID, a.ID, RuntimeStateRunning, runner, runtimeLeaseTTL.Seconds()))
	if err != nil {
		return RuntimeAgent{}, err
	}
	return a, tx.Commit()
}

// ListRuntimeAgents returns the roster, Coordinator first, with mailbox counts.
func (s *ExplorationStore) ListRuntimeAgents() ([]RuntimeAgent, error) {
	rows, err := s.db.Query(`SELECT `+runtimeAgentCols+`,
COALESCE(m.queued,0), COALESCE(m.delivered,0), COALESCE(m.acknowledged,0), m.last_message_at
FROM runtime_agents a
LEFT JOIN (
    SELECT recipient_id,
           COUNT(*) FILTER (WHERE state='queued')       AS queued,
           COUNT(*) FILTER (WHERE state='delivered')    AS delivered,
           COUNT(*) FILTER (WHERE state='acknowledged') AS acknowledged,
           MAX(created_at)                              AS last_message_at
    FROM runtime_agent_messages WHERE exploration_id=$1 GROUP BY recipient_id
) m ON m.recipient_id = a.id
WHERE a.exploration_id=$1
ORDER BY CASE a.agent_key WHEN 'mainagent' THEN 0 WHEN $2 THEN 1 ELSE 2 END, a.id`, s.expID, RuntimeKeyPlanner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuntimeAgent{}
	for rows.Next() {
		var a RuntimeAgent
		var contextNodes, toolNames []byte
		var leaseExpires, lastMessage sql.NullTime
		if err := rows.Scan(&a.ID, &a.ExplorationID, &a.ParentID, &a.IntentID, &a.Name, &a.AgentKey,
			&a.State, &a.Generation, &a.Depth, &a.Brief, &a.Context, &contextNodes,
			&toolNames, &a.MaxTurns, &a.ReasoningEffort, &a.Result, &a.LeaseOwner, &leaseExpires, &a.CreatedAt,
			&a.UpdatedAt, &a.ClientID, &a.QueuedMessages, &a.DeliveredMessages, &a.Acknowledged,
			&lastMessage); err != nil {
			return nil, err
		}
		if leaseExpires.Valid {
			a.LeaseExpiresAt = &leaseExpires.Time
		}
		if lastMessage.Valid {
			a.LastMessageAt = &lastMessage.Time
		}
		if err := json.Unmarshal(contextNodes, &a.ContextNodeIDs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(toolNames, &a.ToolNames); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RuntimeAgentByID returns one engagement-scoped identity.
func (s *ExplorationStore) RuntimeAgentByID(id int64) (RuntimeAgent, error) {
	return s.loadRuntimeAgent(s.db, id, false)
}

// RuntimeAgentByName resolves one engagement-scoped identity by case-insensitive
// name, tolerating an optional OMP-style "agent://" prefix.
func (s *ExplorationStore) RuntimeAgentByName(name string) (RuntimeAgent, error) {
	clean := strings.TrimSpace(name)
	clean = strings.TrimPrefix(clean, "agent://")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return RuntimeAgent{}, sql.ErrNoRows
	}
	return scanRuntimeAgent(s.db.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND LOWER(a.name)=LOWER($2) LIMIT 1`, s.expID, clean))
}

// SpawnRuntimeAgent atomically creates a work intent and its worker identity.
// Model callers always parent to themselves; operators may choose a parent and
// default to the Coordinator. An identical client replay returns created=false.
func (s *ExplorationStore) SpawnRuntimeAgent(actor RuntimeActor, input SpawnRuntimeAgentInput) (RuntimeAgent, bool, error) {
	input.Name = utf8Clean(strings.TrimSpace(input.Name))
	input.ClientID = strings.TrimSpace(input.ClientID)
	if len(input.Name) > RuntimeMaxNameBytes {
		return RuntimeAgent{}, false, fmt.Errorf("%w: name exceeds %d bytes", ErrRuntimeInvalid, RuntimeMaxNameBytes)
	}
	input.Brief = utf8Clean(input.Brief)
	input.Context = utf8Clean(input.Context)
	if len(input.Context) > RuntimeMaxContextBytes || len(input.Brief) > RuntimeMaxContextBytes {
		return RuntimeAgent{}, false, fmt.Errorf("%w: brief or context exceeds %d bytes",
			ErrRuntimeLimit, RuntimeMaxContextBytes)
	}
	input.ToolNames = cleanRuntimeNames(input.ToolNames)
	if len(input.ToolNames) > RuntimeMaxToolNames {
		input.ToolNames = input.ToolNames[:RuntimeMaxToolNames]
	}
	input.ContextNodeIDs = uniqueRuntimeIDs(input.ContextNodeIDs)
	if len(input.ContextNodeIDs) > RuntimeMaxContextNodes {
		return RuntimeAgent{}, false, fmt.Errorf("%w: more than %d context nodes", ErrRuntimeLimit, RuntimeMaxContextNodes)
	}
	if input.MaxTurns <= 0 {
		input.MaxTurns = RuntimeMaxTurns
	}
	if input.MaxTurns > RuntimeMaxTurns {
		input.MaxTurns = RuntimeMaxTurns
	}
	effort, err := NormalizeRuntimeEffort(input.ReasoningEffort)
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	input.ReasoningEffort = effort

	tx, err := s.db.Begin()
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	defer tx.Rollback()

	if err := s.lockEngagement(tx); err != nil {
		return RuntimeAgent{}, false, err
	}
	spawner, err := s.resolveActor(tx, actor, true)
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	spawnedBy, spawnedKey := spawner.ID, ""
	if actor.operator() {
		spawnedBy, spawnedKey = 0, actor.Operator
	}

	// Idempotent replay is checked before any state or cap test so a retry of
	// the winning request succeeds even after the world moved on.
	if input.ClientID != "" {
		existing, err := scanRuntimeAgent(tx.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.spawned_by=$2 AND a.spawned_key=$3 AND a.client_id=$4`,
			s.expID, spawnedBy, spawnedKey, input.ClientID))
		if err == nil {
			parentMatches := existing.ParentID == spawner.ID
			if actor.operator() {
				parentMatches = input.ParentID == 0 || existing.ParentID == input.ParentID
			}
			same := (existing.Name == input.Name || input.Name == "") && parentMatches &&
				existing.Brief == input.Brief && existing.Context == input.Context &&
				existing.MaxTurns == input.MaxTurns &&
				existing.ReasoningEffort == input.ReasoningEffort &&
				slices.Equal(existing.ToolNames, input.ToolNames) &&
				slices.Equal(existing.ContextNodeIDs, input.ContextNodeIDs)
			if !same {
				return RuntimeAgent{}, false, fmt.Errorf("%w: client_id %q already spawned a different agent",
					ErrRuntimeConflict, input.ClientID)
			}
			return existing, false, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return RuntimeAgent{}, false, err
		}
	}

	parentID := input.ParentID
	if !actor.operator() {
		parentID = spawner.ID
	} else if parentID == 0 {
		coord, err := s.EnsureRuntimeCoordinator()
		if err != nil {
			return RuntimeAgent{}, false, err
		}
		parentID = coord.ID
	}
	parent, err := s.loadRuntimeAgent(tx, parentID, true)
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	depth := parent.Depth + 1
	if depth > RuntimeMaxDepth {
		return RuntimeAgent{}, false, fmt.Errorf("%w: depth %d exceeds %d", ErrRuntimeLimit, depth, RuntimeMaxDepth)
	}

	var live int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2 AND state IN ($3,$4,$5,$6)`,
		s.expID, RuntimeKeyWorker, RuntimeStateQueued, RuntimeStateRunning,
		RuntimeStatePaused, RuntimeStateBlocked).Scan(&live); err != nil {
		return RuntimeAgent{}, false, err
	}
	if live >= RuntimeMaxConcurrentWorkers {
		return RuntimeAgent{}, false, fmt.Errorf("%w: %d workers already live", ErrRuntimeLimit, live)
	}
	var lifetime int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2`, s.expID, RuntimeKeyWorker).Scan(&lifetime); err != nil {
		return RuntimeAgent{}, false, err
	}
	if lifetime >= RuntimeMaxLifetimeInstances {
		return RuntimeAgent{}, false, fmt.Errorf("%w: %d lifetime worker instances", ErrRuntimeLimit, lifetime)
	}
	if input.Name != "" && runtimeAutoNamePattern.MatchString(input.Name) {
		return RuntimeAgent{}, false, fmt.Errorf("%w: name %q is reserved for implicit claims",
			ErrRuntimeConflict, input.Name)
	}
	if input.Name != "" {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runtime_agents
WHERE exploration_id=$1 AND name=$2)`, s.expID, input.Name).Scan(&exists); err != nil {
			return RuntimeAgent{}, false, err
		}
		if exists {
			return RuntimeAgent{}, false, fmt.Errorf("%w: name %q is taken", ErrRuntimeConflict, input.Name)
		}
	}
	if err := s.checkContextNodes(tx, input.ContextNodeIDs); err != nil {
		return RuntimeAgent{}, false, err
	}

	payload, err := json.Marshal(map[string]any{"summary": input.Brief, "brief": input.Brief})
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	contextNodesJSON, err := json.Marshal(input.ContextNodeIDs)
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	toolNamesJSON, err := json.Marshal(input.ToolNames)
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	var intentID int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes
(exploration_id, kind, payload, priority, state, origin)
VALUES($1,$2,$3,5,$4,$5) RETURNING id`,
		s.expID, KindIntent, jsonbClean(payload), "open", "planner").Scan(&intentID); err != nil {
		return RuntimeAgent{}, false, err
	}
	if input.Name == "" {
		input.Name = fmt.Sprintf("Worker-%d", intentID)
	}
	var agentID int64
	if err := tx.QueryRow(`INSERT INTO runtime_agents AS a
(exploration_id, parent_id, intent_id, name, agent_key, state, depth, brief, context,
 context_node_ids, tool_names, max_turns, reasoning_effort, client_id, spawned_by, spawned_key)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) RETURNING id`,
		s.expID, parentID, intentID, input.Name, RuntimeKeyWorker, RuntimeStateQueued, depth,
		input.Brief, input.Context, jsonbClean(contextNodesJSON), jsonbClean(toolNamesJSON),
		input.MaxTurns, input.ReasoningEffort, input.ClientID, spawnedBy, spawnedKey).Scan(&agentID); err != nil {

		return RuntimeAgent{}, false, err
	}
	if parent.IntentID != 0 {
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, dst_id, rel)
VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.expID, parent.IntentID, intentID, RelSpawns); err != nil {
			return RuntimeAgent{}, false, err
		}
	}
	created, err := s.loadRuntimeAgent(tx, agentID, false)
	if err != nil {
		return RuntimeAgent{}, false, err
	}
	return created, true, tx.Commit()
}

func (s *ExplorationStore) checkContextNodes(tx *sql.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	var found int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND id = ANY($2)`, s.expID, ids).Scan(&found); err != nil {
		return err
	}
	if found != len(ids) {
		return fmt.Errorf("%w: %d of %d context nodes are not in this engagement",
			ErrRuntimeInvalid, len(ids)-found, len(ids))
	}
	return nil
}

// claimRuntimeIntent is ClaimIntent's transaction. The intent row, the
// engagement lock and the identity are taken in that order; a lost race is a
// nil claim, never an error.
func (s *ExplorationStore) claimRuntimeIntent(id int64, runner string) (*RuntimeIntentClaim, error) {
	if strings.TrimSpace(runner) == "" {
		return nil, fmt.Errorf("%w: missing owner", ErrRuntimeInvalid)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := s.lockEngagement(tx); err != nil {
		return nil, err
	}
	// Read the intent unlocked first so the identity row can be locked before
	// the intent row: completion takes the same agent-then-intent order.
	intent, err := scanNode(tx.QueryRow(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind=$3`, id, s.expID, KindIntent))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if intent.State != "open" && intent.State != RuntimeStatePaused {
		return nil, nil
	}

	agent, err := scanRuntimeAgent(tx.QueryRow(`SELECT `+runtimeAgentCols+` FROM runtime_agents a
WHERE a.exploration_id=$1 AND a.intent_id=$2 FOR UPDATE OF a`, s.expID, id))
	hasAgent := err == nil
	if errors.Is(err, sql.ErrNoRows) {
		// No identity to lock; the engagement lock holds off a competing spawn.
		if intent, err = scanNode(tx.QueryRow(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind=$3 FOR UPDATE`, id, s.expID, KindIntent)); err != nil {
			return nil, err
		}
		if intent.State != "open" && intent.State != RuntimeStatePaused {
			return nil, nil
		}
	} else if err != nil {
		return nil, err
	}

	if !hasAgent {
		var live, lifetime int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2 AND state IN ($3,$4,$5,$6)`,
			s.expID, RuntimeKeyWorker, RuntimeStateQueued, RuntimeStateRunning,
			RuntimeStatePaused, RuntimeStateBlocked).Scan(&live); err != nil {
			return nil, err
		}
		if live >= RuntimeMaxConcurrentWorkers {
			return nil, fmt.Errorf("%w: %d workers already live", ErrRuntimeLimit, live)
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2`, s.expID, RuntimeKeyWorker).Scan(&lifetime); err != nil {
			return nil, err
		}
		if lifetime >= RuntimeMaxLifetimeInstances {
			return nil, fmt.Errorf("%w: %d lifetime worker instances", ErrRuntimeLimit, lifetime)
		}
		parentID, err := s.ensureCoordinatorTx(tx)
		if err != nil {
			return nil, err
		}
		agent, err = scanRuntimeAgent(tx.QueryRow(`INSERT INTO runtime_agents AS a
(exploration_id, parent_id, intent_id, name, agent_key, state, depth, max_turns)
VALUES($1,$2,$3,$4,$5,$6,1,$7) RETURNING `+runtimeAgentCols,
			s.expID, parentID, id, fmt.Sprintf("Worker-%d", id), RuntimeKeyWorker,
			RuntimeStateQueued, RuntimeMaxTurns))
		if err != nil {
			return nil, err
		}
	} else {
		// A paused identity waits for an explicit resume; a paused intent left
		// by recovery is only claimable once that resume reopened it.
		if intent.State != "open" {
			return nil, nil
		}
		if agent.State == RuntimeStateStopped {
			return nil, fmt.Errorf("%w: identity %s is stopped", ErrRuntimeConflict, agent.Name)
		}
		if agent.State == RuntimeStateIdle {
			// An idle identity was outside the concurrency count; reactivating
			// it must earn a slot like any new run.
			var live int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2 AND state IN ($3,$4,$5,$6)`,
				s.expID, RuntimeKeyWorker, RuntimeStateQueued, RuntimeStateRunning,
				RuntimeStatePaused, RuntimeStateBlocked).Scan(&live); err != nil {
				return nil, err
			}
			if live >= RuntimeMaxConcurrentWorkers {
				return nil, fmt.Errorf("%w: %d workers already live", ErrRuntimeLimit, live)
			}
		}
		if agent.Generation >= RuntimeMaxGenerations {
			return nil, fmt.Errorf("%w: %s reached %d generations", ErrRuntimeLimit, agent.Name, agent.Generation)
		}
	}

	agent, err = scanRuntimeAgent(tx.QueryRow(`UPDATE runtime_agents a
SET generation=a.generation+1, state=$3, lease_owner=$4,
    lease_expires_at=now()+make_interval(secs => $5)
WHERE a.exploration_id=$1 AND a.id=$2 RETURNING `+runtimeAgentCols,
		s.expID, agent.ID, RuntimeStateRunning, runner, runtimeLeaseTTL.Seconds()))
	if err != nil {
		return nil, err
	}
	intent, err = scanNode(tx.QueryRow(`UPDATE exploration_nodes
SET state='running', owner=$3, content_version=content_version+1
WHERE id=$1 AND exploration_id=$2 RETURNING `+nodeCols, id, s.expID, runner))
	if err != nil {
		return nil, err
	}
	return &RuntimeIntentClaim{Intent: intent, Agent: agent}, tx.Commit()
}

// CompleteRuntimeAgent finishes the actor's current generation atomically:
// terminal intent/identity transition, consumed-message acknowledgements and
// exactly one parent receipt. A repeat for the same generation is idempotent.
func (s *ExplorationStore) CompleteRuntimeAgent(actor RuntimeActor, intentState, result string, consumedMessageIDs []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	agent, err := s.resolveActor(tx, actor, true)
	if err != nil {
		return err
	}
	if agent.ID == 0 {
		return fmt.Errorf("%w: operator actor needs an agent id to complete", ErrRuntimeInvalid)
	}
	effectiveGeneration := actor.Generation
	if actor.operator() {
		effectiveGeneration = agent.Generation
	}

	agentState := RuntimeStateIdle
	if agent.IntentID == 0 {
		switch intentState {
		case "idle", RuntimeStatePaused:
			agentState = intentState
		default:
			return fmt.Errorf("%w: planner intent state %q (want idle|paused)", ErrRuntimeInvalid, intentState)
		}
	} else {
		switch intentState {
		case "done", "exhausted", "blocked", "stopped":
		case "paused", "open":
			agentState = RuntimeStatePaused
		default:
			return fmt.Errorf("%w: worker intent state %q (want done|exhausted|blocked|stopped|paused|open)",
				ErrRuntimeInvalid, intentState)
		}
		actual, err := s.transitionClaimedIntent(tx, agent, intentState)
		if err != nil {
			return err
		}
		// A soft-deleted intent stays deleted and its identity stays retired;
		// otherwise resume would queue a slot that can never be claimed.
		if actual == StateIntentDeleted {
			agentState = RuntimeStateStopped
			result = runtimeCancelledResultMarker + result
		}
	}

	result = clampRuntimeResult(result)
	if _, err := tx.Exec(`UPDATE runtime_agents
SET state=$3, result=$4, lease_owner='', lease_expires_at=NULL
WHERE exploration_id=$1 AND id=$2`, s.expID, agent.ID, agentState, result); err != nil {
		return err
	}

	if len(consumedMessageIDs) > 0 {
		ids := uniqueRuntimeIDs(consumedMessageIDs)
		ph, args := placeholders(6, ids)
		if _, err := tx.Exec(`UPDATE runtime_agent_messages
SET state=$3, acknowledged_at=now()
WHERE exploration_id=$1 AND recipient_id=$2 AND delivery_generation=$4
  AND state=$5 AND id IN (`+ph+`)`,
			append([]any{s.expID, agent.ID, RuntimeMessageAcknowledged,
				effectiveGeneration, RuntimeMessageDelivered}, args...)...); err != nil {
			return err
		}
	}

	if agent.ParentID != 0 {
		hash := runtimeBodyHash(result)
		clientID := fmt.Sprintf("result:%d:%d", agent.ID, effectiveGeneration)
		if _, err := tx.Exec(`INSERT INTO runtime_agent_messages
(exploration_id, sender_id, recipient_id, sender_generation, client_id, body, body_hash, kind, state, hop)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,1)
ON CONFLICT DO NOTHING`,
			s.expID, agent.ID, agent.ParentID, effectiveGeneration, clientID, result, hash,
			RuntimeKindResult, RuntimeMessageQueued); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if agent.ParentID != 0 {
		MarkRuntimeMailboxDirty(agent.ParentID)
	}
	return nil
}

// transitionClaimedIntent applies the worker's terminal state and returns the
// actually stored state. Repeating the same state is a no-op so a retried
// completion stays idempotent; a soft-deleted intent stays deleted.
func (s *ExplorationStore) transitionClaimedIntent(tx *sql.Tx, agent RuntimeAgent, intentState string) (string, error) {
	var state string
	if err := tx.QueryRow(`SELECT state FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind=$3 FOR UPDATE`,
		agent.IntentID, s.expID, KindIntent).Scan(&state); err != nil {
		return "", err
	}
	if state == intentState || state == StateIntentDeleted {
		return state, nil
	}
	if state != RuntimeStateRunning && state != RuntimeStatePaused {
		return state, fmt.Errorf("%w: intent %d is %s", ErrRuntimeConflict, agent.IntentID, state)
	}
	var completed sql.NullTime
	if intentStateTerminal(intentState) {
		completed = sql.NullTime{Time: time.Now(), Valid: true}
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes
SET state=$3, owner=NULL, blocked_reason=NULL, completed_at=$4, content_version=content_version+1
WHERE id=$1 AND exploration_id=$2`, agent.IntentID, s.expID, intentState, completed); err != nil {
		return state, err
	}
	return intentState, nil
}

// RecoverRuntimeAgents pauses every running identity and every running intent,
// including legacy intents without an identity. Nothing is reopened on boot:
// the operator resumes explicitly, so no old process is treated as still
// owning work.
func (s *ExplorationStore) RecoverRuntimeAgents() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE runtime_agents
SET state=$2, lease_owner='', lease_expires_at=NULL
WHERE exploration_id=$1 AND state=$3`,
		s.expID, RuntimeStatePaused, RuntimeStateRunning); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes n
SET state=$2, content_version=n.content_version+1
WHERE n.exploration_id=$1 AND n.kind=$3 AND n.state=$4`,
		s.expID, RuntimeStatePaused, KindIntent, RuntimeStateRunning); err != nil {
		return err
	}
	return tx.Commit()
}

func uniqueRuntimeIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return []int64{}
	}
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func cleanRuntimeNames(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// runtimeResultTruncatedMarker is appended when a run result is longer than
// the durable receipt budget. It says so in the body instead of letting the
// receipt pass for the complete output.
const runtimeResultTruncatedMarker = "\n\n[truncated: result exceeded 32768 bytes; later output omitted]"

// runtimeCancelledResultMarker prefixes a result whose intent was soft-deleted
// while the run was still active, so the receipt never reads as a normal finish.
const runtimeCancelledResultMarker = "[cancelled: intent was soft-deleted before completion]\n\n"

// clampRuntimeResult bounds only the result summary. Scope, brief, context and
// message bodies are never truncated by this helper.
func clampRuntimeResult(s string) string {
	s = utf8Clean(s)
	if len(s) <= RuntimeMaxResultBytes {
		return s
	}
	cut := RuntimeMaxResultBytes - len(runtimeResultTruncatedMarker)
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + runtimeResultTruncatedMarker
}

// ensureCoordinatorTx returns the engagement's Coordinator, creating it when
// absent. Auto-created workers parent to it so their receipts reach the planner.
func (s *ExplorationStore) ensureCoordinatorTx(tx *sql.Tx) (int64, error) {
	var id int64
	err := tx.QueryRow(`INSERT INTO runtime_agents
(exploration_id, name, agent_key, state, depth, max_turns)
VALUES($1,$2,$3,$4,0,0)
ON CONFLICT (exploration_id) WHERE agent_key='planner' DO NOTHING
RETURNING id`, s.expID, runtimeCoordinatorName, RuntimeKeyPlanner, RuntimeStateQueued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRow(`SELECT id FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2`, s.expID, RuntimeKeyPlanner).Scan(&id)
	}
	return id, err
}
