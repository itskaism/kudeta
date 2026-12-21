// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// runtimeMailboxGens tracks a monotonic per-agent generation bumped whenever a
// message is committed to that agent's inbox so workers can skip empty
// DeliverRuntimeMessages FOR UPDATE transactions while clean.
var runtimeMailboxGens sync.Map // agentID int64 -> *atomic.Uint64

func runtimeMailboxGenSlot(agentID int64) *atomic.Uint64 {
	if existing, ok := runtimeMailboxGens.Load(agentID); ok {
		return existing.(*atomic.Uint64)
	}
	created := &atomic.Uint64{}
	actual, _ := runtimeMailboxGens.LoadOrStore(agentID, created)
	return actual.(*atomic.Uint64)
}

// MarkRuntimeMailboxDirty bumps the mailbox generation for agentID so any
// running worker checks its inbox on the next turn.
func MarkRuntimeMailboxDirty(agentID int64) {
	if agentID <= 0 {
		return
	}
	runtimeMailboxGenSlot(agentID).Add(1)
}

// RuntimeMailboxGeneration returns the current inbox mutation generation for
// agentID.
func RuntimeMailboxGeneration(agentID int64) uint64 {
	if agentID <= 0 {
		return 0
	}
	if existing, ok := runtimeMailboxGens.Load(agentID); ok {
		return existing.(*atomic.Uint64).Load()
	}
	return 0
}

// RuntimeMessage is one canonical mailbox row. The inbox and the outbox are
// views over the same rows. Sender 0 is the authenticated operator.
type RuntimeMessage struct {
	ID                 int64      `json:"id"`
	ExplorationID      int64      `json:"exploration_id"`
	SenderID           int64      `json:"sender_id"`
	RecipientID        int64      `json:"recipient_id"`
	ReplyToID          int64      `json:"reply_to_id,omitempty"`
	SenderGeneration   int64      `json:"sender_generation"`
	DeliveryGeneration int64      `json:"delivery_generation"`
	ClientID           string     `json:"client_id"`
	Body               string     `json:"body"`
	Kind               string     `json:"kind"`
	State              string     `json:"state"`
	CreatedAt          time.Time  `json:"created_at"`
	DeliveredAt        *time.Time `json:"delivered_at,omitempty"`
	AcknowledgedAt     *time.Time `json:"acknowledged_at,omitempty"`
	SenderName         string     `json:"sender_name,omitempty"`
	RecipientName      string     `json:"recipient_name,omitempty"`
	Hop                int        `json:"-"`
	BodyHash           string     `json:"-"`
	SenderKey          string     `json:"-"`
}

const runtimeMessageCols = `m.id, m.exploration_id, m.sender_id, m.recipient_id,
COALESCE(m.reply_to_id,0), m.sender_generation, m.delivery_generation, m.client_id, m.body,
m.body_hash, m.kind, m.state, m.hop, m.created_at, m.delivered_at, m.acknowledged_at,
COALESCE(s.name,''), COALESCE(r.name,''), COALESCE(m.sender_key,'')`

const runtimeMessageFrom = ` FROM runtime_agent_messages m
LEFT JOIN runtime_agents s ON s.id = m.sender_id
LEFT JOIN runtime_agents r ON r.id = m.recipient_id`

func scanRuntimeMessage(row interface{ Scan(...any) error }) (RuntimeMessage, error) {
	var msg RuntimeMessage
	var delivered, acknowledged sql.NullTime
	err := row.Scan(&msg.ID, &msg.ExplorationID, &msg.SenderID, &msg.RecipientID, &msg.ReplyToID,
		&msg.SenderGeneration, &msg.DeliveryGeneration, &msg.ClientID, &msg.Body, &msg.BodyHash,
		&msg.Kind, &msg.State, &msg.Hop, &msg.CreatedAt, &delivered, &acknowledged,
		&msg.SenderName, &msg.RecipientName, &msg.SenderKey)
	if delivered.Valid {
		msg.DeliveredAt = &delivered.Time
	}
	if acknowledged.Valid {
		msg.AcknowledgedAt = &acknowledged.Time
	}
	if msg.SenderID == 0 && msg.SenderKey != "" {
		msg.SenderName = msg.SenderKey
	}
	return msg, err
}

func (s *ExplorationStore) loadRuntimeMessage(q interface {
	QueryRow(string, ...any) *sql.Row
}, id int64, forUpdate bool) (RuntimeMessage, error) {
	query := `SELECT ` + runtimeMessageCols + runtimeMessageFrom + `
WHERE m.exploration_id=$1 AND m.id=$2`
	if forUpdate {
		query += ` FOR UPDATE OF m`
	}
	msg, err := scanRuntimeMessage(q.QueryRow(query, s.expID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return RuntimeMessage{}, sql.ErrNoRows
	}
	return msg, err
}

func runtimeBodyHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func randomRuntimeClientID() string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("auto-%d", time.Now().UnixNano())
	}
	return "auto-" + hex.EncodeToString(buf[:])
}

