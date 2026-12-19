// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func runtimeOperator() RuntimeActor { return RuntimeActor{Operator: "operator"} }

func mustCoordinator(t *testing.T, es *ExplorationStore) RuntimeAgent {
	t.Helper()
	a, err := es.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustSpawnWorker(t *testing.T, es *ExplorationStore, parent int64, name string) RuntimeAgent {
	t.Helper()
	a, created, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: name, Brief: "brief " + name, Context: "ctx", ParentID: parent,
	})
	if err != nil || !created {
		t.Fatalf("spawn %s: created=%v err=%v", name, created, err)
	}
	return a
}

// mustSpawnWorkerIfMissing returns the existing worker by name or spawns it.
func mustSpawnWorkerIfMissing(t *testing.T, es *ExplorationStore, parent int64, name string) RuntimeAgent {
	t.Helper()
	agents, err := es.ListRuntimeAgents()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if a.Name == name {
			return a
		}
	}
	return mustSpawnWorker(t, es, parent, name)
}

func mustClaim(t *testing.T, es *ExplorationStore, intent int64, runner string) *RuntimeIntentClaim {
	t.Helper()
	claim, err := es.ClaimIntent(intent, runner)
	if err != nil || claim == nil {
		t.Fatalf("claim %d: claim=%v err=%v", intent, claim, err)
	}
	return claim
}

func actorOf(a RuntimeAgent) RuntimeActor {
	return RuntimeActor{AgentID: a.ID, Generation: a.Generation}
}

func mustComplete(t *testing.T, es *ExplorationStore, a RuntimeAgent, state, result string, consumed []int64) {
	t.Helper()
	if err := es.CompleteRuntimeAgent(actorOf(a), state, result, consumed); err != nil {
		t.Fatalf("complete %s: %v", a.Name, err)
	}
}

func TestRuntimeCoordinatorIsSingleAndLeaseBound(t *testing.T) {
	_, es := openExploration(t, "coordinator", "lead")

	first := mustCoordinator(t, es)
	second := mustCoordinator(t, es)
	if first.ID != second.ID {
		t.Fatalf("coordinator duplicated: %d then %d", first.ID, second.ID)
	}
	agents, err := es.ListRuntimeAgents()
	if err != nil || len(agents) != 1 || agents[0].AgentKey != RuntimeKeyPlanner {
		t.Fatalf("roster=%+v err=%v", agents, err)
	}

	leased, err := es.ClaimRuntimeCoordinator("planner-a")
	if err != nil || leased.Generation != 1 || leased.State != RuntimeStateRunning {
		t.Fatalf("claim: %+v err=%v", leased, err)
	}
	if _, err := es.ClaimRuntimeCoordinator("planner-b"); !errors.Is(err, ErrRuntimeLease) {
		t.Fatalf("foreign lease: %v", err)
	}
	if err := es.CompleteRuntimeAgent(actorOf(leased), "idle", "round done", nil); err != nil {
		t.Fatalf("complete: %v", err)
	}
	taken, err := es.ClaimRuntimeCoordinator("planner-b")
	if err != nil || taken.Generation != 2 {
		t.Fatalf("reclaim after idle: %+v err=%v", taken, err)
	}

	// Planner heartbeat generations are not capped at four.
	for i := range 6 {
		if err := es.CompleteRuntimeAgent(actorOf(taken), "idle", "", nil); err != nil {
			t.Fatalf("round %d complete: %v", i, err)
		}
		taken, err = es.ClaimRuntimeCoordinator("planner-b")
		if err != nil {
			t.Fatalf("round %d claim: %v", i, err)
		}
	}
	if taken.Generation < 7 {
		t.Fatalf("planner generation capped: %d", taken.Generation)
	}
	if taken.LeaseOwner != "planner-b" || taken.LeaseExpiresAt == nil {
		t.Fatalf("lease not renewed: %+v", taken)
	}
}

