// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func openOMPTestExploration(t *testing.T) (*db.DB, *db.ExplorationStore) {
	t.Helper()
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN unset")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	expID, err := pg.CreateExploration("omp-irc-test", "verify OMP runtime IRC and delegation")
	if err != nil {
		_ = pg.Close()
		t.Fatalf("CreateExploration: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
		_ = pg.Close()
	})
	return pg, pg.Exploration(expID)
}

func actorContext(ag db.RuntimeAgent) context.Context {
	return WithRunInfo(context.Background(), RunInfo{
		ExplorationID:   ag.ExplorationID,
		AgentID:         ag.ID,
		AgentGeneration: ag.Generation,
		AgentKey:        ag.AgentKey,
	})
}

func callRuntimeToolJSON(t *testing.T, ctx context.Context, tool actool.CoreTool, payload any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	res, err := tool.Call(ctx, raw, nil)
	if err != nil {
		t.Fatalf("%s returned error: %v", tool.Name(), err)
	}
	if res.IsError {
		t.Fatalf("%s returned tool error: %s", tool.Name(), resultText(res))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("decode %s JSON (%q): %v", tool.Name(), resultText(res), err)
	}
	return out
}

func TestOMP_MainAgentEnsureClaimAndNameLookup(t *testing.T) {
	_, store := openOMPTestExploration(t)

	ensured, err := store.EnsureRuntimeMainAgent()
	if err != nil {
		t.Fatalf("EnsureRuntimeMainAgent: %v", err)
	}
	if ensured.Name != "MainAgent" || ensured.AgentKey != db.RuntimeKeyMainAgent || ensured.State != db.RuntimeStateQueued {
		t.Fatalf("unexpected ensured MainAgent: %+v", ensured)
	}

	claimed, err := store.ClaimRuntimeMainAgent("mainagent:test-1")
	if err != nil {
		t.Fatalf("ClaimRuntimeMainAgent: %v", err)
	}
	if claimed.State != db.RuntimeStateRunning || claimed.Generation != 1 || claimed.LeaseOwner != "mainagent:test-1" {
		t.Fatalf("unexpected claimed MainAgent: %+v", claimed)
	}

	// Same runner renews cleanly; foreign runner is rejected while lease is active.
	renewed, err := store.ClaimRuntimeMainAgent("mainagent:test-1")
	if err != nil {
		t.Fatalf("renew ClaimRuntimeMainAgent: %v", err)
	}
	if renewed.Generation != 2 {
		t.Fatalf("renewed generation = %d, want 2", renewed.Generation)
	}
	if _, err := store.ClaimRuntimeMainAgent("mainagent:foreign"); !errors.Is(err, db.ErrRuntimeLease) {
		t.Fatalf("foreign claim err = %v, want ErrRuntimeLease", err)
	}

	// Spawn a mixed-case worker and verify case-insensitive + agent:// lookup.
	worker, created, err := store.SpawnRuntimeAgent(
		db.RuntimeActor{AgentID: renewed.ID, Generation: renewed.Generation},
		db.SpawnRuntimeAgentInput{
			ClientID: "spawn-recon-http",
			Name:     "Recon-HTTP",
			Brief:    "Inspect HTTP surface",
			ParentID: renewed.ID,
		},
	)
	if err != nil || !created {
		t.Fatalf("SpawnRuntimeAgent: err=%v created=%v", err, created)
	}

	gotMain, err := store.RuntimeAgentByName("agent://MainAgent")
	if err != nil || gotMain.ID != renewed.ID {
		t.Fatalf("RuntimeAgentByName(agent://MainAgent) = (%+v, %v), want id %d", gotMain, err, renewed.ID)
	}
	gotWorker, err := store.RuntimeAgentByName("agent://recon-http")
	if err != nil || gotWorker.ID != worker.ID {
		t.Fatalf("RuntimeAgentByName(agent://recon-http) = (%+v, %v), want id %d", gotWorker, err, worker.ID)
	}
	if _, err := store.RuntimeAgentByName("agent://nonexistent"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing lookup err = %v, want sql.ErrNoRows", err)
	}
}

