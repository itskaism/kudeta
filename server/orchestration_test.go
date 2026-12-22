// SPDX-License-Identifier: AGPL-3.0-or-later
// Orchestration tool contracts that need no database: names, schemas, flags and
// early argument validation.

package server

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func TestOrchestrationToolCatalog(t *testing.T) {
	s := &Server{}
	got := s.orchestrationTools()
	want := []string{
		"list_tasks", "list_llm_profiles", "spawn_task", "pause_task",
		"get_task_graph", "list_task_findings", "add_task_hint",
		"get_task_worker_trace", "list_task_worker_traces",
		"search_task_worker_traces", "get_task_node_detail",
		"update_finding_report", "get_finding_traffic", "bind_finding_traffic",
	}
	if len(got) != len(want) {
		t.Fatalf("tool count=%d, want %d", len(got), len(want))
	}
	for i, name := range want {
		if got[i].Name() != name {
			t.Fatalf("tool[%d]=%q, want %q", i, got[i].Name(), name)
		}
	}

	required := map[string][]string{
		"spawn_task":                {"description", "goal"},
		"pause_task":                {"task_id"},
		"get_task_graph":            {"task_id"},
		"list_task_findings":        {"task_id"},
		"add_task_hint":             {"task_id"},
		"get_task_worker_trace":     {"task_id", "intent_id"},
		"list_task_worker_traces":   {"task_id"},
		"search_task_worker_traces": {"task_id", "q"},
		"get_task_node_detail":      {"task_id", "id"},
		"update_finding_report":     {"finding_id", "report"},
	}
	for _, tool := range got {
		schema := tool.InputSchema()
		if schema["type"] != "object" {
			t.Fatalf("%s schema type=%v", tool.Name(), schema["type"])
		}
		props, _ := schema["properties"].(map[string]any)
		keys := required[tool.Name()]
		if len(keys) == 0 {
			continue
		}
		listed, _ := schema["required"].([]any)
		if len(listed) != len(keys) {
			t.Fatalf("%s required=%v, want %v", tool.Name(), listed, keys)
		}
		for i, key := range keys {
			if listed[i] != key {
				t.Fatalf("%s required[%d]=%v, want %q", tool.Name(), i, listed[i], key)
			}
			if _, ok := props[key]; !ok {
				t.Fatalf("%s required %q has no property", tool.Name(), key)
			}
		}
	}
}

// Read tools advertise read-only+concurrent and allow every call; write tools
// do neither by default.
func TestToolBuildersFlags(t *testing.T) {
	run := func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("ok"), nil }
	read := roTool("r", "d", objSchema(nil), run)
	if !read.IsReadOnly(nil) || !read.IsConcurrencySafe(nil) {
		t.Fatal("read tool is not read-only/concurrent")
	}
	write := wrTool("w", "d", objSchema(nil), run)
	if write.IsReadOnly(nil) || write.IsConcurrencySafe(nil) {
		t.Fatal("write tool claims read-only/concurrent")
	}
	for _, tool := range []actool.CoreTool{read, write} {
		if decision := tool.CheckPermissions(context.Background(), nil, permission.Context{}); decision.Behavior != permission.Allow {
			t.Fatalf("%s permission=%q", tool.Name(), decision.Behavior)
		}
	}
	res, err := read.Call(context.Background(), nil, nil)
	if err != nil || res.IsError {
		t.Fatalf("read call: %v %+v", err, res)
	}
}

func TestParseProfileID(t *testing.T) {
	for raw, want := range map[string]int64{
		`5`:     5,
		`"5"`:   5,
		`" 7 "`: 7,
		`0`:     0,
		`"x"`:   0,
		`null`:  0,
		`true`:  0,
		`3.5`:   0,
	} {
		if got := parseProfileID(json.RawMessage(raw)); got != want {
			t.Fatalf("parseProfileID(%s)=%d, want %d", raw, got, want)
		}
	}
	if got := parseProfileID(nil); got != 0 {
		t.Fatalf("parseProfileID(nil)=%d", got)
	}
}

func TestObjSchemaRequiresOnlyWhenAsked(t *testing.T) {
	plain := objSchema(map[string]any{"a": strParam("x")})
	if _, ok := plain["required"]; ok {
		t.Fatal("schema without required gained one")
	}
	strict := objSchema(map[string]any{"a": strParam("x"), "b": strParam("y")}, "a")
	if req, _ := strict["required"].([]any); len(req) != 1 || req[0] != "a" {
		t.Fatalf("required=%v", strict["required"])
	}
}

