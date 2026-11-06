// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSendIdempotencyAndEngagementIsolation(t *testing.T) {
	_, es := openExploration(t, "send idempotency", "mailbox")
	coord := mustCoordinator(t, es)
	a := mustSpawnWorker(t, es, coord.ID, "receiver")
	b := mustSpawnWorker(t, es, coord.ID, "peer")

	first, created, err := es.SendRuntimeMessage(runtimeOperator(), a.ID, "k1", "hello", 0, false)
	if err != nil || !created {
		t.Fatalf("send: created=%v err=%v", created, err)
	}
	replay, created, err := es.SendRuntimeMessage(runtimeOperator(), a.ID, "k1", "hello", 0, false)
	if err != nil || created || replay.ID != first.ID {
		t.Fatalf("replay: %+v created=%v err=%v", replay, created, err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), a.ID, "k1", "changed", 0, false); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("conflicting body: %v", err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), b.ID, "k1", "hello", 0, false); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("different recipient: %v", err)
	}

	// A second authenticated operator has its own key space too.
	otherOp := RuntimeActor{Operator: "operator-2"}
	if _, created, err := es.SendRuntimeMessage(otherOp, a.ID, "k1", "hello", 0, false); err != nil || !created {
		t.Fatalf("second operator key: created=%v err=%v", created, err)
	}

	// One client_id is per sender: a model sender has its own key space.
	intent := mustIntent(t, es, "peer work")
	claim := mustClaim(t, es, intent, "peer-runner")
	fromModel, created, err := es.SendRuntimeMessage(actorOf(claim.Agent), a.ID, "k1", "from model", 0, false)
	if err != nil || !created || fromModel.ID == first.ID {
		t.Fatalf("model send: %+v created=%v err=%v", fromModel, created, err)
	}
	if _, _, err := es.SendRuntimeMessage(actorOf(claim.Agent), a.ID, "", "", 0, false); !errors.Is(err, ErrRuntimeInvalid) {
		t.Fatalf("empty body: %v", err)
	}

	// Cross-engagement recipient is absent.
	_, other := openExploration(t, "send other", "other")
	if _, _, err := other.SendRuntimeMessage(runtimeOperator(), a.ID, "x", "cross", 0, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-engagement recipient: %v", err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), 999999, "x", "missing", 0, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing recipient: %v", err)
	}
}

func TestSendPauseResumeAndStaleSender(t *testing.T) {
	_, es := openExploration(t, "pause resume", "mailbox")
	coord := mustCoordinator(t, es)
	worker := mustSpawnWorker(t, es, coord.ID, "sleeper")
	claim := mustClaim(t, es, worker.IntentID, "runner")
	if claim.Agent.ID != worker.ID {
		t.Fatalf("claim identity=%d want %d", claim.Agent.ID, worker.ID)
	}
	stale := actorOf(claim.Agent)
	mustComplete(t, es, claim.Agent, "paused", "resting", nil)

	agent, _ := es.RuntimeAgentByID(worker.ID)
	if agent.State != RuntimeStatePaused {
		t.Fatalf("agent=%s", agent.State)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), worker.ID, "no-resume", "x", 0, false); !errors.Is(err, ErrRuntimePaused) {
		t.Fatalf("paused without resume: %v", err)
	}
	msg, created, err := es.SendRuntimeMessage(runtimeOperator(), worker.ID, "resume", "wake", 0, true)
	if err != nil || !created {
		t.Fatalf("resume send: %v %v", created, err)
	}
	agent, _ = es.RuntimeAgentByID(worker.ID)
	if agent.State != RuntimeStateQueued {
		t.Fatalf("resume state=%s", agent.State)
	}
	woken, _ := es.GetNode(claim.Agent.IntentID)
	if woken.State != "open" {
		t.Fatalf("intent=%s", woken.State)
	}
	resumed := mustClaim(t, es, claim.Agent.IntentID, "runner")
	if resumed.Agent.Generation != claim.Agent.Generation+1 {
		t.Fatalf("generation=%d", resumed.Agent.Generation)
	}
	if _, _, err := es.SendRuntimeMessage(stale, worker.ID, "stale", "x", 0, false); !errors.Is(err, ErrRuntimeLease) {
		t.Fatalf("stale sender: %v", err)
	}
	_ = msg
}