func TestOMP_ListAgentsRosterAddressesAndUnread(t *testing.T) {
	_, store := openOMPTestExploration(t)

	if _, err := store.EnsureRuntimeMainAgent(); err != nil {
		t.Fatalf("EnsureRuntimeMainAgent: %v", err)
	}
	mainAg, err := store.ClaimRuntimeMainAgent("mainagent:roster")
	if err != nil {
		t.Fatalf("ClaimRuntimeMainAgent: %v", err)
	}
	if _, err := store.EnsureRuntimeCoordinator(); err != nil {
		t.Fatalf("EnsureRuntimeCoordinator: %v", err)
	}
	coordAg, err := store.ClaimRuntimeCoordinator("planner:roster")
	if err != nil {
		t.Fatalf("ClaimRuntimeCoordinator: %v", err)
	}

	mainActor := db.RuntimeActor{AgentID: mainAg.ID, Generation: mainAg.Generation}
	workerAg, _, err := store.SpawnRuntimeAgent(mainActor, db.SpawnRuntimeAgentInput{
		ClientID: "spawn-api-recon",
		Name:     "api-recon",
		Brief:    "Probe API endpoints",
		ParentID: mainAg.ID,
	})
	if err != nil {
		t.Fatalf("SpawnRuntimeAgent: %v", err)
	}
	if _, _, err := store.SendRuntimeMessage(mainActor, workerAg.ID, "msg-1", "Check /v1/health first", 0, false); err != nil {
		t.Fatalf("SendRuntimeMessage: %v", err)
	}

	ts := NewToolSet(store, "mainagent")
	out := callRuntimeToolJSON(t, actorContext(mainAg), ts.ListAgentsTool(), map[string]any{})

	if gotSelf := int64(out["self_id"].(float64)); gotSelf != mainAg.ID {
		t.Fatalf("self_id = %d, want %d", gotSelf, mainAg.ID)
	}
	rawAgents, _ := out["agents"].([]any)
	byName := map[string]map[string]any{}
	for _, item := range rawAgents {
		entry := item.(map[string]any)
		byName[entry["name"].(string)] = entry
	}

	for _, wantName := range []string{"MainAgent", "Coordinator", "api-recon"} {
		entry, ok := byName[wantName]
		if !ok {
			t.Fatalf("missing %q in list_agents output: %+v", wantName, byName)
		}
		if entry["address"] != "agent://"+wantName {
			t.Fatalf("%s address = %v, want %q", wantName, entry["address"], "agent://"+wantName)
		}
	}
	if byName["MainAgent"]["is_self"] != true {
		t.Fatalf("MainAgent is_self = %v, want true", byName["MainAgent"]["is_self"])
	}
	if byName["Coordinator"]["is_self"] != false || int64(byName["Coordinator"]["id"].(float64)) != coordAg.ID {
		t.Fatalf("unexpected Coordinator entry: %+v", byName["Coordinator"])
	}
	workerEntry := byName["api-recon"]
	if workerEntry["is_self"] != false {
		t.Fatalf("api-recon is_self = %v, want false", workerEntry["is_self"])
	}
	if workerEntry["parent_name"] != "MainAgent" {
		t.Fatalf("api-recon parent_name = %v, want MainAgent", workerEntry["parent_name"])
	}
	if int64(workerEntry["queued_messages"].(float64)) != 1 {
		t.Fatalf("api-recon queued_messages = %v, want 1", workerEntry["queued_messages"])
	}
}