func TestSpawnTaskEarlyValidation(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{"99": {ID: "99"}}}}
	call := func(payload map[string]any) actool.Result {
		raw, _ := json.Marshal(payload)
		res, err := s.toolSpawnTask().Call(context.Background(), raw, nil)
		if err != nil {
			t.Fatalf("transport error: %v", err)
		}
		return res
	}
	if res := call(map[string]any{"description": "d"}); !res.IsError {
		t.Fatal("missing goal accepted")
	}
	if res := call(map[string]any{"goal": "g", "source_task_ids": []string{"nope"}}); !res.IsError {
		t.Fatal("non-numeric source id accepted")
	}
	if res := call(map[string]any{"goal": "g", "source_task_ids": []string{"9"}}); !res.IsError {
		t.Fatal("missing source task accepted")
	}
	if res := call(map[string]any{"goal": "g", "source_task_ids": []string{"99", "99"}}); !res.IsError {
		t.Fatal("duplicate source id accepted")
	}
}

func TestUpdateFindingReportInvalidID(t *testing.T) {
	s := &Server{}
	raw, _ := json.Marshal(map[string]any{"finding_id": "bad", "report": "x"})
	res, err := s.toolUpdateFindingReport().Call(context.Background(), raw, nil)
	if err != nil || !res.IsError {
		t.Fatalf("expected tool error, err=%v result=%+v", err, res)
	}
}

func TestDeriveTaskStatus(t *testing.T) {
	s := &Server{engine: &Engine{}}
	cases := map[string]struct {
		task *Task
		want string
	}{
		"terminal": {&Task{ID: "t", Status: "done"}, "done"},
		"paused":   {&Task{ID: "p", Paused: true}, "paused"},
		"created":  {&Task{ID: "c"}, "created"},
	}
	for name, c := range cases {
		if got := s.deriveTaskStatus(c.task); got != c.want {
			t.Fatalf("%s status=%q, want %q", name, got, c.want)
		}
	}
	s.engine.paused.Store("e", true)
	if got := s.deriveTaskStatus(&Task{ID: "e"}); got != "paused" {
		t.Fatalf("engine pause status=%q", got)
	}
}

func TestDelegateToTaskRequiresTaskID(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{}}}
	raw, _ := json.Marshal(map[string]any{})
	res, err := s.toolGetTaskGraph().Call(context.Background(), raw, nil)
	if err != nil || !res.IsError {
		t.Fatalf("expected tool error, err=%v result=%+v", err, res)
	}
}

func TestPauseTaskUnknown(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{}}}
	raw, _ := json.Marshal(map[string]any{"task_id": "missing"})
	res, err := s.toolPauseTask().Call(context.Background(), raw, nil)
	if err != nil || !res.IsError {
		t.Fatalf("expected tool error, err=%v result=%+v", err, res)
	}
}

// A catalog refresh must preserve operator bindings and explicit disablement.
func TestToolRefreshPreservesOperatorChoices(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()

	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("manager unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m}
	codeDesc := s.toolSpawnTask().Description()
	// Restore a clean baseline in case an earlier run left a probe binding.
	if row, _ := pg.GetTool("spawn_task"); row != nil {
		_ = pg.UpdateTool("spawn_task", codeDesc, json.RawMessage(`{}`), json.RawMessage(`["auto"]`), true)
	}
	s.seedOrchestrationTools()

	if err := pg.UpdateTool("spawn_task", "page description", json.RawMessage(`{}`), json.RawMessage(`["custom"]`), false); err != nil {
		t.Fatal(err)
	}
	_, _ = pg.Exec(`DELETE FROM settings WHERE key LIKE 'tool_schema_refresh_%'`)
	s.refreshBuiltinToolSchemas()
	row, _ := pg.GetTool("spawn_task")
	if row == nil || row.Enabled {
		t.Fatalf("refresh reenabled an operator-disabled tool: %+v", row)
	}
	if len(row.Agents) != 1 || row.Agents[0] != "custom" {
		t.Fatalf("refresh changed binding: %v", row.Agents)
	}
	if err := pg.UpdateTool("spawn_task", codeDesc, json.RawMessage(`{}`), json.RawMessage(`["auto"]`), true); err != nil {
		t.Fatal(err)
	}

	// goal_met loses only the planner default.
	if err := pg.UpsertToolForce("goal_met", "desc", json.RawMessage(`{}`), json.RawMessage(`["planner","custom"]`)); err != nil {
		t.Fatal(err)
	}
	_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, "goal_met_unbind_default_v1")
	s.unbindGoalMetDefault()
	row, _ = pg.GetTool("goal_met")
	if len(row.Agents) != 1 || row.Agents[0] != "custom" {
		t.Fatalf("goal_met agents=%v", row.Agents)
	}
	_, _ = pg.Exec(`DELETE FROM settings WHERE key LIKE 'tool_schema_refresh_%'`)
}