// SendRuntimeMessage appends one mailbox row. The sender identity and
// generation come from the actor only. A replay of the same client_id returns
// the original row with created=false; a differing payload is a conflict.
//
// A paused recipient refuses delivery unless resume is set, which queues the
// recipient and reopens its paused intent for a fresh claim. An idle worker is
// woken automatically on delivery (requeued and intent reopened) even when
// resume is false, subject to the concurrent worker cap.
func (s *ExplorationStore) SendRuntimeMessage(actor RuntimeActor, recipientID int64, clientID, body string, replyToID int64, resume bool) (RuntimeMessage, bool, error) {
	body = utf8Clean(body)
	if len(body) > RuntimeMaxMessageBytes {
		return RuntimeMessage{}, false, fmt.Errorf("%w: body exceeds %d bytes", ErrRuntimeLimit, RuntimeMaxMessageBytes)
	}
	if strings.TrimSpace(body) == "" {
		return RuntimeMessage{}, false, fmt.Errorf("%w: empty body", ErrRuntimeInvalid)
	}
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		clientID = randomRuntimeClientID()
	}

	tx, err := s.db.Begin()
	if err != nil {
		return RuntimeMessage{}, false, err
	}
	defer tx.Rollback()

	if err := s.lockEngagement(tx); err != nil {
		return RuntimeMessage{}, false, err
	}
	agent, err := s.resolveActor(tx, actor, false)
	if err != nil {
		return RuntimeMessage{}, false, err
	}

	senderID, senderGeneration, senderKey := agent.ID, agent.Generation, ""
	if actor.operator() {
		senderID, senderGeneration, senderKey = 0, 0, actor.Operator
	}
	hash := runtimeBodyHash(body)

	// Replay is resolved before pause/cap checks so retrying the request that
	// caused a resume cannot fail on its own side effect.
	existing, err := s.loadRuntimeMessageByClient(tx, senderID, senderKey, clientID, true)
	if err == nil {
		if existing.RecipientID != recipientID || existing.ReplyToID != replyToID ||
			existing.BodyHash != hash || existing.Kind != RuntimeKindMessage {
			return RuntimeMessage{}, false, fmt.Errorf("%w: client_id %q was used for a different message",
				ErrRuntimeConflict, clientID)
		}
		return existing, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return RuntimeMessage{}, false, err
	}

	if recipientID == 0 {
		if !actor.operator() {
			// An agent may address the operator zero only as a reply target.
			if replyToID == 0 {
				return RuntimeMessage{}, false, fmt.Errorf("%w: recipient 0 requires a reply", ErrRuntimeInvalid)
			}
		}
	} else {
		recipient, err := s.loadRuntimeAgent(tx, recipientID, true)
		if err != nil {
			return RuntimeMessage{}, false, err
		}
		// Idle workers wake automatically on delivery (even with resume=false);
		// Coordinator and MainAgent have no worker intent or worker slot cap.
		reopenIntent := recipient.IntentID != 0 && (resume || (recipient.State == RuntimeStateIdle && recipient.AgentKey == RuntimeKeyWorker))
		// A soft-deleted intent is never reopened; queueing its identity would
		// consume a live slot no claim could ever take.
		if reopenIntent {
			var intentState string
			if err := tx.QueryRow(`SELECT state FROM exploration_nodes
WHERE exploration_id=$1 AND id=$2 AND kind=$3 FOR UPDATE`,
				s.expID, recipient.IntentID, KindIntent).Scan(&intentState); err != nil {
				return RuntimeMessage{}, false, err
			}
			if intentState == StateIntentDeleted {
				return RuntimeMessage{}, false, fmt.Errorf("%w: intent %d is deleted",
					ErrRuntimeConflict, recipient.IntentID)
			}
		}
		switch recipient.State {
		case RuntimeStateStopped:
			return RuntimeMessage{}, false, fmt.Errorf("%w: recipient %s is stopped",
				ErrRuntimeConflict, recipient.Name)
		case RuntimeStatePaused:
			if !resume {
				return RuntimeMessage{}, false, fmt.Errorf("%w: recipient %s", ErrRuntimePaused, recipient.Name)
			}
			if _, err := tx.Exec(`UPDATE runtime_agents SET state=$3
WHERE exploration_id=$1 AND id=$2`, s.expID, recipient.ID, RuntimeStateQueued); err != nil {
				return RuntimeMessage{}, false, err
			}
		case RuntimeStateIdle:
			// Idle worker identities are outside the concurrency count; waking
			// one automatically on message delivery is an admission and can lose
			// to four already reserved worker identities.
			if recipient.AgentKey == RuntimeKeyWorker {
				var live int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agents
WHERE exploration_id=$1 AND agent_key=$2 AND state IN ($3,$4,$5,$6)`,
					s.expID, RuntimeKeyWorker, RuntimeStateQueued, RuntimeStateRunning,
					RuntimeStatePaused, RuntimeStateBlocked).Scan(&live); err != nil {
					return RuntimeMessage{}, false, err
				}
				if live >= RuntimeMaxConcurrentWorkers {
					return RuntimeMessage{}, false, fmt.Errorf("%w: %d workers already live",
						ErrRuntimeLimit, live)
				}
				if _, err := tx.Exec(`UPDATE runtime_agents SET state=$3
WHERE exploration_id=$1 AND id=$2`, s.expID, recipient.ID, RuntimeStateQueued); err != nil {
					return RuntimeMessage{}, false, err
				}
			} else if resume {
				if _, err := tx.Exec(`UPDATE runtime_agents SET state=$3
WHERE exploration_id=$1 AND id=$2`, s.expID, recipient.ID, RuntimeStateQueued); err != nil {
					return RuntimeMessage{}, false, err
				}
			}
		}
		// Reopen resting work (paused via explicit resume, or an idle worker
		// receiving a fresh message), so the identity becomes claimable again.
		if reopenIntent {
			if _, err := tx.Exec(`UPDATE exploration_nodes
SET state='open', owner=NULL, completed_at=NULL, blocked_reason=NULL,
    content_version=content_version+1
WHERE exploration_id=$1 AND id=$2 AND kind=$3 AND state IN ($4,$5,$6,$7,$8)`,
				s.expID, recipient.IntentID, KindIntent, RuntimeStatePaused,
				"done", "exhausted", "blocked", "stopped"); err != nil {
				return RuntimeMessage{}, false, err
			}
		}
	}

	var admitted int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM runtime_agent_messages
WHERE exploration_id=$1 AND kind=$2`, s.expID, RuntimeKindMessage).Scan(&admitted); err != nil {
		return RuntimeMessage{}, false, err
	}
	if admitted >= RuntimeMaxAdmittedMessages {
		return RuntimeMessage{}, false, fmt.Errorf("%w: %d admitted messages", ErrRuntimeLimit, admitted)
	}

	hop := 1
	if replyToID != 0 {
		reply, err := s.loadRuntimeMessage(tx, replyToID, false)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return RuntimeMessage{}, false, fmt.Errorf("%w: reply target is not in this engagement", ErrRuntimeInvalid)
			}
			return RuntimeMessage{}, false, err
		}
		valid := false
		switch {
		case actor.operator():
			valid = recipientID == reply.SenderID || recipientID == reply.RecipientID
		case reply.SenderID == agent.ID:
			valid = recipientID == reply.RecipientID
		case reply.RecipientID == agent.ID:
			valid = recipientID == reply.SenderID
		}
		if !valid {
			return RuntimeMessage{}, false, fmt.Errorf("%w: recipient %d does not continue message %d",
				ErrRuntimeInvalid, recipientID, replyToID)
		}
		hop = reply.Hop + 1
		if hop > RuntimeMaxReplyHops {
			return RuntimeMessage{}, false, fmt.Errorf("%w: reply hop %d exceeds %d",
				ErrRuntimeLimit, hop, RuntimeMaxReplyHops)
		}
	}

	var msgID int64
	if err := tx.QueryRow(`INSERT INTO runtime_agent_messages
(exploration_id, sender_id, sender_key, recipient_id, reply_to_id, sender_generation,
 client_id, body, body_hash, kind, state, hop)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING id`,
		s.expID, senderID, senderKey, recipientID, nullableID(replyToID), senderGeneration,
		clientID, body, hash, RuntimeKindMessage, RuntimeMessageQueued, hop).Scan(&msgID); err != nil {
		return RuntimeMessage{}, false, err
	}
	msg, err := s.loadRuntimeMessage(tx, msgID, false)
	if err != nil {
		return RuntimeMessage{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return RuntimeMessage{}, false, err
	}
	MarkRuntimeMailboxDirty(recipientID)
	return msg, true, nil
}