func TestOMP_SendAgentMessageByAddressAndBroadcast(t *testing.T) {
	pg, store := openOMPTestExploration(t)

	if _, err := store.EnsureRuntimeMainAgent(); err != nil {
		t.Fatalf("EnsureRuntimeMainAgent: %v", err)
	}
	mainAg, err := store.ClaimRuntimeMainAgent("mainagent:irc")
	if err != nil {
		t.Fatalf("ClaimRuntimeMainAgent: %v", err)
	}
	if _, err := store.EnsureRuntimeCoordinator(); err != nil {
		t.Fatalf("EnsureRuntimeCoordinator: %v", err)
	}
	coordAg, err := store.ClaimRuntimeCoordinator("planner:irc")
	if err != nil {
		t.Fatalf("ClaimRuntimeCoordinator: %v", err)
	}

	mainActor := db.RuntimeActor{AgentID: mainAg.ID, Generation: mainAg.Generation}
	activePeer, _, err := store.SpawnRuntimeAgent(mainActor, db.SpawnRuntimeAgentInput{
		ClientID: "spawn-active", Name: "peer-active", Brief: "Active slice", ParentID: mainAg.ID,
	})
	if err != nil {
		t.Fatalf("spawn active peer: %v", err)
	}
	pausedPeer, _, err := store.SpawnRuntimeAgent(mainActor, db.SpawnRuntimeAgentInput{
		ClientID: "spawn-paused", Name: "peer-paused", Brief: "Paused slice", ParentID: mainAg.ID,
	})
	if err != nil {
		t.Fatalf("spawn paused peer: %v", err)
	}
	stoppedPeer, _, err := store.SpawnRuntimeAgent(mainActor, db.SpawnRuntimeAgentInput{
		ClientID: "spawn-stopped", Name: "peer-stopped", Brief: "Stopped slice", ParentID: mainAg.ID,
	})
	if err != nil {
		t.Fatalf("spawn stopped peer: %v", err)
	}

	// Transition pausedPeer to paused via real claim+complete, and stoppedPeer to stopped.
	pausedClaim, err := store.ClaimIntent(pausedPeer.IntentID, "worker:paused")
	if err != nil || pausedClaim == nil {
		t.Fatalf("ClaimIntent(pausedPeer): claim=%+v err=%v", pausedClaim, err)
	}
	if err := store.CompleteRuntimeAgent(
		db.RuntimeActor{AgentID: pausedClaim.Agent.ID, Generation: pausedClaim.Agent.Generation},
		"paused", "waiting on operator", nil,
	); err != nil {
		t.Fatalf("CompleteRuntimeAgent(paused): %v", err)
	}
	if _, err := pg.Exec(`UPDATE runtime_agents SET state=$1 WHERE id=$2`, db.RuntimeStateStopped, stoppedPeer.ID); err != nil {
		t.Fatalf("mark stoppedPeer stopped: %v", err)
	}

	ts := NewToolSet(store, "mainagent")
	ctx := actorContext(mainAg)

	// Direct message using agent:// address.
	direct := callRuntimeToolJSON(t, ctx, ts.SendAgentMessageTool(), map[string]any{
		"recipient": "agent://peer-active",
		"body":      "Focus on login endpoint",
		"client_id": "direct-1",
	})
	if int64(direct["recipient_id"].(float64)) != activePeer.ID || direct["recipient_name"] != "peer-active" || direct["created"] != true {
		t.Fatalf("unexpected direct send response: %+v", direct)
	}

	// Broadcast to "all" without resume: delivers to Coordinator and peer-active,
	// skips self and stoppedPeer silently, and records peer-paused in skipped.
	bcast := callRuntimeToolJSON(t, ctx, ts.SendAgentMessageTool(), map[string]any{
		"recipient": "all",
		"body":      "Scope narrowed to /api",
		"client_id": "bcast-1",
	})
	if bcast["broadcast"] != true {
		t.Fatalf("expected broadcast=true, got %+v", bcast)
	}

	sentIDs := map[int64]bool{}
	for _, item := range bcast["sent"].([]any) {
		m := item.(map[string]any)
		sentIDs[int64(m["recipient_id"].(float64))] = true
	}
	if !sentIDs[coordAg.ID] || !sentIDs[activePeer.ID] {
		t.Fatalf("broadcast missing active peers: sentIDs=%v (want coord=%d active=%d)", sentIDs, coordAg.ID, activePeer.ID)
	}
	if sentIDs[mainAg.ID] || sentIDs[pausedPeer.ID] || sentIDs[stoppedPeer.ID] {
		t.Fatalf("broadcast unexpectedly delivered to self/paused/stopped: sentIDs=%v", sentIDs)
	}

	skippedReasons := map[int64]string{}
	for _, item := range bcast["skipped"].([]any) {
		m := item.(map[string]any)
		skippedReasons[int64(m["recipient_id"].(float64))] = m["reason"].(string)
	}
	if skippedReasons[pausedPeer.ID] != "paused" {
		t.Fatalf("expected pausedPeer (%d) skipped with reason=paused, got %+v", pausedPeer.ID, skippedReasons)
	}
	if _, hasStopped := skippedReasons[stoppedPeer.ID]; hasStopped {
		t.Fatalf("stoppedPeer should be excluded rather than listed in skipped: %+v", skippedReasons)
	}
}