func TestSpawnCapsIdempotencyAndDepth(t *testing.T) {
	_, es := openExploration(t, "spawn caps", "bounded")
	coord := mustCoordinator(t, es)

	// Identical replay, then a conflicting replay.
	first, created, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		ClientID: "c1", Name: "alpha", Brief: "a", ParentID: coord.ID,
	})
	if err != nil || !created {
		t.Fatalf("spawn: %v %v", created, err)
	}
	replay, created, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		ClientID: "c1", Name: "alpha", Brief: "a", ParentID: coord.ID,
	})
	if err != nil || created || replay.ID != first.ID {
		t.Fatalf("replay: %+v created=%v err=%v", replay, created, err)
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		ClientID: "c1", Name: "alpha", Brief: "different", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("conflicting replay: %v", err)
	}
	// Another operator has its own key space, then retires to free the slot.
	otherOp := RuntimeActor{Operator: "operator-2"}
	foreignKey, created, err := es.SpawnRuntimeAgent(otherOp, SpawnRuntimeAgentInput{
		ClientID: "c1", Name: "alpha-2", ParentID: coord.ID,
	})
	if err != nil || !created || foreignKey.ID == first.ID {
		t.Fatalf("second operator key: %+v created=%v err=%v", foreignKey, created, err)
	}
	if _, err := es.SoftDeleteIntent(foreignKey.IntentID, "key check"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "alpha", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("duplicate name: %v", err)
	}

	// Context nodes are engagement-bound.
	_, other := openExploration(t, "spawn other", "other")
	foreign, err := other.AddIntent(map[string]any{"summary": "foreign"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "foreignctx", ParentID: coord.ID, ContextNodeIDs: []int64{foreign},
	}); !errors.Is(err, ErrRuntimeInvalid) {
		t.Fatalf("foreign context: %v", err)
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "bigctx", ParentID: coord.ID, Context: strings.Repeat("x", RuntimeMaxContextBytes+1),
	}); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("context cap: %v", err)
	}

	// Depth: Coordinator -> alpha (1) -> beta (2) -> gamma rejected.
	beta := mustSpawnWorker(t, es, first.ID, "beta")
	if beta.Depth != 2 {
		t.Fatalf("depth=%d", beta.Depth)
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "gamma", ParentID: beta.ID,
	}); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("depth cap: %v", err)
	}

	mustSpawnWorker(t, es, coord.ID, "delta")

	// A model actor always parents itself regardless of the requested parent.
	modelIntent := mustIntent(t, es, "model spawn")
	claim := mustClaim(t, es, modelIntent, "worker-model")
	if _, err := es.SoftDeleteIntent(beta.IntentID, "superseded"); err != nil {
		t.Fatal(err)
	}
	child, created, err := es.SpawnRuntimeAgent(actorOf(claim.Agent), SpawnRuntimeAgentInput{
		Name: "child", Brief: "sub", ParentID: coord.ID,
	})
	if err != nil || !created {
		t.Fatalf("model spawn: %v %v", created, err)
	}
	if child.ParentID != claim.Agent.ID || child.Depth != claim.Agent.Depth+1 {
		t.Fatalf("model parent=%d depth=%d", child.ParentID, child.Depth)
	}

	// The fourth live worker fills the concurrency cap; a fifth is refused.
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "epsilon", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("concurrency cap: %v", err)
	}

	// Cross-engagement lookup is absent, not another engagement's row.
	if _, err := other.RuntimeAgentByID(first.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-engagement get: %v", err)
	}
}

func TestLifetimeInstanceCap(t *testing.T) {
	_, es := openExploration(t, "lifetime cap", "retire")
	coord := mustCoordinator(t, es)
	for i := range RuntimeMaxLifetimeInstances {
		a := mustSpawnWorker(t, es, coord.ID, fmt.Sprintf("life-%d", i))
		if _, err := es.SoftDeleteIntent(a.IntentID, "retired"); err != nil {
			t.Fatalf("retire %d: %v", i, err)
		}
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "one-too-many", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("lifetime cap: %v", err)
	}
	// A stopped slot is not a concurrency slot, so the refusal is lifetime.
	var live, total int
	if err := es.db.QueryRow(`SELECT COUNT(*) FILTER (WHERE state<>$2), COUNT(*)
FROM runtime_agents WHERE exploration_id=$1 AND agent_key=$3`,
		es.ID(), RuntimeStateStopped, RuntimeKeyWorker).Scan(&live, &total); err != nil {
		t.Fatal(err)
	}
	if total != RuntimeMaxLifetimeInstances || live != 0 {
		t.Fatalf("live=%d total=%d", live, total)
	}
}

