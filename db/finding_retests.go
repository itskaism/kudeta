// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// FindingRetestAgentKey is the agent key that runs retest conversations.
const FindingRetestAgentKey = "retester"

// Terminal retest reasons are persisted in finding_retests.error and shown in
// the retest panel.
const (
	retestNoConclusionReason   = "The agent did not save a retest conclusion. Check the conversation, then retest again"
	retestServiceRestartReason = "The service restarted and the retest stopped. Start it again"
)

// ErrRetestNotRunning means the retest is terminal or has not started.
var ErrRetestNotRunning = errors.New("this retest has ended or has not started; please start a new retest from the finding details")

// findingRetestClaimKey serializes automatic slot accounting across processes.
const findingRetestClaimKey int64 = 7337741011

// FindingRetest is one historical test. Snapshot is loaded only for the agent.
type FindingRetest struct {
	ID             int64           `json:"id"`
	FindingID      int64           `json:"finding_id"`
	ConversationID *int64          `json:"conversation_id"`
	Status         string          `json:"status"`
	Origin         string          `json:"origin"`
	Verdict        string          `json:"verdict"`
	Notes          string          `json:"notes"`
	Snapshot       json.RawMessage `json:"snapshot,omitempty"`
	Summary        string          `json:"summary"`
	Evidence       string          `json:"evidence"`
	Receipt        json.RawMessage `json:"receipt,omitempty"`
	Error          string          `json:"error"`
	CreatedAt      time.Time       `json:"created_at"`
	StartedAt      *time.Time      `json:"started_at"`
	FinishedAt     *time.Time      `json:"finished_at"`
}

const retestCols = `id, finding_id, conversation_id, status, origin, verdict, notes, summary, evidence, receipt, error, created_at, started_at, finished_at`

// ActiveFindingRetest is the compact row polled by the findings list.
type ActiveFindingRetest struct {
	ID             int64  `json:"id"`
	FindingID      int64  `json:"finding_id,string"`
	ConversationID int64  `json:"conversation_id"`
	Status         string `json:"status"`
}