// End-to-end tool behavior against a real manager: spawn creates and lists a
// task, profile listing stays keyless, and pause reaches the control path.
func TestSpawnListPauseTask(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m, engine: NewEngine(m), ctx: context.Background(), taskAgents: map[string]*taskAgentBundle{}}

	spawn, _ := json.Marshal(map[string]any{"description": "spawned probe", "goal": "probe spawned task lifecycle"})
	res, err := s.toolSpawnTask().Call(context.Background(), spawn, nil)
	if err != nil || res.IsError {
		t.Fatalf("spawn: %v %+v", err, res)
	}
	var id string
	for _, part := range strings.Fields(res.Flatten()) {
		if _, err := strconv.ParseInt(part, 10, 64); err == nil {
			id = part
		}
	}
	if id == "" {
		t.Fatalf("no task id in %q", res.Flatten())
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(id, DeleteTaskOptions{}) })

	task, ok := m.Task(id)
	if !ok || task.Description != "spawned probe" {
		t.Fatalf("task not created: %+v", task)
	}
	// Scope-less agent-spawned tasks must stay paused until an operator pins authorized_scope.
	if !task.lifecycleSnapshot().Paused || !s.engine.IsPaused(id) {
		t.Fatalf("scope-less spawned task should start paused: lifecycle=%v engine=%v",
			task.lifecycleSnapshot().Paused, s.engine.IsPaused(id))
	}
	if !strings.Contains(res.Flatten(), "paused awaiting operator authorized_scope") {
		t.Fatalf("expected scope-pending notice in spawn reply, got %q", res.Flatten())
	}

	// Pinning scope and resuming lets pause_task exercise the live pause path.
	if err := m.pg.SetTaskScope(task.ExpID, "allow probe.example.test", "probe-digest", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.applyTaskControl(task, "resume"); err != nil {
		t.Fatalf("resume after pinning scope: %v", err)
	}

	list, err := s.toolListTasks().Call(context.Background(), nil, nil)
	if err != nil || list.IsError || !strings.Contains(list.Flatten(), id) {
		t.Fatalf("list_tasks: %v %+v", err, list)
	}

	graph, _ := json.Marshal(map[string]any{"task_id": id})
	overview, err := s.toolGetTaskGraph().Call(context.Background(), graph, nil)
	if err != nil || overview.IsError {
		t.Fatalf("get_task_graph: %v %+v", err, overview)
	}
	findings, err := s.toolListTaskFindings().Call(context.Background(), graph, nil)
	if err != nil || findings.IsError {
		t.Fatalf("list_task_findings: %v %+v", err, findings)
	}

	profiles, err := s.toolListLLMProfiles().Call(context.Background(), nil, nil)
	if err != nil || profiles.IsError {
		t.Fatalf("list_llm_profiles: %v %+v", err, profiles)
	}

	pause, _ := json.Marshal(map[string]any{"task_id": id})
	paused, err := s.toolPauseTask().Call(context.Background(), pause, nil)
	if err != nil || paused.IsError {
		t.Fatalf("pause: %v %+v", err, paused)
	}
	if !strings.Contains(paused.Flatten(), id) {
		t.Fatalf("pause result=%q", paused.Flatten())
	}
	if !task.lifecycleSnapshot().Paused {
		t.Fatal("task not marked paused")
	}
}

