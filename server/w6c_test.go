// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmrec"
)

func plannerTodoCounts(pl *agent.Planner) (todosLen, byTaskLen int) {
	v := reflect.ValueOf(pl).Elem()
	return v.FieldByName("todos").Len(), v.FieldByName("todosByTask").Len()
}

func TestDeleteTaskClearsPlannerTodos(t *testing.T) {
	runCase := func(t *testing.T, useHTTP bool) {
		m, s := newTestServer(t)
		if s.engine == nil {
			s.engine = NewEngine(m)
		}
		if s.chatBusy == nil {
			s.chatBusy = map[string]bool{}
		}
		if s.chatCancel == nil {
			s.chatCancel = map[string]context.CancelCauseFunc{}
		}
		m.SetOnTaskDeleted(s.dropTaskAgents)

		// Isolate global agent hooks from prior tests whose Server DB is closed.
		oldRunStore, oldAugment, oldResolve, oldPrompt := agent.OpenRunStore, agent.ToolAugment, agent.ToolResolve, agent.PromptOverride
		agent.OpenRunStore = func(context.Context, agent.RunInfo) (*db.DB, error) { return m.pg, nil }
		agent.ToolAugment, agent.ToolResolve, agent.PromptOverride = nil, nil, nil
		t.Cleanup(func() {
			agent.OpenRunStore, agent.ToolAugment, agent.ToolResolve, agent.PromptOverride = oldRunStore, oldAugment, oldResolve, oldPrompt
		})

		task, err := m.CreateTask("planner todo cleanup", "verify ClearTaskTodos on delete", nil, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		taskNum, _ := strconv.ParseInt(task.ID, 10, 64)

		// Pre-populate persisted planner todos so one Planner.Plan call hydrates
		// pl.todos[expID] and records pl.todosByTask[taskID] = expID.
		if err := task.Store.SavePlannerTodos([]db.PlannerTodo{
			{Content: "enumerate auth endpoints", Status: "pending"},
		}); err != nil {
			t.Fatal(err)
		}

		fakeProv := retestProvider{complete: func(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			return llm.Message{
				Role:    llm.RoleAssistant,
				Content: []llm.ContentBlock{llm.TextBlock("planned")},
			}, "end_turn", llm.Usage{}, nil
		}}
		pl := agent.NewPlanner(fakeProv, "test-model", m.dir, nil, 10000, 1)
		pl.SetNonStreaming(func() bool { return true })
		s.taskAgentMu.Lock()
		if s.taskAgents == nil {
			s.taskAgents = map[string]*taskAgentBundle{}
		}
		s.taskAgents[task.ID] = &taskAgentBundle{pl: pl}
		s.taskAgentMu.Unlock()

		_, _, err = pl.Plan(t.Context(), taskNum, m.Assets(), task.Store, task.Goal, nil, nil)
		if err != nil {
			t.Fatalf("Planner.Plan: %v", err)
		}
		todosBefore, mapBefore := plannerTodoCounts(pl)
		if todosBefore == 0 || mapBefore == 0 {
			t.Fatalf("expected hydrated planner todos before delete, got todos=%d byTask=%d", todosBefore, mapBefore)
		}

		if useHTTP {
			req := httptest.NewRequest(http.MethodDelete, "/api/tasks/"+task.ID, strings.NewReader(`{}`))
			req.SetPathValue("id", task.ID)
			rec := httptest.NewRecorder()
			s.pgDeleteTask(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("pgDeleteTask status=%d body=%s", rec.Code, rec.Body.String())
			}
		} else {
			if _, err := m.DeleteTask(task.ID, DeleteTaskOptions{}); err != nil {
				t.Fatalf("Manager.DeleteTask: %v", err)
			}
		}

		s.taskAgentMu.Lock()
		_, stillCached := s.taskAgents[task.ID]
		s.taskAgentMu.Unlock()
		if stillCached {
			t.Fatalf("taskAgents still retains deleted task %s", task.ID)
		}
		todosAfter, mapAfter := plannerTodoCounts(pl)
		if todosAfter != 0 || mapAfter != 0 {
			t.Fatalf("ClearTaskTodos did not evict planner cache on delete: todos=%d byTask=%d", todosAfter, mapAfter)
		}
	}

	t.Run("pgDeleteTask", func(t *testing.T) { runCase(t, true) })
	t.Run("ManagerDeleteTask", func(t *testing.T) { runCase(t, false) })
}

func TestWorkerAttributionFlowsThroughTaskLLMAndPreservesJudge(t *testing.T) {
	m, s := newTestServer(t)
	if err := m.pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}

	task, err := m.CreateTask("worker usage attribution", "verify per-worker llm_usage", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, task.ID)
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
	})

	inner := retestProvider{complete: func(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("ok")},
		}, "end_turn", llm.Usage{InputTokens: 40, OutputTokens: 10}, nil
	}}
	recorded := llmrec.Wrap(inner, m.pg, "attr-test-model", "attr-test-profile", "", "", func() bool { return false })

	s.cfgMu.Lock()
	s.llmProv = recorded
	s.llmOn = true
	s.llmCfg = agent.Config{Model: "attr-test-model"}
	s.cfgMu.Unlock()

	workerRT := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "worker"}
	plannerRT := &taskLLMRuntime{s: s, taskID: task.ID, agentKey: "planner"}

	// 1. Named worker attributed via withWorkerAttribution (mirrors Engine.runIntent).
	ctxW67 := transcript.WithSessionID(withWorkerAttribution(t.Context(), "Worker-67"), fmt.Sprintf("exp%d-worker-i67", task.ExpID))
	if _, _, _, err := workerRT.Complete(ctxW67, llm.CompletionRequest{}); err != nil {
		t.Fatalf("worker-67 complete: %v", err)
	}

	// 2. Named child worker attributed via withWorkerAttribution.
	ctxChild := transcript.WithSessionID(withWorkerAttribution(t.Context(), "sqli-probe"), fmt.Sprintf("exp%d-worker-i68", task.ExpID))
	if _, _, _, err := workerRT.Complete(ctxChild, llm.CompletionRequest{}); err != nil {
		t.Fatalf("child complete: %v", err)
	}

	// 3. Fallback attribution via RunInfo.IntentID when caller skips withWorkerAttribution.
	ctxFallback := transcript.WithSessionID(agent.WithRunInfo(t.Context(), agent.RunInfo{IntentID: 99}), fmt.Sprintf("exp%d-worker-i99", task.ExpID))
	if _, _, _, err := workerRT.Complete(ctxFallback, llm.CompletionRequest{}); err != nil {
		t.Fatalf("fallback worker complete: %v", err)
	}

	// 4. Planner call keeps role "planner".
	ctxPlanner := transcript.WithSessionID(t.Context(), fmt.Sprintf("exp%d-planner", task.ExpID))
	if _, _, _, err := plannerRT.Complete(ctxPlanner, llm.CompletionRequest{}); err != nil {
		t.Fatalf("planner complete: %v", err)
	}

	// 5. Judge call keeps exact worker='judge' even when launched under a worker context.
	ctxJudge := llmrec.WithWorker(llmrec.WithTaskID(ctxW67, task.ID), judgeWorkerLane)
	if _, _, _, err := recorded.Complete(ctxJudge, llm.CompletionRequest{}); err != nil {
		t.Fatalf("judge complete: %v", err)
	}

	byWorker, err := m.pg.UsageByWorker(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotWorkers := map[string]int{}
	for _, item := range byWorker {
		gotWorkers[item.Worker] = item.Calls
	}
	for _, want := range []string{"worker:Worker-67", "worker:sqli-probe", "worker:Worker-99", "planner", "judge"} {
		if gotWorkers[want] != 1 {
			t.Fatalf("UsageByWorker[%q]=%d, want 1 (all=%v)", want, gotWorkers[want], gotWorkers)
		}
	}

	byRole, err := m.pg.UsageByRole(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotRoles := map[string]int{}
	for _, item := range byRole {
		gotRoles[item.Role] = item.Calls
	}
	if gotRoles["worker"] != 3 || gotRoles["planner"] != 1 || gotRoles["judge"] != 1 {
		t.Fatalf("UsageByRole=%v, want worker=3 planner=1 judge=1", gotRoles)
	}
}

func TestCatalogSeedDigestFastPathAndReseedOnMismatch(t *testing.T) {
	m, s := newTestServer(t)

	digest := s.catalogSeedDigest()
	if len(digest) != 64 || digest != s.catalogSeedDigest() {
		t.Fatalf("catalogSeedDigest invalid or non-deterministic: %q", digest)
	}

	// Reset digest to force an initial full seed pass.
	if _, err := m.pg.Exec(`DELETE FROM settings WHERE key=$1`, catalogSeedDigestSettingKey); err != nil {
		t.Fatal(err)
	}
	if seeded := s.seedCatalog(nil); !seeded {
		t.Fatal("expected initial seedCatalog to run full seed")
	}
	stored, ok, err := m.pg.GetSetting(catalogSeedDigestSettingKey)
	if err != nil || !ok || stored != digest {
		t.Fatalf("stored catalog_seed_digest=%q ok=%v err=%v, want %q", stored, ok, err, digest)
	}

	// Delete one seeded tool row while keeping catalog_seed_digest unchanged:
	// fast path must skip redundant SeedTool round-trips and return false.
	const probeTool = "list_llm_profiles"
	if _, err := m.pg.Exec(`DELETE FROM tools WHERE key=$1`, probeTool); err != nil {
		t.Fatal(err)
	}
	// Also clear one explicit one-time migration flag to prove explicit
	// migrations still run even when the catalog fast path skips SeedTool.
	const migFlag = "planner_list_assets_v1"
	if _, err := m.pg.Exec(`DELETE FROM settings WHERE key=$1`, migFlag); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Always restore probeTool even if the test exits early.
		_, _ = m.pg.Exec(`DELETE FROM settings WHERE key=$1`, catalogSeedDigestSettingKey)
		s.seedCatalog(nil)
	})

	if seeded := s.seedCatalog(nil); seeded {
		t.Fatal("expected matching catalog_seed_digest to hit fast path and skip seeding")
	}
	rowAfterFast, err := m.pg.GetTool(probeTool)
	if err != nil {
		t.Fatal(err)
	}
	if rowAfterFast != nil {
		t.Fatalf("fast path unexpectedly re-inserted %s", probeTool)
	}
	if v, _, _ := m.pg.GetSetting(migFlag); v != "true" {
		t.Fatalf("explicit migration flag %s=%q did not run on fast path, want true", migFlag, v)
	}

	// Changing the stored digest must trigger an immediate full re-seed.
	if err := m.pg.SetSetting(catalogSeedDigestSettingKey, "stale-digest"); err != nil {
		t.Fatal(err)
	}
	if seeded := s.seedCatalog(nil); !seeded {
		t.Fatal("expected digest mismatch to trigger full re-seed")
	}
	rowAfterReseed, err := m.pg.GetTool(probeTool)
	if err != nil || rowAfterReseed == nil {
		t.Fatalf("re-seed did not restore %s: err=%v", probeTool, err)
	}
	storedAfter, _, _ := m.pg.GetSetting(catalogSeedDigestSettingKey)
	if storedAfter != digest {
		t.Fatalf("stored digest after re-seed=%q, want %q", storedAfter, digest)
	}
}