func TestClaimIntentCreatesOneDeterministicIdentity(t *testing.T) {
	_, es := openExploration(t, "claim race", "one winner")
	intent := mustIntent(t, es, "contended")

	const contenders = 10
	var winners atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range contenders {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			claim, err := es.ClaimIntent(intent, fmt.Sprintf("w%d", i))
			if err != nil {
				t.Errorf("claim %d: %v", i, err)
				return
			}
			if claim != nil {
				winners.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners=%d", winners.Load())
	}

	node, err := es.GetNode(intent)
	if err != nil || node.State != "running" || node.Owner == "" {
		t.Fatalf("node=%+v err=%v", node, err)
	}
	agents, err := es.ListRuntimeAgents()
	if err != nil || len(agents) != 2 || agents[0].AgentKey != RuntimeKeyPlanner {
		t.Fatalf("agents=%+v err=%v", agents, err)
	}
	coord, worker := agents[0], agents[1]
	want := fmt.Sprintf("Worker-%d", intent)
	if worker.Name != want || worker.Generation != 1 || worker.IntentID != intent ||
		worker.ParentID != coord.ID {
		t.Fatalf("identity=%+v want name %s parent %d", worker, want, coord.ID)
	}
	if again, _ := es.ClaimIntent(intent, "late"); again != nil {
		t.Fatal("running intent claimed twice")
	}
}

func TestConcurrentClaimAdmissionStopsAtFour(t *testing.T) {
	_, es := openExploration(t, "admission", "four live")
	coord := mustCoordinator(t, es)

	intents := make([]int64, 8)
	for i := range intents {
		intents[i] = mustIntent(t, es, fmt.Sprintf("intent %d", i))
	}
	var wins atomic.Int32
	var limited atomic.Int32
	claimed := make(chan *RuntimeIntentClaim, RuntimeMaxConcurrentWorkers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, id := range intents {
		wg.Add(1)
		go func(i int, id int64) {
			defer wg.Done()
			<-start
			claim, err := es.ClaimIntent(id, fmt.Sprintf("w%d", i))
			switch {
			case err == nil && claim != nil:
				wins.Add(1)
				claimed <- claim
			case errors.Is(err, ErrRuntimeLimit):
				limited.Add(1)
			case err != nil:
				t.Errorf("claim %d: %v", id, err)
			}
		}(i, id)
	}
	close(start)
	wg.Wait()
	if wins.Load() != RuntimeMaxConcurrentWorkers || limited.Load() != 4 {
		t.Fatalf("wins=%d limited=%d", wins.Load(), limited.Load())
	}
	close(claimed)
	var first *RuntimeIntentClaim
	for c := range claimed {
		if first == nil {
			first = c
		}
	}

	// An idle (completed) identity stops consuming a concurrency slot, but a
	// stopped one is still a lifetime instance.
	mustComplete(t, es, first.Agent, "done", "", nil)
	mustSpawnWorker(t, es, coord.ID, "freed-slot")
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "still-full", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("idle identity still capped: %v", err)
	}
	agents, _ := es.ListRuntimeAgents()
	if len(agents) != RuntimeMaxConcurrentWorkers+2 {
		t.Fatalf("roster=%d", len(agents))
	}
}

func TestClaimGenerationCapAndStaleFencing(t *testing.T) {
	_, es := openExploration(t, "generations", "four runs")
	intent := mustIntent(t, es, "retried work")

	claim := mustClaim(t, es, intent, "runner")
	for generation := int64(1); generation <= RuntimeMaxGenerations; generation++ {
		if claim.Agent.Generation != generation {
			t.Fatalf("generation=%d want %d", claim.Agent.Generation, generation)
		}
		stale := actorOf(claim.Agent)
		mustComplete(t, es, claim.Agent, "paused", fmt.Sprintf("run %d", generation), nil)
		if _, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID,
			fmt.Sprintf("resume-%d", generation), "continue", 0, true); err != nil {
			t.Fatalf("resume %d: %v", generation, err)
		}

		if generation == RuntimeMaxGenerations {
			// The final resume queued the identity; the fifth claim is over cap.
			over, capErr := es.ClaimIntent(intent, "runner")
			if !errors.Is(capErr, ErrRuntimeLimit) || over != nil {
				t.Fatalf("generation cap: claim=%v err=%v", over, capErr)
			}
			node, _ := es.GetNode(intent)
			if node.State != "open" {
				t.Fatalf("intent left %s", node.State)
			}
			agent, err := es.RuntimeAgentByID(stale.AgentID)
			if err != nil || agent.Generation != RuntimeMaxGenerations || agent.State != RuntimeStateQueued {
				t.Fatalf("agent=%+v err=%v", agent, err)
			}
			continue
		}

		// Bump the generation so the saved actor is demonstrably stale.
		claim = mustClaim(t, es, intent, "runner")
		agent, err := es.RuntimeAgentByID(claim.Agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := es.SendRuntimeMessage(stale, agent.ID, "stale-send", "x", 0, false); !errors.Is(err, ErrRuntimeLease) {
			t.Fatalf("stale send: %v", err)
		}
		if err := es.CompleteRuntimeAgent(stale, "done", "stale", nil); !errors.Is(err, ErrRuntimeLease) {
			t.Fatalf("stale complete: %v", err)
		}
		if err := es.AckRuntimeMessages(stale, []int64{1}); !errors.Is(err, ErrRuntimeLease) {
			t.Fatalf("stale ack: %v", err)
		}
	}
}

func TestIdleReactivationChecksConcurrency(t *testing.T) {
	_, es := openExploration(t, "idle activation", "cap")
	coord := mustCoordinator(t, es)
	w1 := mustSpawnWorker(t, es, coord.ID, "idle-one")
	mustSpawnWorker(t, es, coord.ID, "reserved-two")
	w3 := mustSpawnWorker(t, es, coord.ID, "reserved-three")
	mustSpawnWorker(t, es, coord.ID, "reserved-four")

	claim := mustClaim(t, es, w1.IntentID, "one")
	mustComplete(t, es, claim.Agent, "done", "first", nil)
	// Fill the fourth reserved slot; w1 is idle and outside the count.
	mustSpawnWorker(t, es, coord.ID, "reserved-five")

	// Direct claim of an open intent from an idle identity is an activation.
	if err := es.SetIntentState(w1.IntentID, "open"); err != nil {
		t.Fatal(err)
	}
	if again, err := es.ClaimIntent(w1.IntentID, "one"); !errors.Is(err, ErrRuntimeLimit) || again != nil {
		t.Fatalf("idle claim activation: claim=%v err=%v", again, err)
	}
	// Put the outcome back to terminal; resume must reopen done as well.
	if err := es.SetIntentState(w1.IntentID, "done"); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := es.db.QueryRow(`SELECT COUNT(*) FROM runtime_agent_messages WHERE exploration_id=$1`,
		es.ID()).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), w1.ID, "wake", "go", 0, true); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("idle resume activation: %v", err)
	}
	var after int
	if err := es.db.QueryRow(`SELECT COUNT(*) FROM runtime_agent_messages WHERE exploration_id=$1`,
		es.ID()).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("failed activation inserted a message: %d -> %d", before, after)
	}
	if agent, _ := es.RuntimeAgentByID(w1.ID); agent.State != RuntimeStateIdle {
		t.Fatalf("rejected activation changed state: %s", agent.State)
	}

	// Releasing one reserved slot admits the wake-up.
	if _, err := es.SoftDeleteIntent(w3.IntentID, "free slot"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), w1.ID, "wake", "go", 0, true); err != nil {
		t.Fatalf("resume after free slot: %v", err)
	}
	if reopened, _ := es.GetNode(w1.IntentID); reopened.State != "open" {
		t.Fatalf("resume left intent %s", reopened.State)
	}
	if resumed := mustClaim(t, es, w1.IntentID, "one"); resumed.Agent.Generation != 2 {
		t.Fatalf("generation=%d", resumed.Agent.Generation)
	}
}

