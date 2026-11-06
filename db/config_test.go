// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func testName(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

// saveTestProfile stores a profile and registers its deletion.
func saveTestProfile(t *testing.T, d *DB, p *LLMProfile) int64 {
	t.Helper()
	id, err := d.SaveProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
	return id
}

// listHint returns the masked hint from the list projection (the keyed
// projection carries the secret instead).
func listHint(t *testing.T, d *DB, id int64) string {
	t.Helper()
	list, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.ID == id {
			return p.APIKeyHint
		}
	}
	t.Fatalf("profile %d missing from list", id)
	return ""
}

func TestProfileCRUDAndSecretHygiene(t *testing.T) {
	d := openTest(t)
	name := testName("t_profile_crud")

	id := saveTestProfile(t, d, &LLMProfile{
		Name: name, Format: "openai", Model: "m-1", APIKey: "  sk-abcd  ",
		PriceInputPerM: 1.5, PriceOutputPerM: 2.5,
	})

	p, err := d.ProfileByID(id)
	if err != nil || p == nil {
		t.Fatalf("ProfileByID: profile=%v err=%v", p, err)
	}
	if p.APIKey != "sk-abcd" {
		t.Fatalf("stored key = %q, want trimmed %q", p.APIKey, "sk-abcd")
	}
	if p.PriceInputPerM != 1.5 || p.PriceOutputPerM != 2.5 {
		t.Fatalf("prices = %v/%v", p.PriceInputPerM, p.PriceOutputPerM)
	}
	if hint := listHint(t, d, id); hint != "…abcd" {
		t.Fatalf("hint = %q, want %q", hint, "…abcd")
	}

	list, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	var listed *LLMProfile
	for _, candidate := range list {
		if candidate.ID == id {
			listed = candidate
		}
	}
	if listed == nil {
		t.Fatal("profile missing from list")
	}
	if listed.APIKey != "" || listed.APIKeyHint != "…abcd" {
		t.Fatalf("list row exposes key=%q hint=%q", listed.APIKey, listed.APIKeyHint)
	}
	encoded, _ := json.Marshal(listed)
	if strings.Contains(string(encoded), "sk-abcd") || !strings.Contains(string(encoded), "…abcd") {
		t.Fatalf("list JSON = %s", encoded)
	}

	// A blank key on update keeps the stored secret and hint, but other fields
	// and the price columns still change.
	p.APIKey = ""
	p.Model = "m-2"
	p.MaxTokens = 512
	p.PriceInputPerM = 3.25
	if _, err := d.SaveProfile(p); err != nil {
		t.Fatal(err)
	}
	after, err := d.ProfileByID(id)
	if err != nil || after == nil {
		t.Fatalf("reload: %v", err)
	}
	if after.APIKey != "sk-abcd" {
		t.Fatalf("blank-key update changed the secret: %q", after.APIKey)
	}
	if hint := listHint(t, d, id); hint != "…abcd" {
		t.Fatalf("blank-key update changed the hint: %q", hint)
	}
	if after.Model != "m-2" || after.MaxTokens != 512 || after.PriceInputPerM != 3.25 {
		t.Fatalf("blank-key update did not persist: %+v", after)
	}

	// A new key refreshes the hint.
	after.APIKey = "zz-9876"
	if _, err := d.SaveProfile(after); err != nil {
		t.Fatal(err)
	}
	rekeyed, err := d.ProfileByID(id)
	if err != nil || rekeyed == nil {
		t.Fatalf("reload after rekey: %v", err)
	}
	if rekeyed.APIKey != "zz-9876" {
		t.Fatalf("new key = %q", rekeyed.APIKey)
	}
	if hint := listHint(t, d, id); hint != "…9876" {
		t.Fatalf("hint after new key = %q", hint)
	}

	if err := d.DeleteProfile(id); err != nil {
		t.Fatal(err)
	}
	gone, err := d.ProfileByID(id)
	if err != nil || gone != nil {
		t.Fatalf("deleted profile still readable: %v/%v", gone, err)
	}
}