// loadRuntimeMessageByClient resolves a sender's own client key. Operator
// senders share id 0, so their authenticated name is part of the sender scope.
func (s *ExplorationStore) loadRuntimeMessageByClient(q interface {
	QueryRow(string, ...any) *sql.Row
}, senderID int64, senderKey, clientID string, forUpdate bool) (RuntimeMessage, error) {
	query := `SELECT ` + runtimeMessageCols + runtimeMessageFrom + `
WHERE m.exploration_id=$1 AND m.sender_id=$2 AND m.sender_key=$3 AND m.client_id=$4`
	if forUpdate {
		query += ` FOR UPDATE OF m`
	}
	return scanRuntimeMessage(q.QueryRow(query, s.expID, senderID, senderKey, clientID))
}

// RuntimeMessages lists the model's own inbox and outbox in ascending id order.
// An operator with AgentID inspects that identity; AgentID 0 inspects the whole
// engagement.
func (s *ExplorationStore) RuntimeMessages(actor RuntimeActor, after int64, limit int) ([]RuntimeMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > RuntimeMaxAdmittedMessages {
		limit = RuntimeMaxAdmittedMessages
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	agent, err := s.resolveActor(tx, actor, true)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + runtimeMessageCols + runtimeMessageFrom + `
WHERE m.exploration_id=$1 AND m.id>$2`
	args := []any{s.expID, after}
	switch {
	case actor.operator() && agent.ID == 0:
	case actor.operator():
		query += ` AND (m.sender_id=$3 OR m.recipient_id=$3)`
		args = append(args, agent.ID)
	default:
		query += ` AND (m.sender_id=$3 OR m.recipient_id=$3)`
		args = append(args, agent.ID)
	}
	query += fmt.Sprintf(` ORDER BY m.id LIMIT $%d`, len(args)+1)
	args = append(args, limit)

	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuntimeMessage{}
	for rows.Next() {
		msg, err := scanRuntimeMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// DeliverRuntimeMessages marks a bounded ordered batch delivered to the actor.
// Rows already delivered under an older generation are taken over; nothing is
// acknowledged here. The actor must be the running generation it claims to be.
func (s *ExplorationStore) DeliverRuntimeMessages(actor RuntimeActor, limit int) ([]RuntimeMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > RuntimeMaxAdmittedMessages {
		limit = RuntimeMaxAdmittedMessages
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	agent, err := s.resolveActor(tx, actor, false)
	if err != nil {
		return nil, err
	}
	generation := agent.Generation
	if actor.operator() {
		generation = agent.Generation
	}
	rows, err := tx.Query(`SELECT id FROM runtime_agent_messages
WHERE exploration_id=$1 AND recipient_id=$2
  AND (state=$3 OR (state=$4 AND delivery_generation < $5))
ORDER BY id LIMIT $6 FOR UPDATE`,
		s.expID, agent.ID, RuntimeMessageQueued, RuntimeMessageDelivered, generation, limit)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(ids) == 0 {
		return []RuntimeMessage{}, tx.Commit()
	}
	ph, args := placeholders(5, ids)
	if _, err := tx.Exec(`UPDATE runtime_agent_messages
SET state=$3, delivery_generation=$4, delivered_at=now()
WHERE exploration_id=$1 AND recipient_id=$2 AND id IN (`+ph+`)`,
		append([]any{s.expID, agent.ID, RuntimeMessageDelivered, generation}, args...)...); err != nil {
		return nil, err
	}
	loaded, err := s.loadRuntimeMessages(tx, ids)
	if err != nil {
		return nil, err
	}
	return loaded, tx.Commit()
}

func (s *ExplorationStore) loadRuntimeMessages(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, ids []int64) ([]RuntimeMessage, error) {
	ph, args := placeholders(2, ids)
	rows, err := q.Query(`SELECT `+runtimeMessageCols+runtimeMessageFrom+`
WHERE m.exploration_id=$1 AND m.id IN (`+ph+`) ORDER BY m.id`, append([]any{s.expID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuntimeMessage{}
	for rows.Next() {
		msg, err := scanRuntimeMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

// AckRuntimeMessages acknowledges only rows delivered to the actor under its
// current generation. Repeat acknowledgements are no-ops.
func (s *ExplorationStore) AckRuntimeMessages(actor RuntimeActor, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	agent, err := s.resolveActor(tx, actor, true)
	if err != nil {
		return err
	}
	ids = uniqueRuntimeIDs(ids)
	if len(ids) == 0 {
		return tx.Commit()
	}
	ph, args := placeholders(6, ids)
	if _, err := tx.Exec(`UPDATE runtime_agent_messages
SET state=$3, acknowledged_at=now()
WHERE exploration_id=$1 AND recipient_id=$2 AND delivery_generation=$4
  AND state=$5 AND id IN (`+ph+`)`,
		append([]any{s.expID, agent.ID, RuntimeMessageAcknowledged, agent.Generation,
			RuntimeMessageDelivered}, args...)...); err != nil {
		return err
	}
	return tx.Commit()
}