func TestRecoverPausesIdentitiesAndPreservesQueue(t *testing.T) {
	_, es := openExploration(t, "recover", "restart")
	intent := mustIntent(t, es, "interrupted")
	idle := mustIntent(t, es, "still queued")
	claim := mustClaim(t, es, intent, "runner")
	msg, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "pending", "do not lose me", 0, false)
	if err != nil {
		t.Fatal(err)
	}

	legacy, err := es.AddNode(KindIntent, map[string]any{"summary": "legacy"}, 1, "running", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := es.RecoverRuntimeAgents(); err != nil {
		t.Fatal(err)
	}
	agent, _ := es.RuntimeAgentByID(claim.Agent.ID)
	if agent.State != RuntimeStatePaused || agent.LeaseOwner != "" {
		t.Fatalf("agent after recover=%+v", agent)
	}
	node, _ := es.GetNode(intent)
	if node.State != RuntimeStatePaused {
		t.Fatalf("intent after recover=%s", node.State)
	}
	kept, err := es.GetNode(idle)
	if err != nil || kept.State != "open" {
		t.Fatalf("queued intent=%+v err=%v", kept, err)
	}
	if again, _ := es.ClaimIntent(intent, "runner"); again != nil {
		t.Fatal("paused intent auto-reclaimed")
	}
	legacyNode, _ := es.GetNode(legacy)
	if legacyNode.State != RuntimeStatePaused {
		t.Fatalf("legacy running intent=%s", legacyNode.State)
	}
	// A legacy paused intent has no identity to resume; an explicit claim is
	// what creates one and reopens the work.
	if legacyClaim := mustClaim(t, es, legacy, "legacy-runner"); legacyClaim.Agent.Generation != 1 {
		t.Fatalf("legacy claim generation=%d", legacyClaim.Agent.Generation)
	}

	// The queued message survived untouched and still needs explicit resume.
	stored, err := es.loadRuntimeMessage(es.db, msg.ID, false)
	if err != nil || stored.State != RuntimeMessageQueued || stored.AcknowledgedAt != nil {
		t.Fatalf("message=%+v err=%v", stored, err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), agent.ID, "resume", "continue", 0, true); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed := mustClaim(t, es, intent, "runner"); resumed.Agent.Generation != 2 {
		t.Fatalf("resume generation=%d", resumed.Agent.Generation)
	}
}