func TestProfileActivationKeepsOneDefault(t *testing.T) {
	d := openTest(t)

	previous, err := d.ActiveProfile()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`UPDATE llm_profiles SET is_default=false WHERE is_default`)
		if previous != nil {
			_ = d.SetActiveProfile(previous.ID)
		}
	})
	first := saveTestProfile(t, d, &LLMProfile{Name: testName("t_active_a"), Format: "openai", Model: "m", APIKey: "k"})
	second := saveTestProfile(t, d, &LLMProfile{Name: testName("t_active_b"), Format: "openai", Model: "m", APIKey: "k"})

	if err := d.SetActiveProfile(first); err != nil {
		t.Fatal(err)
	}
	if active, _ := d.ActiveProfile(); active == nil || active.ID != first {
		t.Fatalf("active after first activation = %+v", active)
	}
	if err := d.SetActiveProfile(second); err != nil {
		t.Fatal(err)
	}
	active, _ := d.ActiveProfile()
	if active == nil || active.ID != second {
		t.Fatalf("active after second activation = %+v", active)
	}
	var defaults int
	if err := d.QueryRow(`SELECT count(*) FROM llm_profiles WHERE is_default`).Scan(&defaults); err != nil {
		t.Fatal(err)
	}
	if defaults != 1 {
		t.Fatalf("default rows = %d, want 1", defaults)
	}

	if err := d.DeleteProfile(second); !errors.Is(err, ErrActiveLLMProfileDelete) {
		t.Fatalf("deleting active profile: %v", err)
	}
	if err := d.SetActiveProfile(-1); !errors.Is(err, ErrLLMProfileNotFound) {
		t.Fatalf("activating missing profile: %v", err)
	}
	if active, _ := d.ActiveProfile(); active == nil || active.ID != second {
		t.Fatalf("failed activation changed the default: %+v", active)
	}
}

func TestPoolProfilesOrderAndEligibility(t *testing.T) {
	d := openTest(t)
	prefix := fmt.Sprintf("t_pool_%d_", time.Now().UnixNano())

	mk := func(suffix, format string, priority int, exclude bool, key string) int64 {
		return saveTestProfile(t, d, &LLMProfile{
			Name: prefix + suffix, Format: format, Model: "m", APIKey: key,
			Priority: priority, PoolExclude: exclude,
		})
	}
	low := mk("low", "openai", 1, false, "k1")
	high := mk("high", "openai", 9, false, "k2")
	excluded := mk("excluded", "openai", 99, true, "k3")
	keyless := mk("keyless", "openai", 50, false, "")
	ollama := mk("ollama", "ollama", 0, false, "")

	seen := func(chain []*LLMProfile) map[int64]int {
		positions := map[int64]int{}
		for i, p := range chain {
			if strings.HasPrefix(p.Name, prefix) {
				positions[p.ID] = i
			}
		}
		return positions
	}
	got := seen(mustPool(t, d))
	if _, ok := got[excluded]; ok {
		t.Fatal("pool_exclude profile entered the chain")
	}
	if _, ok := got[keyless]; ok {
		t.Fatal("keyless non-Ollama profile entered the chain")
	}
	ollamaPos, ok := got[ollama]
	if !ok {
		t.Fatal("keyless Ollama profile missing from the chain")
	}
	if got[high] >= got[low] || got[low] >= ollamaPos {
		t.Fatalf("chain order: high=%d low=%d ollama=%d", got[high], got[low], ollamaPos)
	}

	// The active profile always heads the chain, whatever its priority.
	previous, _ := d.ActiveProfile()
	t.Cleanup(func() {
		_, _ = d.Exec(`UPDATE llm_profiles SET is_default=false WHERE is_default`)
		if previous != nil {
			_ = d.SetActiveProfile(previous.ID)
		}
	})
	if err := d.SetActiveProfile(low); err != nil {
		t.Fatal(err)
	}
	head := mustPool(t, d)
	if len(head) == 0 || head[0].ID != low {
		t.Fatalf("active profile does not head the chain: %+v", head)
	}
}