func TestOMP_AwaitAgentAndAwaitAgentsByName(t *testing.T) {
	_, store := openOMPTestExploration(t)

	if _, err := store.EnsureRuntimeMainAgent(); err != nil {
		t.Fatalf("EnsureRuntimeMainAgent: %v", err)
	}
	mainAg, err := store.ClaimRuntimeMainAgent("mainagent:await")
	if err != nil {
		t.Fatalf("ClaimRuntimeMainAgent: %v", err)
	}
	mainActor := db.RuntimeActor{AgentID: mainAg.ID, Generation: mainAg.Generation}

	alpha, _, err := store.SpawnRuntimeAgent(mainActor, db.SpawnRuntimeAgentInput{
		ClientID: "spawn-alpha", Name: "child-alpha", Brief: "Alpha check", ParentID: mainAg.ID,
	})
	if err != nil {
		t.Fatalf("spawn alpha: %v", err)
	}
	beta, _, err := store.SpawnRuntimeAgent(mainActor, db.SpawnRuntimeAgentInput{
		ClientID: "spawn-beta", Name: "child-beta", Brief: "Beta check", ParentID: mainAg.ID,
	})
	if err != nil {
		t.Fatalf("spawn beta: %v", err)
	}

	alphaClaim, err := store.ClaimIntent(alpha.IntentID, "worker:alpha")
	if err != nil || alphaClaim == nil {
		t.Fatalf("ClaimIntent(alpha): claim=%+v err=%v", alphaClaim, err)
	}
	if err := store.CompleteRuntimeAgent(
		db.RuntimeActor{AgentID: alphaClaim.Agent.ID, Generation: alphaClaim.Agent.Generation},
		"done", "alpha proof collected", nil,
	); err != nil {
		t.Fatalf("CompleteRuntimeAgent(alpha): %v", err)
	}

	ts := NewToolSet(store, "mainagent")
	ctx := actorContext(mainAg)

	single := callRuntimeToolJSON(t, ctx, ts.AwaitAgentTool(), map[string]any{
		"agent_name":      "agent://child-alpha",
		"timeout_seconds": 5,
	})
	if single["state"] != "done" {
		t.Fatalf("await_agent state = %v, want done (%+v)", single["state"], single)
	}
	msg := single["message"].(map[string]any)
	if int64(msg["sender_id"].(float64)) != alpha.ID || msg["kind"] != "result" || !strings.Contains(msg["body"].(string), "alpha proof collected") {
		t.Fatalf("unexpected await_agent receipt: %+v", msg)
	}

	// Complete beta and await both children by agent_names.
	betaClaim, err := store.ClaimIntent(beta.IntentID, "worker:beta")
	if err != nil || betaClaim == nil {
		t.Fatalf("ClaimIntent(beta): claim=%+v err=%v", betaClaim, err)
	}
	if err := store.CompleteRuntimeAgent(
		db.RuntimeActor{AgentID: betaClaim.Agent.ID, Generation: betaClaim.Agent.Generation},
		"done", "beta proof collected", nil,
	); err != nil {
		t.Fatalf("CompleteRuntimeAgent(beta): %v", err)
	}

	batch := callRuntimeToolJSON(t, ctx, ts.AwaitAgentsTool(), map[string]any{
		"agent_names":     []string{"agent://child-alpha", "child-beta"},
		"mode":            "all",
		"timeout_seconds": 5,
	})
	if batch["settled"] != true {
		t.Fatalf("await_agents settled = %v, want true (%+v)", batch["settled"], batch)
	}
	completed := batch["completed"].([]any)
	pending := batch["pending"].([]any)
	if len(completed) != 2 || len(pending) != 0 {
		t.Fatalf("await_agents completed=%v pending=%v, want 2 completed and 0 pending", completed, pending)
	}
}