// Prompt reseeds append and activate a default version when the current body
// differs, set their flag, and are no-ops afterwards.
func TestReseedPromptDefault(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("manager unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m}

	a, err := pg.GetAgentByKey("goals")
	if err != nil || a == nil {
		t.Fatalf("goals agent missing: %v", err)
	}
	tmpl := agent.BuiltinPromptSeeds()["goals"]
	if tmpl == "" {
		t.Fatal("goals template empty")
	}
	const flag = "zreseed_probe_v1"
	_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, flag)
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, flag) })

	if _, err := pg.SavePrompt(a.ID, "custom body", "test", "test"); err != nil {
		t.Fatal(err)
	}
	s.reseedPromptDefault(flag, "goals", "probe")
	if cur, _ := pg.CurrentPrompt(a.ID); cur != tmpl {
		t.Fatalf("prompt not refreshed: %q", cur)
	}
	if v, _, _ := pg.GetSetting(flag); v != "true" {
		t.Fatalf("flag=%q", v)
	}

	versions, err := pg.ListPromptVersions(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := len(versions)
	s.reseedPromptDefault(flag, "goals", "probe")
	after, _ := pg.ListPromptVersions(a.ID)
	if len(after) != before {
		t.Fatalf("guarded reseed appended: %d -> %d", before, len(after))
	}
}