func mustPool(t *testing.T, d *DB) []*LLMProfile {
	t.Helper()
	chain, err := d.PoolProfiles()
	if err != nil {
		t.Fatal(err)
	}
	return chain
}

func TestAgentLifecycleAndSetterBounds(t *testing.T) {
	d := openTest(t)
	key := fmt.Sprintf("t_agent_%d", time.Now().UnixNano())

	a, err := d.CreateAgent(key, "Custom", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteAgent(key) })
	if a.Builtin || !a.Enabled || a.Role != "assistant" || a.Description != "" {
		t.Fatalf("created agent = %+v", a)
	}
	loaded, err := d.GetAgentByKey(key)
	if err != nil || loaded == nil || loaded.Key != key {
		t.Fatalf("GetAgentByKey: %+v/%v", loaded, err)
	}
	if err := d.UpdateAgentMeta(key, "Renamed", "desc"); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetAgentByKey(key)
	if loaded.Name != "Renamed" || loaded.Description != "desc" {
		t.Fatalf("metadata not updated: %+v", loaded)
	}
	all, _ := d.ListAgents()
	found := false
	for _, candidate := range all {
		if candidate.Key == key {
			found = true
		}
	}
	if !found {
		t.Fatal("custom agent missing from list")
	}

	if err := d.SetAgentMaxTurns(key, -3); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentRunSeconds(key, -9); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentWebSearch(key, true); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentInteractiveShell(key, true); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentWrapupPrompt(key, "wrap up"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentWrapupMaxTurns(key, 4); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentTaskTimeoutWrapup(key, "timeout", 7); err != nil {
		t.Fatal(err)
	}
	if err := d.SetAgentTriggerBehavior(key, "bogus", "bogus", -1); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetAgentByKey(key)
	if loaded.MaxTurns != 0 || loaded.RunSecs != 0 {
		t.Fatalf("negative budgets = %d/%d", loaded.MaxTurns, loaded.RunSecs)
	}
	if !loaded.WebSearch || !loaded.InteractiveShell || loaded.WrapupPrompt != "wrap up" ||
		loaded.WrapupMaxTurns != 4 || loaded.TaskTimeoutWrapupPrompt != "timeout" ||
		loaded.TaskTimeoutWrapupMaxTurns != 7 {
		t.Fatalf("agent switches not stored: %+v", loaded)
	}
	if loaded.TriggerRunMode != "serial" || loaded.TriggerMergeMode != "by_task" || loaded.TriggerMaxParallel != 0 {
		t.Fatalf("trigger fallback = %s/%s/%d", loaded.TriggerRunMode, loaded.TriggerMergeMode, loaded.TriggerMaxParallel)
	}

	profileID := saveTestProfile(t, d, &LLMProfile{Name: testName("t_agent_profile"), Format: "openai", Model: "m", APIKey: "k"})
	if err := d.SetAgentLLMProfile(key, &profileID); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetAgentByKey(key)
	if loaded.LLMProfileID == nil || *loaded.LLMProfileID != profileID {
		t.Fatalf("binding = %+v", loaded.LLMProfileID)
	}
	if err := d.SetAgentLLMProfile(key, nil); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetAgentByKey(key)
	if loaded.LLMProfileID != nil {
		t.Fatalf("binding not cleared: %+v", loaded.LLMProfileID)
	}
	if err := d.SetAgentLLMProfile(key, new(int64(-1))); !errors.Is(err, ErrLLMProfileNotFound) {
		t.Fatalf("missing profile binding: %v", err)
	}
	if err := d.SetAgentLLMProfile("t_unknown_agent", nil); err != nil {
		t.Fatalf("unknown agent must no-op: %v", err)
	}

	if err := d.DeleteAgent(key); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.GetAgentByKey(key); got != nil {
		t.Fatalf("deleted agent still present: %+v", got)
	}
	// Built-ins survive the same call.
	if planner, _ := d.GetAgentByKey("planner"); planner == nil || !planner.Builtin {
		t.Fatal("built-in agent missing")
	}
}