func TestPostRetestReporterRefreshTriggersOnceAndAvoidsLoops(t *testing.T) {
	s, _ := newRetestServer(t)
	s.triggerQ = map[string][]triggeredRun{}
	s.triggerActive = map[string]int{}
	s.triggerCfg = map[string]triggerBehavior{}

	// Ensure reporter agent and trigger are seeded and enabled.
	if _, err := s.m.pg.Exec(`DELETE FROM settings WHERE key='reporter_agent_seed_v1'`); err != nil {
		t.Fatal(err)
	}
	s.seedReporterAgent()
	reporter, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil || reporter == nil {
		t.Fatalf("reporter agent missing: %v", err)
	}
	if !reporter.Enabled {
		if _, err := s.m.pg.Exec(`UPDATE agents SET enabled=true WHERE key='reporter'`); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`UPDATE agents SET enabled=true WHERE key='reporter'`)
	})

	task, err := s.m.pg.CreateTask("post-retest reporter", "verify refresh", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(task.ID) })

	// Create a finding backed by an exploration node (matching production report_finding).
	oldAuto := s.m.pg.GetBool(settingFindingRetestAuto, true)
	_ = s.m.pg.SetBool(settingFindingRetestAuto, false)
	t.Cleanup(func() { _ = s.m.pg.SetBool(settingFindingRetestAuto, oldAuto) })

	recorded, err := s.evidenceStore().Record(t.Context(), db.RecordFindingInput{
		TaskID:        task.ID,
		ExplorationID: task.ExplorationID,
		Worker:        "Worker-1",
		VulnClass:     "xss",
		Name:          "Reflected XSS",
		Severity:      "high",
		Summary:       "Reflected script tag",
		Evidence:      "GET /q=<svg/onload=1>",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE agent_key='reporter' AND title LIKE $1`,
			fmt.Sprintf("Post-retest report · finding#%d%%", recorded.FindingID))
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id IN (SELECT conversation_id FROM finding_retests WHERE finding_id=$1)`, recorded.FindingID)
		_, _ = s.m.pg.DeleteFinding(recorded.FindingID)
	})

	var (
		mu          sync.Mutex
		prompts     []string
		promptCount atomic.Int32
	)
	doneCh := make(chan struct{}, 2)
	setRetestProvider(s, retestProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		raw, _ := json.Marshal(req.Messages)
		mu.Lock()
		prompts = append(prompts, string(raw))
		mu.Unlock()
		promptCount.Add(1)
		select {
		case doneCh <- struct{}{}:
		default:
		}
		return llm.Message{
			Role:    llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("report refreshed")},
		}, "end_turn", llm.Usage{}, nil
	}})

	// 1. Failed retest must NOT trigger reporter refresh.
	failedRetest, _, _, err := s.m.pg.CreateFindingRetest(t.Context(), recorded.FindingID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, retestReporterRefreshKey(failedRetest.ID)) })
	if _, err := s.m.pg.StartFindingRetest(t.Context(), failedRetest.ID); err != nil {
		t.Fatal(err)
	}
	s.finishRetest(failedRetest.ID, "failed", "network failure")
	if promptCount.Load() != 0 {
		t.Fatalf("failed retest triggered reporter (%d calls)", promptCount.Load())
	}

	// 2. Completed terminal verdict ("inconclusive") triggers reporter ONCE.
	okRetest, okConv, _, err := s.m.pg.CreateFindingRetest(t.Context(), recorded.FindingID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, retestReporterRefreshKey(okRetest.ID)) })
	if _, err := s.m.pg.StartFindingRetest(t.Context(), okRetest.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.RecordFindingRetestResult(t.Context(), okConv.ID, db.FindingRetestResult{
		Verdict:  "inconclusive",
		Summary:  "session token expired during retest",
		Evidence: "target returned 401 before payload reached handler",
	}); err != nil {
		t.Fatal(err)
	}
	s.finishRetest(okRetest.ID, "completed", "")

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("post-retest reporter run did not execute")
	}
	waitRetestIdle(t, s)

	// Re-invoking refresh for the same retest must be a no-op (loop prevention).
	if triggered := s.maybeRefreshReporterAfterRetest(okRetest.ID); triggered {
		t.Fatal("duplicate post-retest refresh triggered for already-handled retest")
	}
	if promptCount.Load() != 1 {
		t.Fatalf("reporter calls=%d, want 1", promptCount.Load())
	}
	mu.Lock()
	gotPrompt := prompts[0]
	mu.Unlock()
	if !strings.Contains(gotPrompt, fmt.Sprintf("retest #%d", okRetest.ID)) ||
		!strings.Contains(gotPrompt, fmt.Sprintf("finding_id=%d", recorded.FindingID)) ||
		!strings.Contains(gotPrompt, fmt.Sprintf("finding_node_id=%d", recorded.NodeID)) ||
		!strings.Contains(gotPrompt, "inconclusive") {
		t.Fatalf("reporter refresh prompt missing expected context: %s", gotPrompt)
	}

	// 3. Disabled reporter agent must not trigger on a subsequent completed retest.
	if _, err := s.m.pg.Exec(`UPDATE agents SET enabled=false WHERE key='reporter'`); err != nil {
		t.Fatal(err)
	}
	disabledRetest, disabledConv, _, err := s.m.pg.CreateFindingRetest(t.Context(), recorded.FindingID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, retestReporterRefreshKey(disabledRetest.ID)) })
	if _, err := s.m.pg.StartFindingRetest(t.Context(), disabledRetest.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.RecordFindingRetestResult(t.Context(), disabledConv.ID, db.FindingRetestResult{
		Verdict:  "inconclusive",
		Summary:  "still blocked",
		Evidence: "401",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.FinishFindingRetest(disabledRetest.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if triggered := s.maybeRefreshReporterAfterRetest(disabledRetest.ID); triggered {
		t.Fatal("disabled reporter unexpectedly triggered post-retest refresh")
	}
}