// Trigger-message upgrade rewrites exactly the legacy copy and leaves custom
// copy untouched.
func TestUpgradeReporterTriggerMessage(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("manager unavailable (%v)", err)
	}
	defer m.Close()
	s := &Server{m: m}

	legacy, err := pg.CreateTrigger(&db.AgentTrigger{AgentKey: "reporter", Enabled: true, OnToolCall: true, ToolNames: []string{"report_finding"}, ToolCallMessage: reporterToolCallMessageV1})
	if err != nil {
		t.Fatal(err)
	}
	custom, err := pg.CreateTrigger(&db.AgentTrigger{AgentKey: "reporter", Enabled: true, OnToolCall: true, ToolNames: []string{"report_finding"}, ToolCallMessage: "my custom copy"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM agent_triggers WHERE id IN ($1,$2)`, legacy.ID, custom.ID) })

	const flag = "reporter_trigger_evidence_version_v1"
	_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, flag)
	s.upgradeReporterTriggerMessage()
	triggers, err := pg.ListTriggersFor("reporter")
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range triggers {
		switch tr.ID {
		case legacy.ID:
			if tr.ToolCallMessage != reporterToolCallMessage {
				t.Fatalf("legacy not upgraded: %q", tr.ToolCallMessage)
			}
		case custom.ID:
			if tr.ToolCallMessage != "my custom copy" {
				t.Fatalf("custom overwritten: %q", tr.ToolCallMessage)
			}
		}
	}
}

func TestRefreshBuiltinToolSchemasUpdatesWebFetchAndAddTaskScope(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { _ = pg.Close() })

	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("manager unavailable (%v)", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	s := &Server{m: m}

	// Seed a stale pre-Wave-2 web_fetch row with custom binding and disabled state.
	_, _ = pg.Exec(`DELETE FROM tools WHERE key = 'web_fetch'`)
	if err := pg.SeedTool("web_fetch", "stale web_fetch description", json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}}}`), json.RawMessage(`["custom_agent"]`)); err != nil {
		t.Fatal(err)
	}
	if err := pg.UpdateTool("web_fetch", "stale web_fetch description", json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}}}`), json.RawMessage(`["custom_agent"]`), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM tools WHERE key = 'web_fetch'`)
		_, _ = pg.Exec(`DELETE FROM settings WHERE key = 'tool_schema_refresh_v10_wave5_6_slim'`)
	})

	// Seed stale Wave 4 rows for Wave 5/6 slimmed tools to verify schema refresh.
	staleKeys := []string{"record_fact", "add_intent", "report_finding", "spawn_agent", "traffic_passive_scan"}
	origRows := map[string]*db.Tool{}
	for _, key := range staleKeys {
		origRows[key], _ = pg.GetTool(key)
		if origRows[key] == nil {
			_ = pg.SeedTool(key, "stale "+key, json.RawMessage(`{"type":"object","properties":{"old":{"type":"string"}}}`), json.RawMessage(`["worker"]`))
		}
		agents := json.RawMessage(`["worker"]`)
		if origRows[key] != nil {
			agents, _ = json.Marshal(origRows[key].Agents)
		}
		if err := pg.UpdateTool(key, "stale "+key+" desc", json.RawMessage(`{"type":"object","properties":{"old":{"type":"string"}}}`), agents, true); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, key := range staleKeys {
			if row := origRows[key]; row != nil {
				agentsRaw, _ := json.Marshal(row.Agents)
				_ = pg.UpdateTool(key, row.Description, row.Schema, agentsRaw, row.Enabled)
			} else {
				_, _ = pg.Exec(`DELETE FROM tools WHERE key = $1`, key)
			}
		}
	})

	// Ensure add_task_scope exists with a stale pre-Wave-3 description.
	origScopeRow, _ := pg.GetTool("add_task_scope")
	if origScopeRow == nil {
		if err := pg.SeedTool("add_task_scope", "old scope desc", json.RawMessage(`{}`), json.RawMessage(`["worker"]`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := pg.UpdateTool("add_task_scope", "old scope desc", json.RawMessage(`{}`), json.RawMessage(`["worker","planner"]`), true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if origScopeRow != nil {
			agentsRaw, _ := json.Marshal(origScopeRow.Agents)
			_ = pg.UpdateTool("add_task_scope", origScopeRow.Description, origScopeRow.Schema, agentsRaw, origScopeRow.Enabled)
		} else {
			_, _ = pg.Exec(`DELETE FROM tools WHERE key = 'add_task_scope'`)
		}
	})

	_, _ = pg.Exec(`DELETE FROM settings WHERE key LIKE 'tool_schema_refresh_%'`)
	s.refreshBuiltinToolSchemas()

	if v, _, _ := pg.GetSetting("tool_schema_refresh_v10_wave5_6_slim"); v != "true" {
		t.Fatalf("refresh flag=%q, want true", v)
	}

	spawnRow, err := pg.GetTool("spawn_agent")
	if err != nil || spawnRow == nil {
		t.Fatalf("spawn_agent row missing: %v", err)
	}
	var spawnSchema map[string]any
	if err := json.Unmarshal(spawnRow.Schema, &spawnSchema); err != nil {
		t.Fatalf("unmarshal spawn_agent schema: %v", err)
	}
	if props, _ := spawnSchema["properties"].(map[string]any); props["effort"] == nil {
		t.Fatalf("refreshed spawn_agent schema missing effort property: %s", string(spawnRow.Schema))
	}
	for _, key := range []string{"record_fact", "add_intent", "report_finding", "traffic_passive_scan"} {
		row, err := pg.GetTool(key)
		if err != nil || row == nil {
			t.Fatalf("%s row missing: %v", key, err)
		}
		if strings.HasPrefix(row.Description, "stale ") {
			t.Fatalf("%s description not refreshed: %q", key, row.Description)
		}
		if strings.Contains(string(row.Schema), `"old"`) {
			t.Fatalf("%s schema not refreshed: %s", key, string(row.Schema))
		}
	}

	wfRow, err := pg.GetTool("web_fetch")
	if err != nil || wfRow == nil {
		t.Fatalf("web_fetch row missing: %v", err)
	}
	if wfRow.Enabled {
		t.Fatal("refresh re-enabled disabled web_fetch row")
	}
	if len(wfRow.Agents) != 1 || wfRow.Agents[0] != "custom_agent" {
		t.Fatalf("refresh changed web_fetch bindings: %v", wfRow.Agents)
	}
	if !strings.Contains(wfRow.Description, "Markdown") {
		t.Fatalf("web_fetch description not refreshed: %q", wfRow.Description)
	}
	var wfSchema map[string]any
	if err := json.Unmarshal(wfRow.Schema, &wfSchema); err != nil {
		t.Fatalf("unmarshal web_fetch schema: %v", err)
	}
	props, _ := wfSchema["properties"].(map[string]any)
	for _, field := range []string{"url", "extract", "raw", "start_line", "max_lines", "headers"} {
		if props[field] == nil {
			t.Fatalf("refreshed web_fetch schema missing %q: %s", field, string(wfRow.Schema))
		}
	}

	scopeRow, err := pg.GetTool("add_task_scope")
	if err != nil || scopeRow == nil {
		t.Fatalf("add_task_scope row missing: %v", err)
	}
	if !strings.Contains(scopeRow.Description, "NEVER modifies or expands the operator-pinned authorized execution scope") {
		t.Fatalf("add_task_scope description not refreshed: %q", scopeRow.Description)
	}
}