func TestAgentBindingCounts(t *testing.T) {
	d := openTest(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	agent, err := d.CreateAgent("t_counts_"+suffix, "Counter", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteAgent(agent.Key) })
	toolKey := "t_tool_" + suffix
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tools WHERE key=$1`, toolKey) })

	server, err := d.SaveMCP(&MCPServer{Name: "t_counts_" + suffix, Transport: "stdio", Command: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteMCP(server) })
	if err := d.ToggleVisibility(agent.ID, "mcp", server, true); err != nil {
		t.Fatal(err)
	}
	if err := d.ToggleSkillVisibility(agent.ID, "t_skill", true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteSkillVisibility("t_skill") })
	if _, err := d.Exec(`INSERT INTO tools(key, agents) VALUES ($1, $2)`, toolKey, `["`+agent.Key+`"]`); err != nil {
		t.Fatal(err)
	}

	mcp, skill, tools, err := d.AgentBindingCounts()
	if err != nil {
		t.Fatal(err)
	}
	if mcp[agent.ID] != 1 || skill[agent.ID] != 1 || tools[agent.Key] != 1 {
		t.Fatalf("counts mcp=%v skill=%v tools=%v", mcp, skill, tools)
	}
	if mcp, skill, tools, err = d.AgentBindingCounts(); err != nil || mcp == nil || skill == nil || tools == nil {
		t.Fatalf("maps must be non-nil: %v/%v/%v err=%v", mcp, skill, tools, err)
	}
}

func TestMCPPersistenceHealthAndVisibilityCleanup(t *testing.T) {
	d := openTest(t)
	name := testName("t_mcp")

	id, err := d.SaveMCP(&MCPServer{Name: name, Transport: "stdio", Command: "cmd", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteMCP(id) })

	servers, err := d.ListMCP()
	if err != nil {
		t.Fatal(err)
	}
	var stored *MCPServer
	for _, server := range servers {
		if server.ID == id {
			stored = server
		}
	}
	if stored == nil {
		t.Fatal("saved server missing from list")
	}
	if string(stored.Args) != "[]" || string(stored.Env) != "{}" || stored.TimeoutSeconds != 120 {
		t.Fatalf("empty defaults = args=%s env=%s timeout=%d", stored.Args, stored.Env, stored.TimeoutSeconds)
	}

	if err := d.SaveMCPTools(id, []MCPTool{{Name: "b", Description: "second"}, {Name: "a", Description: "first"}}); err != nil {
		t.Fatal(err)
	}
	tools, err := d.MCPToolsDetailed(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[0].Name != "a" || tools[1].Name != "b" {
		t.Fatalf("tools = %+v", tools)
	}
	names, err := d.MCPToolNames(id)
	if err != nil || len(names) != 2 || names[0] != "a" {
		t.Fatalf("names = %v/%v", names, err)
	}

	if err := d.UpdateMCPHealth(id, false, "connect: refused"); err != nil {
		t.Fatal(err)
	}
	stored = nil
	servers, _ = d.ListMCP()
	for _, server := range servers {
		if server.ID == id {
			stored = server
		}
	}
	if stored == nil || stored.LastConnectAt == nil || stored.LastConnectOK == nil || *stored.LastConnectOK ||
		stored.LastConnectErr == nil || *stored.LastConnectErr != "connect: refused" {
		t.Fatalf("health not recorded: %+v", stored)
	}
	if err := d.UpdateMCPHealth(id, true, ""); err != nil {
		t.Fatal(err)
	}

	stored.Enabled = false
	if _, err := d.SaveMCP(stored); err != nil {
		t.Fatal(err)
	}
	servers, _ = d.ListMCP()
	stored = nil
	for _, server := range servers {
		if server.ID == id {
			stored = server
		}
	}
	if stored == nil || stored.Enabled {
		t.Fatalf("enabled=false did not persist: %+v", stored)
	}

	agent, err := d.CreateAgent("t_mcp_vis_"+fmt.Sprintf("%d", time.Now().UnixNano()), "V", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteAgent(agent.Key) })
	if err := d.ToggleVisibility(agent.ID, "mcp", id, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.AgentVisible(agent.ID, "mcp"); len(got) != 1 || got[0] != id {
		t.Fatalf("visible mcp = %v", got)
	}
	if err := d.DeleteMCP(id); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.AgentVisible(agent.ID, "mcp"); len(got) != 0 {
		t.Fatalf("visibility survived MCP delete: %v", got)
	}
}

func TestPromptVersioningAndSeeding(t *testing.T) {
	d := openTest(t)
	agent, err := d.CreateAgent("t_prompt_"+fmt.Sprintf("%d", time.Now().UnixNano()), "Prompted", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteAgent(agent.Key) })

	if vars, err := d.PromptVars(agent.ID); err != nil || vars == nil || len(vars) != 0 {
		t.Fatalf("empty catalog = %v/%v", vars, err)
	}
	if current, err := d.CurrentPrompt(agent.ID); err != nil || current != "" {
		t.Fatalf("initial prompt = %q/%v", current, err)
	}
	if err := d.SeedPromptIfEmpty(agent.ID, "first"); err != nil {
		t.Fatal(err)
	}
	if err := d.SeedPromptIfEmpty(agent.ID, "second"); err != nil {
		t.Fatal(err)
	}
	if current, _ := d.CurrentPrompt(agent.ID); current != "first" {
		t.Fatalf("seed overwrote the existing version: %q", current)
	}
	v2, err := d.SavePrompt(agent.ID, "third", "", "")
	if err != nil || v2 != 2 {
		t.Fatalf("SavePrompt version=%d err=%v", v2, err)
	}
	v3, err := d.ResetPromptToDefault(agent.ID, "restored")
	if err != nil || v3 != 3 {
		t.Fatalf("ResetPromptToDefault version=%d err=%v", v3, err)
	}
	versions, err := d.ListPromptVersions(agent.ID)
	if err != nil || len(versions) != 3 {
		t.Fatalf("versions = %+v/%v", versions, err)
	}
	if versions[0].Version != 3 || versions[0].Template != "restored" || versions[0].Note != "restore to built-in default" {
		t.Fatalf("newest version = %+v", versions[0])
	}
	if versions[1].Note != "" {
		t.Fatalf("blank note stored as %q", versions[1].Note)
	}
}

func TestDeleteProfileContextHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var d DB
	if err := d.DeleteProfileContext(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context cancellation", err)
	}
}

func TestDeleteProfilePromotesLaterChainMember(t *testing.T) {
	d := openTest(t)
	first := saveTestProfile(t, d, &LLMProfile{Name: testName("t_chain_a"), Format: "openai", Model: "a", APIKey: "k"})
	second := saveTestProfile(t, d, &LLMProfile{Name: testName("t_chain_b"), Format: "openai", Model: "b", APIKey: "k"})
	third := saveTestProfile(t, d, &LLMProfile{Name: testName("t_chain_c"), Format: "openai", Model: "c", APIKey: "k"})

	task, err := d.CreateTaskWithOptions("profile delete", "goal", TaskCreateOptions{LLMProfileIDs: []int64{first, second, third}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	if err := d.DeleteProfile(first); err != nil {
		t.Fatal(err)
	}
	loaded, err := d.GetTask(task.ID)
	if err != nil || loaded == nil {
		t.Fatalf("task reload: %v", err)
	}
	if loaded.ActiveLLMProfileID == nil || *loaded.ActiveLLMProfileID != second {
		t.Fatalf("successor = %+v, want %d", loaded.ActiveLLMProfileID, second)
	}
	chain, err := d.TaskLLMProfiles(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 2 || chain[0].ProfileID != second || chain[1].ProfileID != third {
		t.Fatalf("chain after delete = %+v", chain)
	}
}