// ListActiveFindingRetests returns pending/running retests with a conversation.
func (d *DB) ListActiveFindingRetests(ctx context.Context) ([]ActiveFindingRetest, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, finding_id, conversation_id, status
FROM finding_retests WHERE status IN ('pending','running') AND conversation_id IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActiveFindingRetest{}
	for rows.Next() {
		var item ActiveFindingRetest
		if err := rows.Scan(&item.ID, &item.FindingID, &item.ConversationID, &item.Status); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func scanRetest(row interface{ Scan(...any) error }) (*FindingRetest, error) {
	r := &FindingRetest{}
	var receipt []byte
	err := row.Scan(&r.ID, &r.FindingID, &r.ConversationID, &r.Status, &r.Origin, &r.Verdict, &r.Notes,
		&r.Summary, &r.Evidence, &receipt, &r.Error, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.Receipt = receipt
	return r, err
}

// CreateFindingRetest snapshots the finding, opens its conversation and inserts
// the first message in one transaction. An existing active run is returned with
// created=false; the finding row lock deduplicates concurrent clicks.
func (d *DB) CreateFindingRetest(ctx context.Context, findingID int64, notes string) (*FindingRetest, *Conversation, bool, error) {
	return d.createFindingRetest(ctx, findingID, notes, "manual")
}

// CreateAutoFindingRetest is the automatic path: one candidate finding, one
// durable pending retest. Caller-side capability checks stay in the server.
func (d *DB) CreateAutoFindingRetest(ctx context.Context, findingID int64) (*FindingRetest, *Conversation, bool, error) {
	return d.createFindingRetest(ctx, findingID, "", "auto")
}

func (d *DB) createFindingRetest(ctx context.Context, findingID int64, notes, origin string) (*FindingRetest, *Conversation, bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback()
	var title string
	var snapshot []byte
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(f.name,''), NULLIF(f.vulnclass,''), 'Uncategorized'),
jsonb_build_object('finding', to_jsonb(f),
 'assets', COALESCE((SELECT jsonb_agg(to_jsonb(a)) FROM assets a WHERE f.asset_ids @> to_jsonb(ARRAY[a.id])), '[]'::jsonb),
 'constraints', COALESCE((SELECT jsonb_agg(to_jsonb(c)) FROM task_constraints c JOIN tasks t ON t.exploration_id=c.exploration_id WHERE t.id=f.task_id), '[]'::jsonb))
FROM findings f WHERE f.id=$1 FOR UPDATE OF f`, findingID).Scan(&title, &snapshot)
	if err != nil {
		return nil, nil, false, err
	}
	r, err := scanRetest(tx.QueryRowContext(ctx, `SELECT `+retestCols+`
FROM finding_retests WHERE finding_id=$1 AND status IN ('pending','running')`, findingID))
	if err != nil {
		return nil, nil, false, err
	}
	if r != nil {
		var existing *Conversation
		if r.ConversationID != nil {
			conv, err := scanConv(tx.QueryRowContext(ctx, `SELECT `+convCols+` FROM conversations WHERE id=$1`, *r.ConversationID))
			if err != nil {
				return nil, nil, false, err
			}
			existing = &conv
		}
		return r, existing, false, nil
	}
	if runes := []rune(title); len(runes) > 100 {
		title = string(runes[:100])
	}
	c, err := scanConv(tx.QueryRowContext(ctx, `INSERT INTO conversations(agent_key,title) VALUES ($1,$2) RETURNING `+convCols,
		FindingRetestAgentKey, fmt.Sprintf("Retest #%d · %s", findingID, title)))
	if err != nil {
		return nil, nil, false, err
	}
	r, err = scanRetest(tx.QueryRowContext(ctx, `INSERT INTO finding_retests(finding_id,conversation_id,notes,origin,snapshot)
VALUES ($1,$2,$3,$4,$5) RETURNING `+retestCols, findingID, c.ID, strings.TrimSpace(notes), origin, snapshot))
	if err != nil {
		return nil, nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_activities(conversation_id,worker,kind,summary,detail)
VALUES ($1,$2,'user',$3,$4)`, c.ID, FindingRetestAgentKey,
		fmt.Sprintf("Please retest vulnerability #%d", findingID), r.InitialMessage()); err != nil {
		return nil, nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, false, err
	}
	return r, &c, true, nil
}

// InitialMessage is the first user message of a retest conversation.
func (r *FindingRetest) InitialMessage() string {
	message := fmt.Sprintf("Please independently retest vulnerability #%d. First call get_finding_retest_context, then perform a minimal targeted HTTP verification through the engagement gateway; inspect this run's captures with list_retest_traffic/get_retest_traffic, choose proof refs (and baseline refs for a fix) with explicit response assertions, and finally call record_finding_retest_result. Prose alone is not accepted.", r.FindingID)
	if r.Notes != "" {
		message += "\n\nAdditional notes for this retest:\n" + r.Notes
	}
	return message
}

// ListFindingRetests returns one finding's history newest first.
func (d *DB) ListFindingRetests(findingID int64) ([]*FindingRetest, error) {
	rows, err := d.Query(`SELECT `+retestCols+` FROM finding_retests WHERE finding_id=$1 ORDER BY id DESC`, findingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*FindingRetest{}
	for rows.Next() {
		r, err := scanRetest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FindingRetestForConversation returns a conversation's retest with its
// snapshot.
func (d *DB) FindingRetestForConversation(ctx context.Context, conversationID int64) (*FindingRetest, error) {
	r, err := scanRetest(d.QueryRowContext(ctx, `SELECT `+retestCols+`
FROM finding_retests WHERE conversation_id=$1`, conversationID))
	if err != nil || r == nil {
		return r, err
	}
	err = d.QueryRowContext(ctx, `SELECT snapshot FROM finding_retests WHERE id=$1`, r.ID).Scan(&r.Snapshot)
	return r, err
}

// GetFindingRetest returns one retest without its snapshot; nil means absent.
func (d *DB) GetFindingRetest(id int64) (*FindingRetest, error) {
	return scanRetest(d.QueryRow(`SELECT `+retestCols+` FROM finding_retests WHERE id=$1`, id))
}

// FailPendingRetestForConversation seals an unfinished retest addressed by its
// conversation, for runners that could not load a retest id. It funnels into
// Finish so a staged receipt and the finding verification state are invalidated
// consistently and an already-terminal row is never overwritten.
func (d *DB) FailPendingRetestForConversation(conversationID int64, reason string) error {
	return d.sealPendingRetestForConversation(conversationID, "failed", reason)
}

// StopPendingRetestForConversation durably stops an unfinished retest addressed
// by its conversation. The stop request seals the row synchronously, so an
// immediate user stop cannot be lost to a runner that has not started yet.
// Terminal or absent rows are a silent no-op.
func (d *DB) StopPendingRetestForConversation(conversationID int64, reason string) error {
	return d.sealPendingRetestForConversation(conversationID, "stopped", reason)
}

func (d *DB) sealPendingRetestForConversation(conversationID int64, status, reason string) error {
	var id int64
	err := d.QueryRow(`SELECT id FROM finding_retests
WHERE conversation_id=$1 AND status IN ('pending','running')`, conversationID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return d.FinishFindingRetest(id, status, reason)
}

// StartFindingRetest moves a pending retest to running and exposes the run
// state on the finding without promoting it. False with a nil error means the
// row was already started/terminal or disappeared; the caller must not seal it.
func (d *DB) StartFindingRetest(ctx context.Context, id int64) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var findingID int64
	err = tx.QueryRowContext(ctx, `SELECT finding_id FROM finding_retests WHERE id=$1`, id).Scan(&findingID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var locked int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM findings WHERE id=$1 FOR UPDATE`, findingID).Scan(&locked); errors.Is(err, sql.ErrNoRows) {
		return false, nil // finding deleted with its retest
	} else if err != nil {
		return false, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE finding_retests SET status='running', started_at=now()
WHERE id=$1 AND status='pending' RETURNING finding_id`, id).Scan(&findingID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE findings SET verification_state='retesting',verification_retest_id=$2,verified_at=NULL
WHERE id=$1`, findingID, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ListPendingAutoRetests returns automatic retests waiting for a run slot.
func (d *DB) ListPendingAutoRetests(ctx context.Context, limit int) ([]*FindingRetest, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := d.QueryContext(ctx, `SELECT `+retestCols+` FROM finding_retests
WHERE origin='auto' AND status='pending' AND conversation_id IS NOT NULL ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*FindingRetest{}
	for rows.Next() {
		r, err := scanRetest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ClaimPendingAutoRetest atomically reserves one pending automatic retest while
// fewer than limit are running. The status transition happens before the caller
// launches a goroutine, so concurrent pumps/processes cannot exceed the cap.
// A nil row with a nil error means no slot or no candidate; callers stop. A
// claimed row carries running status and a non-nil StartedAt.
func (d *DB) ClaimPendingAutoRetest(ctx context.Context, limit int) (*FindingRetest, error) {
	if limit <= 0 {
		return nil, nil
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, findingRetestClaimKey); err != nil {
		return nil, err
	}
	var running int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM finding_retests WHERE origin='auto' AND status='running'`).Scan(&running); err != nil {
		return nil, err
	}
	if running >= limit {
		return nil, nil
	}
	var candidateID, findingID int64
	err = tx.QueryRowContext(ctx, `SELECT id,finding_id FROM finding_retests
WHERE origin='auto' AND status='pending' AND conversation_id IS NOT NULL
ORDER BY id LIMIT 1`).Scan(&candidateID, &findingID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var locked int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM findings WHERE id=$1 FOR UPDATE`, findingID).Scan(&locked); errors.Is(err, sql.ErrNoRows) {
		return nil, nil // finding deleted with its retest
	} else if err != nil {
		return nil, err
	}
	r, err := scanRetest(tx.QueryRowContext(ctx, `SELECT `+retestCols+` FROM finding_retests
WHERE id=$1 AND status='pending' FOR UPDATE`, candidateID))
	if err != nil || r == nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE finding_retests SET status='running',started_at=now() WHERE id=$1`, r.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE findings SET verification_state='retesting',verification_retest_id=$2,verified_at=NULL
WHERE id=$1`, findingID, r.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// The returned row mirrors the committed claim, so callers can rely on the
	// same running contract as StartFindingRetest.
	startedAt := time.Now().UTC()
	r.Status, r.StartedAt = "running", &startedAt
	return r, nil
}

// CountRunningAutoRetests reports the running automatic retest count.
func (d *DB) CountRunningAutoRetests(ctx context.Context) (int, error) {
	var n int
	err := d.QueryRowContext(ctx, `SELECT count(*) FROM finding_retests WHERE origin='auto' AND status='running'`).Scan(&n)
	return n, err
}

// RecordFindingRetestResult stages the single verdict of a running retest after
// validating fresh attributed proof/baseline refs. Replaying the identical
// result succeeds; a different one is refused. Evidence and receipt are written
// atomically; the run still promotes the finding only at Finish.
func (d *DB) RecordFindingRetestResult(ctx context.Context, conversationID int64, in FindingRetestResult) error {
	in.Verdict = strings.TrimSpace(in.Verdict)
	in.Summary, in.Evidence = strings.TrimSpace(in.Summary), strings.TrimSpace(in.Evidence)
	if err := validateResult(in); err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock order is finding then retest, matching Finish/Start, so concurrent
	// result staging and sealing cannot deadlock.
	var retestID, findingID int64
	err = tx.QueryRowContext(ctx, `SELECT id,finding_id FROM finding_retests WHERE conversation_id=$1`, conversationID).
		Scan(&retestID, &findingID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRetestNotRunning
	}
	if err != nil {
		return err
	}
	var taskID sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT task_id FROM findings WHERE id=$1 FOR UPDATE`, findingID).Scan(&taskID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrFindingNotFound
		}
		return err
	}
	var status string
	var startedAt sql.NullTime
	var oldVerdict, oldSummary, oldEvidence string
	var oldReceipt []byte
	err = tx.QueryRowContext(ctx, `SELECT status,started_at,verdict,summary,evidence,receipt
FROM finding_retests WHERE id=$1 FOR UPDATE`, retestID).
		Scan(&status, &startedAt, &oldVerdict, &oldSummary, &oldEvidence, &oldReceipt)
	if err != nil {
		return err
	}
	if status != "running" || !startedAt.Valid {
		return ErrRetestNotRunning
	}
	if (!taskID.Valid || taskID.Int64 <= 0) && in.Verdict != "inconclusive" {
		return errors.New("retest evidence requires a finding with an owning task")
	}
	for _, list := range [][]RetestEvidenceRef{in.Proof, in.Baseline} {
		for _, ref := range list {
			if ref.CapturedAt.IsZero() || ref.Snapshot.ID == "" {
				return errors.New("evidence ref is incomplete")
			}
		}
	}
	proof, baseline, err := validateRefs(retestID, findingID, taskID.Int64, startedAt.Time, in)
	if err != nil {
		return err
	}
	receipt := ReceiptFrom(retestID, findingID, taskID.Int64, in.Verdict, proof, baseline)
	rawReceipt, _ := json.Marshal(receipt)
	if oldVerdict != "" {
		var old RetestReceipt
		_ = json.Unmarshal(oldReceipt, &old)
		if oldVerdict == in.Verdict && oldSummary == in.Summary && oldEvidence == in.Evidence && receiptsEqual(old, receipt) {
			return nil
		}
		return ErrRetestNotRunning
	}
	prepared := make([]PreparedTrafficEvidence, 0, len(in.Proof)+len(in.Baseline))
	for i, ref := range append(append([]RetestEvidenceRef(nil), in.Proof...), in.Baseline...) {
		role := "proof"
		if i >= len(in.Proof) {
			role = "baseline"
		}
		if err := InsertEvidenceSnapshotTx(tx, ref.Snapshot); err != nil {
			return err
		}
		prepared = append(prepared, PreparedTrafficEvidence{
			Ref:      TrafficRef{TrafficID: ref.TrafficID, Role: role, Note: fmt.Sprintf("retest #%d", retestID)},
			Snapshot: ref.Snapshot,
		})
	}
	// VM traffic roles stay readable on the finding: baseline as baseline and
	// retest proof as supplementary verification, never overwriting originals.
	for i := range prepared {
		if prepared[i].Ref.Role == "proof" {
			prepared[i].Ref.Role = "verification"
		}
	}
	if err := AddFindingTrafficTx(tx, findingID, prepared); err != nil {
		return err
	}
	for i, ref := range append(append([]RetestEvidenceRef(nil), in.Proof...), in.Baseline...) {
		role := "proof"
		if i >= len(in.Proof) {
			role = "baseline"
		}
		assertions, _ := json.Marshal(ref.Assertions)
		if _, err := tx.ExecContext(ctx, `INSERT INTO finding_retest_traffic
(retest_id,finding_id,snapshot_id,role,assertions,response_truncated)
VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(retest_id,snapshot_id) DO NOTHING`,
			retestID, findingID, ref.Snapshot.ID, role, string(assertions), ref.ResponseTruncated); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE finding_retests SET verdict=$2,summary=$3,evidence=$4,receipt=$5
WHERE id=$1 AND status='running' AND verdict=''`, retestID, in.Verdict, in.Summary, in.Evidence, string(rawReceipt))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrRetestNotRunning
	}
	if _, err := tx.ExecContext(ctx, `UPDATE findings SET verification_state='retesting',verification_receipt=$2,verification_retest_id=$3,verified_at=NULL
WHERE id=$1`, findingID, string(rawReceipt), retestID); err != nil {
		return err
	}
	return tx.Commit()
}

// receiptsEqual compares the semantic receipt, ignoring its verification time.
func receiptsEqual(a, b RetestReceipt) bool {
	refs := func(x, y []RetestReceiptRef) bool {
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			ax, _ := json.Marshal(x[i].Assertions)
			ay, _ := json.Marshal(y[i].Assertions)
			if x[i].SnapshotID != y[i].SnapshotID || x[i].Role != y[i].Role ||
				x[i].Passed != y[i].Passed || x[i].ResponseTruncated != y[i].ResponseTruncated ||
				!bytes.Equal(ax, ay) {
				return false
			}
		}
		return true
	}
	return a.Verdict == b.Verdict && refs(a.Proof, b.Proof) && refs(a.Baseline, b.Baseline)
}

// FinishFindingRetest seals a retest with a consistent finding→retest lock
// order. A completed receipt decides the machine state, but it is final-valid
// only here; failure/stop invalidate the staged receipt on the retest and on the
// finding. Human triage is never overwritten.
func (d *DB) FinishFindingRetest(id int64, status, reason string) error {
	if status != "completed" && status != "failed" && status != "stopped" {
		return errors.New("invalid terminal retest status")
	}
	reason = strings.TrimSpace(reason)
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var findingID int64
	err = tx.QueryRow(`SELECT f.id FROM findings f
WHERE f.id=(SELECT finding_id FROM finding_retests WHERE id=$1) FOR UPDATE OF f`, id).Scan(&findingID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // finding/retest already deleted
	}
	if err != nil {
		return err
	}
	var currentStatus, verdict string
	var rawReceipt []byte
	err = tx.QueryRow(`SELECT status,verdict,receipt FROM finding_retests WHERE id=$1 FOR UPDATE`, id).
		Scan(&currentStatus, &verdict, &rawReceipt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // conversation deletion detached the row
	}
	if err != nil {
		return err
	}
	if currentStatus != "pending" && currentStatus != "running" {
		return nil // replay must not override later manual triage
	}
	finalStatus := status
	if status == "completed" && verdict == "" {
		finalStatus = "failed"
		if reason == "" {
			reason = retestNoConclusionReason
		}
	}
	verification := VerificationFailed
	valid := false
	validReason := ""
	var receipt *RetestReceipt
	if len(rawReceipt) > 0 {
		var stored RetestReceipt
		if json.Unmarshal(rawReceipt, &stored) == nil {
			receipt = &stored
		}
	}
	if finalStatus == "completed" {
		if verdict == "inconclusive" {
			verification = VerificationInconclusive
		} else if receipt != nil {
			valid, validReason = evaluateReceipt(*receipt)
			if valid {
				verification = VerificationReproduced
				if verdict == "fixed" {
					verification = VerificationFixed
				}
			}
		}
		if valid {
			reason = ""
		} else if validReason != "" {
			reason = validReason
		} else if verdict == "inconclusive" {
			validReason = "inconclusive verdict"
		}
	} else {
		if reason == "" {
			reason = retestServiceRestartReason
		}
		validReason = "run " + finalStatus + ": " + reason
	}
	var finalReceipt []byte
	if receipt != nil {
		receipt.Valid, receipt.Reason = valid, validReason
		finalReceipt, _ = json.Marshal(receipt)
	} else if !valid {
		marker := RetestReceipt{RetestID: id, FindingID: findingID, Verdict: verdict,
			Valid: false, Reason: validReason, VerifiedAt: time.Now().UTC()}
		if marker.Reason == "" {
			if verdict == "inconclusive" {
				marker.Reason = "inconclusive verdict"
			} else {
				marker.Reason = "no machine-valid receipt"
			}
		}
		finalReceipt, _ = json.Marshal(marker)
	}
	if _, err := tx.Exec(`UPDATE finding_retests SET status=$2,error=$3,receipt=COALESCE($4::jsonb,receipt),finished_at=now()
WHERE id=$1`, id, finalStatus, reason, nullBytes(finalReceipt)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE findings SET verification_state=$2,
verification_receipt=COALESCE($3::jsonb,verification_receipt),
verified_at=CASE WHEN $2 IN ('reproduced','fixed') THEN now() ELSE NULL END
WHERE id=$1`, findingID, verification, nullBytes(finalReceipt)); err != nil {
		return err
	}
	return tx.Commit()
}

// RecoverFindingRetests stops only runs interrupted mid-flight. Pending rows
// never owned a runner and survive for the pump to start after boot. A staged
// receipt is invalidated on both the retest and the finding, mirroring Finish.
func (d *DB) RecoverFindingRetests() error {
	_, err := d.Exec(`WITH stopped AS (
UPDATE finding_retests SET status='stopped', error=$1, finished_at=now(),
receipt=CASE WHEN receipt IS NULL THEN NULL
    ELSE jsonb_set(jsonb_set(receipt,'{valid}','false'::jsonb),'{reason}',to_jsonb($1::text)) END
WHERE status='running' RETURNING finding_id)
UPDATE findings SET verification_state='failed', verified_at=NULL,
verification_receipt=CASE WHEN verification_receipt IS NULL THEN NULL
    ELSE jsonb_set(jsonb_set(verification_receipt,'{valid}','false'::jsonb),'{reason}',to_jsonb($1::text)) END
WHERE id IN (SELECT finding_id FROM stopped) AND verification_state='retesting'`,
		retestServiceRestartReason)
	return err
}