func TestRecoverPausesRunningIdentityAndIntent(t *testing.T) {
	_, es := openExploration(t, "recover one", "boot")
	intent := mustIntent(t, es, "left running")
	claim := mustClaim(t, es, intent, "crashed")

	if err := es.RecoverRuntimeAgents(); err != nil {
		t.Fatal(err)
	}
	node, _ := es.GetNode(intent)
	if node.State != RuntimeStatePaused {
		t.Fatalf("node=%s", node.State)
	}
	agent, _ := es.RuntimeAgentByID(claim.Agent.ID)
	if agent.State != RuntimeStatePaused || agent.LeaseOwner != "" {
		t.Fatalf("agent=%+v", agent)
	}
	if again, err := es.ClaimIntent(intent, "fresh"); err != nil || again != nil {
		t.Fatalf("paused intent auto-reclaimed: claim=%v err=%v", again, err)
	}
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), agent.ID, "resume", "go", 0, true); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed := mustClaim(t, es, intent, "fresh"); resumed.Agent.Generation != 2 {
		t.Fatalf("generation=%d", resumed.Agent.Generation)
	}
}

func TestSoftDeleteStopsIdentity(t *testing.T) {
	_, es := openExploration(t, "soft delete", "retire")
	coord := mustCoordinator(t, es)
	intent := mustIntent(t, es, "deleted work")
	claim := mustClaim(t, es, intent, "runner")

	if _, err := es.SoftDeleteIntent(intent, "superseded"); err != nil {
		t.Fatal(err)
	}
	// The cancelled run still finishes; it must not revive the retired
	// identity or reopen the deleted intent.
	mustComplete(t, es, claim.Agent, "done", "output after cancel", nil)
	agent, err := es.RuntimeAgentByID(claim.Agent.ID)
	if err != nil || agent.State != RuntimeStateStopped || agent.LeaseOwner != "" {
		t.Fatalf("agent=%+v err=%v", agent, err)
	}
	node, _ := es.GetNode(intent)
	if node.State != StateIntentDeleted {
		t.Fatalf("node=%s", node.State)
	}
	receipts, err := es.RuntimeMessages(runtimeOperatorWithAgent(coord.ID), 0, 50)
	if err != nil || len(receipts) != 1 || receipts[0].Kind != RuntimeKindResult ||
		!strings.Contains(receipts[0].Body, runtimeCancelledResultMarker) {
		t.Fatalf("receipt=%+v err=%v", receipts, err)
	}

	// Resume cannot queue a deleted intent.
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), claim.Agent.ID, "resume", "go", 0, true); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("resume deleted: %v", err)
	}
	if agent, _ = es.RuntimeAgentByID(claim.Agent.ID); agent.State != RuntimeStateStopped {
		t.Fatalf("resume poisoned identity: %s", agent.State)
	}

	// The retired identity holds no live slot: four fresh workers fit.
	for _, name := range []string{"slot-a", "slot-b", "slot-c", "slot-d"} {
		mustSpawnWorker(t, es, coord.ID, name)
	}
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "slot-e", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeLimit) {
		t.Fatalf("fourth slot story: %v", err)
	}
	// Free one slot and prove an implicit claim still gets its deterministic
	// name with no raw unique-violation.
	slotB := mustSpawnWorkerIfMissing(t, es, coord.ID, "slot-b")
	if _, err := es.SoftDeleteIntent(slotB.IntentID, "free"); err != nil {
		t.Fatal(err)
	}
	free := mustIntent(t, es, "implicit after stop")
	implicit := mustClaim(t, es, free, "runner")
	if implicit.Agent.Name != fmt.Sprintf("Worker-%d", free) || implicit.Agent.ParentID != coord.ID {
		t.Fatalf("implicit identity=%+v", implicit.Agent)
	}
}