func TestDeliveryRestartRedeliveryAndAck(t *testing.T) {
	_, es := openExploration(t, "delivery", "mailbox")
	coord := mustCoordinator(t, es)
	worker := mustSpawnWorker(t, es, coord.ID, "recipient")
	claim := mustClaim(t, es, worker.IntentID, "runner")
	actor := actorOf(claim.Agent)

	first, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "m1", "one", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "m2", "two", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	peerIntent := mustIntent(t, es, "peer work")
	peer := mustClaim(t, es, peerIntent, "peer")
	if _, _, err := es.SendRuntimeMessage(actorOf(peer.Agent), claim.Agent.ID, "m3", "three", 0, false); err != nil {
		t.Fatal(err)
	}

	batch, err := es.DeliverRuntimeMessages(actor, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 3 || batch[0].ID != first.ID || batch[1].ID != second.ID {
		t.Fatalf("batch=%+v", batch)
	}
	for _, m := range batch {
		if m.State != RuntimeMessageDelivered || m.DeliveryGeneration != claim.Agent.Generation || m.AcknowledgedAt != nil {
			t.Fatalf("delivered=%+v", m)
		}
	}

	// A restart pauses identities but keeps delivery state and no ack.
	if err := es.RecoverRuntimeAgents(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{first.ID, second.ID} {
		stored, err := es.loadRuntimeMessage(es.db, id, false)
		if err != nil || stored.State != RuntimeMessageDelivered || stored.AcknowledgedAt != nil {
			t.Fatalf("restart message=%+v err=%v", stored, err)
		}
	}

	// Explicit resume, then the next generation takes the unacked rows over.
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "resume", "go", 0, true); err != nil {
		t.Fatal(err)
	}
	next := mustClaim(t, es, worker.IntentID, "runner")
	nextActor := actorOf(next.Agent)
	if next.Agent.Generation != claim.Agent.Generation+1 {
		t.Fatalf("generation=%d", next.Agent.Generation)
	}
	redelivered, err := es.DeliverRuntimeMessages(nextActor, 10)
	if err != nil {
		t.Fatal(err)
	}
	// The earlier three rows, plus the resume message still queued.
	if len(redelivered) != 4 {
		t.Fatalf("redelivered=%d", len(redelivered))
	}
	for _, m := range redelivered {
		if m.DeliveryGeneration != next.Agent.Generation || m.AcknowledgedAt != nil {
			t.Fatalf("takeover=%+v", m)
		}
	}

	// Stale ack is fenced; the current generation ack sticks.
	if err := es.AckRuntimeMessages(actor, []int64{first.ID}); !errors.Is(err, ErrRuntimeLease) {
		t.Fatalf("stale ack: %v", err)
	}
	ids := make([]int64, 0, len(redelivered))
	for _, m := range redelivered {
		ids = append(ids, m.ID)
	}
	if err := es.AckRuntimeMessages(nextActor, ids); err != nil {
		t.Fatal(err)
	}
	if err := es.AckRuntimeMessages(nextActor, ids); err != nil {
		t.Fatalf("repeat ack: %v", err)
	}
	after, err := es.DeliverRuntimeMessages(nextActor, 10)
	if err != nil || len(after) != 0 {
		t.Fatalf("acked redelivered: %d %v", len(after), err)
	}
}

func TestCompleteAcksOnlyDeliveredAndReceiptsOnce(t *testing.T) {
	_, es := openExploration(t, "consumption", "mailbox")
	coord := mustCoordinator(t, es)
	worker := mustSpawnWorker(t, es, coord.ID, "consumer")
	claim := mustClaim(t, es, worker.IntentID, "runner")
	actor := actorOf(claim.Agent)

	delivered1, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "c1", "one", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	delivered2, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "c2", "two", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.DeliverRuntimeMessages(actor, 10); err != nil {
		t.Fatal(err)
	}
	queued, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "c3", "three", 0, false)
	if err != nil {
		t.Fatal(err)
	}

	if err := es.CompleteRuntimeAgent(actor, "done", "finished", []int64{delivered1.ID, queued.ID, 999999}); err != nil {
		t.Fatal(err)
	}
	one, _ := es.loadRuntimeMessage(es.db, delivered1.ID, false)
	two, _ := es.loadRuntimeMessage(es.db, delivered2.ID, false)
	still, _ := es.loadRuntimeMessage(es.db, queued.ID, false)
	if one.State != RuntimeMessageAcknowledged || two.State != RuntimeMessageDelivered || still.State != RuntimeMessageQueued {
		t.Fatalf("states: %s %s %s", one.State, two.State, still.State)
	}

	// Exactly one parent receipt, and repeat completion does not add another.
	receipts, err := es.RuntimeMessages(runtimeOperatorWithAgent(coord.ID), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	countResults := func(list []RuntimeMessage) int {
		n := 0
		for _, m := range list {
			if m.Kind == RuntimeKindResult && m.SenderID == claim.Agent.ID {
				n++
			}
		}
		return n
	}
	if countResults(receipts) != 1 {
		t.Fatalf("receipts=%d", countResults(receipts))
	}
	if err := es.CompleteRuntimeAgent(actor, "done", "finished", []int64{delivered2.ID}); err != nil {
		t.Fatalf("repeat complete: %v", err)
	}
	receipts, _ = es.RuntimeMessages(runtimeOperatorWithAgent(coord.ID), 0, 50)
	if countResults(receipts) != 1 {
		t.Fatalf("repeat receipt=%d", countResults(receipts))
	}
	two, _ = es.loadRuntimeMessage(es.db, delivered2.ID, false)
	if two.State != RuntimeMessageAcknowledged {
		t.Fatalf("second consumed=%s", two.State)
	}

	// Bad intent states are rejected, not stored as free text.
	badIntent := mustIntent(t, es, "bad state")
	bad := mustClaim(t, es, badIntent, "runner")
	if err := es.CompleteRuntimeAgent(actorOf(bad.Agent), "finished", "", nil); !errors.Is(err, ErrRuntimeInvalid) {
		t.Fatalf("invalid state: %v", err)
	}
}

func runtimeOperatorWithAgent(id int64) RuntimeActor {
	return RuntimeActor{AgentID: id, Operator: "operator"}
}

func TestReplyRulesAndHopLimit(t *testing.T) {
	_, es := openExploration(t, "replies", "mailbox")
	aClaim := mustClaim(t, es, mustIntent(t, es, "alpha work"), "a")
	bClaim := mustClaim(t, es, mustIntent(t, es, "beta work"), "b")
	cClaim := mustClaim(t, es, mustIntent(t, es, "gamma work"), "c")
	aID := aClaim.Agent.ID

	root, _, err := es.SendRuntimeMessage(runtimeOperator(), aID, "r1", "root", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	// A replies to the operator.
	back, created, err := es.SendRuntimeMessage(actorOf(aClaim.Agent), 0, "r2", "ack", root.ID, false)
	if err != nil || !created || back.Hop != 2 {
		t.Fatalf("operator reply: %+v %v %v", back, created, err)
	}
	// Operator replies to A's outbound.
	third, _, err := es.SendRuntimeMessage(runtimeOperator(), aID, "r3", "again", back.ID, false)
	if err != nil || third.Hop != 3 {
		t.Fatalf("operator continuation: %+v %v", third, err)
	}
	// A/B thread: B may reply to A's message and A may continue it.
	bRoot, _, err := es.SendRuntimeMessage(actorOf(aClaim.Agent), bClaim.Agent.ID, "r4", "ask", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SendRuntimeMessage(actorOf(bClaim.Agent), aID, "r5", "answer", bRoot.ID, false); err != nil {
		t.Fatalf("peer reply: %v", err)
	}
	// A third party cannot continue the A/B thread.
	if _, _, err := es.SendRuntimeMessage(actorOf(cClaim.Agent), aID, "r6", "intrude", bRoot.ID, false); !errors.Is(err, ErrRuntimeInvalid) {
		t.Fatalf("third-party reply: %v", err)
	}

	// Cross-engagement reply target is rejected: this store cannot see it.
	_, other := openExploration(t, "reply other", "other")
	otherClaim := mustClaim(t, other, mustIntent(t, other, "foreign"), "other")
	otherMsg, _, err := other.SendRuntimeMessage(actorOf(otherClaim.Agent),
		otherClaim.Agent.ID, "other-root", "x", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SendRuntimeMessage(actorOf(aClaim.Agent), aID, "r7", "cross", otherMsg.ID, false); !errors.Is(err, ErrRuntimeInvalid) {
		t.Fatalf("cross-engagement reply: %v", err)
	}

	// Hop 8 is the ceiling: build 1..8 then fail at 9.
	prev := root
	sender := runtimeOperator()
	for hop := 2; hop <= RuntimeMaxReplyHops; hop++ {
		recipient := aID
		if sender.Operator == "" {
			recipient = 0
		}
		msg, _, err := es.SendRuntimeMessage(sender, recipient, fmt.Sprintf("hop-%d", hop), "x", prev.ID, false)
		if err != nil {
			t.Fatalf("hop %d: %v", hop, err)
		}
		if msg.Hop != hop {
			t.Fatalf("hop=%d want %d", msg.Hop, hop)
		}
		prev = msg
		if sender.Operator == "" {
			sender = runtimeOperator()
		} else {
			sender = actorOf(aClaim.Agent)
		}
	}
	if _, _, err := es.SendRuntimeMessage(sender, 0, "hop-9", "x", prev.ID, false); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("hop cap: %v", err)
	}
}

func TestResultTruncationIsMarked(t *testing.T) {
	_, es := openExploration(t, "result truncation", "long output")
	coord := mustCoordinator(t, es)
	worker := mustSpawnWorker(t, es, coord.ID, "verbose")
	claim := mustClaim(t, es, worker.IntentID, "run")

	long := strings.Repeat("x", RuntimeMaxResultBytes+500)
	if err := es.CompleteRuntimeAgent(actorOf(claim.Agent), "done", long, nil); err != nil {
		t.Fatal(err)
	}
	agent, err := es.RuntimeAgentByID(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(agent.Result) > RuntimeMaxResultBytes || !strings.Contains(agent.Result, "truncated") {
		t.Fatalf("stored result len=%d marked=%v", len(agent.Result), strings.Contains(agent.Result, "truncated"))
	}
	receipts, err := es.RuntimeMessages(runtimeOperatorWithAgent(coord.ID), 0, 50)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("receipts=%d err=%v", len(receipts), err)
	}
	receipt := receipts[0]
	if receipt.Kind != RuntimeKindResult || len(receipt.Body) > RuntimeMaxResultBytes ||
		!strings.Contains(receipt.Body, "truncated") {
		t.Fatalf("receipt len=%d body marked=%v", len(receipt.Body),
			strings.Contains(receipt.Body, "truncated"))
	}
}

func TestMessageAndBodyCapsAndScopedViews(t *testing.T) {
	_, es := openExploration(t, "message caps", "mailbox")
	coord := mustCoordinator(t, es)
	a := mustSpawnWorker(t, es, coord.ID, "alpha")
	claim := mustClaim(t, es, a.IntentID, "a")

	i := 1
	for ; i <= RuntimeMaxAdmittedMessages; i++ {
		if _, _, err := es.SendRuntimeMessage(runtimeOperator(), a.ID, fmt.Sprintf("cap-%d", i), "x", 0, false); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), a.ID, "cap-over", "x", 0, false); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("admitted cap: %v", err)
	}
	// A result receipt does not consume an admitted message slot.
	if err := es.CompleteRuntimeAgent(actorOf(claim.Agent), "done", "ok", nil); err != nil {
		t.Fatal(err)
	}
	receipts, err := es.RuntimeMessages(runtimeOperatorWithAgent(coord.ID), 0, 200)
	if err != nil || len(receipts) != 1 || receipts[0].Kind != RuntimeKindResult {
		t.Fatalf("receipt=%+v err=%v", receipts, err)
	}

	// Body boundary on a fresh engagement so the admitted cap cannot mask it.
	_, bodyStore := openExploration(t, "body cap", "bytes")
	bodyCoord := mustCoordinator(t, bodyStore)
	bodyWorker := mustSpawnWorker(t, bodyStore, bodyCoord.ID, "bounded")
	if _, _, err := bodyStore.SendRuntimeMessage(runtimeOperator(), bodyWorker.ID, "max",
		strings.Repeat("a", RuntimeMaxMessageBytes), 0, false); err != nil {
		t.Fatalf("body at cap: %v", err)
	}
	if _, _, err := bodyStore.SendRuntimeMessage(runtimeOperator(), bodyWorker.ID, "over",
		strings.Repeat("a", RuntimeMaxMessageBytes+1), 0, false); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("body cap: %v", err)
	}

	// Scoped views: A sees only its own rows, the operator sees everything.
	aView, err := es.RuntimeMessages(actorOf(claim.Agent), 0, 500)
	if err != nil || len(aView) != RuntimeMaxAdmittedMessages {
		t.Fatalf("agent view=%d err=%v", len(aView), err)
	}
	for _, m := range aView {
		if m.SenderID != claim.Agent.ID && m.RecipientID != claim.Agent.ID {
			t.Fatalf("foreign row in view: %+v", m)
		}
	}
	all, err := es.RuntimeMessages(runtimeOperator(), 0, 500)
	if err != nil || len(all) < RuntimeMaxAdmittedMessages {
		t.Fatalf("operator view=%d err=%v", len(all), err)
	}
	page, err := es.RuntimeMessages(runtimeOperator(), aView[10].ID, 5)
	if err != nil || len(page) != 5 || page[0].ID <= aView[10].ID {
		t.Fatalf("after page=%d err=%v", len(page), err)
	}
	if _, err := es.RuntimeMessages(runtimeOperatorWithAgent(a.ID), 0, 50); err != nil {
		t.Fatalf("selected operator view: %v", err)
	}
}

func TestRosterCountsAndLeaseHidden(t *testing.T) {
	_, es := openExploration(t, "counts", "mailbox")
	coord := mustCoordinator(t, es)
	a := mustSpawnWorker(t, es, coord.ID, "alpha")
	claim := mustClaim(t, es, a.IntentID, "a")
	actor := actorOf(claim.Agent)

	one, _, _ := es.SendRuntimeMessage(runtimeOperator(), a.ID, "n1", "one", 0, false)
	if _, err := es.DeliverRuntimeMessages(actor, 10); err != nil {
		t.Fatal(err)
	}
	if err := es.AckRuntimeMessages(actor, []int64{one.ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), a.ID, "n2", "two", 0, false); err != nil {
		t.Fatal(err)
	}

	agents, err := es.ListRuntimeAgents()
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if agent.ID != a.ID {
			continue
		}
		if agent.QueuedMessages != 1 || agent.Acknowledged != 1 || agent.DeliveredMessages != 0 {
			t.Fatalf("counts=%+v", agent)
		}
		if agent.LastMessageAt == nil {
			t.Fatal("last message missing")
		}
		return
	}
	t.Fatal("worker missing from roster")
}
