// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestWave5CHotIndexesPresent(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureLLMRecordsTable(); err != nil {
		t.Fatal(err)
	}

	expected := []string{
		"idx_act_result_usage",
		"idx_act_kind_created",
		"idx_act_node_id_fk",
		"idx_findings_node_id_fk",
		"idx_llm_usage_ts",
		"idx_llm_usage_worker_ts",
		"idx_llm_records_task",
		"idx_expnodes_exp_kind_id",
		"idx_expnodes_exp_kind_state",
		"idx_runtime_messages_unread",
		"idx_execution_jobs_ws_running",
		"idx_execution_jobs_running",
		"idx_operator_questions_decided",
	}
	for _, name := range expected {
		var indexDef string
		err := d.QueryRow(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = $1`, name).Scan(&indexDef)
		if err != nil {
			t.Errorf("missing expected index %q: %v", name, err)
			continue
		}
		if name == "idx_act_result_usage" && indexDef == "" {
			t.Errorf("empty indexdef for %s", name)
		}
	}
}

func TestCountIntentsAndGoalsAndListBlockedIntents(t *testing.T) {
	pg, es := openExploration(t, "w5c-counts", "verify lightweight count queries")

	if _, err := es.AddNode(KindGoal, map[string]any{"text": "g1"}, 0, "open", "system", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddNode(KindGoal, map[string]any{"text": "g2"}, 0, "met", "system", nil); err != nil {
		t.Fatal(err)
	}
	iRun, err := es.AddIntent(map[string]any{"summary": "running"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetIntentState(iRun, "running"); err != nil {
		t.Fatal(err)
	}
	iBlock1, err := es.AddIntent(map[string]any{"summary": "blocked-1"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetIntentBlockedReason(iBlock1, "network_unavailable"); err != nil {
		t.Fatal(err)
	}
	iBlock2, err := es.AddIntent(map[string]any{"summary": "blocked-2"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetIntentBlockedReason(iBlock2, "llm_quota"); err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddIntent(map[string]any{"summary": "open"}, 1, nil, "planner"); err != nil {
		t.Fatal(err)
	}

	counts, err := pg.CountIntentsAndGoals(es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if counts.RunningIntents != 1 || counts.GoalsTotal != 2 || counts.GoalsMet != 1 {
		t.Fatalf("counts=%+v, want running=1 goals=2 met=1", counts)
	}

	blocked, err := pg.ListBlockedIntents(es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(blocked) != 2 {
		t.Fatalf("blocked=%d, want 2", len(blocked))
	}
	ids := []int64{blocked[0].ID, blocked[1].ID}
	if !slices.Contains(ids, iBlock1) || !slices.Contains(ids, iBlock2) {
		t.Fatalf("blocked ids=%v, want %d and %d", ids, iBlock1, iBlock2)
	}
}

func TestBuiltinAgentDefaultsSkillVisibilityInteractiveShellMaxTurns(t *testing.T) {
	d := openTest(t)

	// Non-worker roles have interactive_shell disabled; worker and pentest keep it enabled.
	for _, key := range []string{"goals", "planner", "mainagent", "auto"} {
		a, err := d.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("agent %s lookup: %v", key, err)
		}
		if a.InteractiveShell {
			t.Errorf("agent %s should default interactive_shell=false", key)
		}
	}
	for _, key := range []string{"worker", "pentest"} {
		a, err := d.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("agent %s lookup: %v", key, err)
		}
		if !a.InteractiveShell {
			t.Errorf("agent %s should default interactive_shell=true", key)
		}
	}

	// Default max_turns seeded for built-in roles.
	for key, want := range map[string]int{
		"planner":   8,
		"worker":    25,
		"mainagent": 12,
		"auto":      15,
		"pentest":   50,
	} {
		a, err := d.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("agent %s lookup: %v", key, err)
		}
		if a.MaxTurns != want {
			t.Errorf("agent %s max_turns=%d, want %d", key, a.MaxTurns, want)
		}
	}

	// Skill visibility: antislop removed from defaults; web-browser absent from goals.
	goals, _ := d.GetAgentByKey("goals")
	goalsSkills, err := d.AgentSkillNames(goals.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(goalsSkills, "antislop") || slices.Contains(goalsSkills, "web-browser") {
		t.Fatalf("goals skills=%v should not include antislop or web-browser", goalsSkills)
	}
	worker, _ := d.GetAgentByKey("worker")
	workerSkills, err := d.AgentSkillNames(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(workerSkills, "antislop") {
		t.Fatalf("worker skills=%v should not include antislop", workerSkills)
	}
	if !slices.Contains(workerSkills, "web-browser") || !slices.Contains(workerSkills, "api-recon") {
		t.Fatalf("worker skills=%v missing expected defaults", workerSkills)
	}
}

func TestInsertToolUsageBatch(t *testing.T) {
	d := openTest(t)
	const key = "w5c_batch_tool_test"
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tool_usage WHERE tool_key=$1`, key) })

	rows := []*ToolUsage{
		{ToolKey: key, AgentKey: "worker", TaskID: 1, SessionID: "s1"},
		{ToolKey: key, AgentKey: "planner", TaskID: 2, SessionID: "s2"},
		{ToolKey: key, AgentKey: "worker", SessionID: "s3"},
	}
	if err := d.InsertToolUsageBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM tool_usage WHERE tool_key=$1`, key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("inserted count=%d, want 3", count)
	}
}

func TestRewrittenQueriesCanUsePGIndexes(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureLLMRecordsTable(); err != nil {
		t.Fatal(err)
	}

	explain := func(query string, args ...any) string {
		t.Helper()
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`SET LOCAL enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(`EXPLAIN `+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", query, err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}

	planAssets := explain(`SELECT id FROM assets WHERE task_ids @> ARRAY[$1]::bigint[]`, int64(42))
	if !strings.Contains(planAssets, "idx_av2_task_ids") {
		t.Errorf("assets task_ids containment query did not plan idx_av2_task_ids:\n%s", planAssets)
	}

	planUsage := explain(`SELECT model, COUNT(*) FROM llm_usage WHERE task_id = $1 GROUP BY model`, "42")
	if !strings.Contains(planUsage, "idx_llm_usage_task") && !strings.Contains(planUsage, "idx_llm_usage_model") {
		t.Errorf("llm_usage task_id query did not plan task/model index:\n%s", planUsage)
	}

	planRecords := explain(`SELECT id FROM llm_records WHERE task_id = $1 ORDER BY ts DESC`, "42")
	if !strings.Contains(planRecords, "idx_llm_records_task") {
		t.Errorf("llm_records task_id query did not plan idx_llm_records_task:\n%s", planRecords)
	}
}