func TestReservedAutoWorkerName(t *testing.T) {
	_, es := openExploration(t, "reserved names", "namespace")
	coord := mustCoordinator(t, es)

	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "Worker-123", ParentID: coord.ID,
	}); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("explicit numeric name: %v", err)
	}
	docs, created, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "Worker-Docs", ParentID: coord.ID,
	})
	if err != nil || !created {
		t.Fatalf("non-numeric Worker- name: %v %v", created, err)
	}

	// A model may not guess the namespace either.
	intent := mustIntent(t, es, "model work")
	claim := mustClaim(t, es, intent, "model")
	if _, _, err := es.SpawnRuntimeAgent(actorOf(claim.Agent), SpawnRuntimeAgentInput{
		Name: "Worker-987654",
	}); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("model numeric name: %v", err)
	}
	other := mustIntent(t, es, "real claim")
	real := mustClaim(t, es, other, "runner")
	if real.Agent.Name != fmt.Sprintf("Worker-%d", other) {
		t.Fatalf("implicit name=%s", real.Agent.Name)
	}
	_ = docs
}

func TestIdleWorkerAutoWakesWithoutResumeWhilePausedRequiresResume(t *testing.T) {
	_, es := openExploration(t, "idle auto wake", "mailbox")
	coord := mustCoordinator(t, es)
	w := mustSpawnWorker(t, es, coord.ID, "idle-worker")

	claim := mustClaim(t, es, w.IntentID, "runner")
	mustComplete(t, es, claim.Agent, "done", "finished first pass", nil)

	ag, err := es.RuntimeAgentByID(w.ID)
	if err != nil || ag.State != RuntimeStateIdle {
		t.Fatalf("after done: ag=%+v err=%v", ag, err)
	}

	// Sending to an idle worker with resume=false must auto-requeue and reopen its intent.
	if _, created, err := es.SendRuntimeMessage(runtimeOperator(), w.ID, "wake-idle-auto", "check /admin too", 0, false); err != nil || !created {
		t.Fatalf("send to idle worker with resume=false: created=%v err=%v", created, err)
	}
	ag, err = es.RuntimeAgentByID(w.ID)
	if err != nil || ag.State != RuntimeStateQueued {
		t.Fatalf("idle worker not auto-requeued: ag=%+v err=%v", ag, err)
	}
	node, err := es.GetNode(w.IntentID)
	if err != nil || node.State != "open" {
		t.Fatalf("idle worker intent not reopened: node=%+v err=%v", node, err)
	}

	// Claim and explicitly pause: resume=false must still be rejected with ErrRuntimePaused.
	claim2 := mustClaim(t, es, w.IntentID, "runner")
	mustComplete(t, es, claim2.Agent, "paused", "awaiting operator", nil)
	if _, _, err := es.SendRuntimeMessage(runtimeOperator(), w.ID, "paused-no-resume", "ping", 0, false); !errors.Is(err, ErrRuntimePaused) {
		t.Fatalf("paused worker with resume=false err=%v, want ErrRuntimePaused", err)
	}
}
