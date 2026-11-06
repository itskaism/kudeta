// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func toolKey(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

func TestToolSeedInsertOnlyAndForceReset(t *testing.T) {
	d := openTaskDB(t)
	key := toolKey("tool-seed")
	t.Cleanup(func() { d.Exec(`DELETE FROM tools WHERE key=$1`, key) })

	schema := json.RawMessage(`{"type":"object"}`)
	if err := d.SeedTool(key, "code description", schema, json.RawMessage(`["worker"]`)); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateTool(key, "edited", schema, json.RawMessage(`["planner"]`), false); err != nil {
		t.Fatal(err)
	}
	// A second seed must not overwrite the page's edits.
	if err := d.SeedTool(key, "code description", schema, json.RawMessage(`["worker"]`)); err != nil {
		t.Fatal(err)
	}
	stored, err := d.GetTool(key)
	if err != nil || stored == nil {
		t.Fatal(err)
	}
	if stored.Description != "edited" || stored.Enabled || len(stored.Agents) != 1 || stored.Agents[0] != "planner" {
		t.Fatalf("seed overwrote edits: %+v", stored)
	}

	if err := d.UpsertToolForce(key, "reset description", nil, nil); err != nil {
		t.Fatal(err)
	}
	reset, err := d.GetTool(key)
	if err != nil || reset == nil {
		t.Fatal(err)
	}
	if reset.Description != "reset description" || !reset.Enabled || !reset.System ||
		string(reset.Schema) != "{}" || len(reset.Agents) != 0 {
		t.Fatalf("force reset=%+v", reset)
	}
}

func TestToolAgentBindings(t *testing.T) {
	d := openTaskDB(t)
	key := toolKey("tool-bind")
	t.Cleanup(func() { d.Exec(`DELETE FROM tools WHERE key=$1`, key) })
	if err := d.SeedTool(key, "binding", nil, nil); err != nil {
		t.Fatal(err)
	}

	if err := d.AddAgentToToolBinding("a", []string{key, key}); err != nil {
		t.Fatal(err)
	}
	if err := d.AddAgentToToolBinding("b", []string{key}); err != nil {
		t.Fatal(err)
	}
	stored, _ := d.GetTool(key)
	if len(stored.Agents) != 2 || stored.Agents[0] != "a" || stored.Agents[1] != "b" {
		t.Fatalf("bindings=%v", stored.Agents)
	}

	if err := d.RemoveAgentFromTool("a", key); err != nil {
		t.Fatal(err)
	}
	stored, _ = d.GetTool(key)
	if len(stored.Agents) != 1 || stored.Agents[0] != "b" {
		t.Fatalf("single removal=%v", stored.Agents)
	}
	if err := d.RemoveAgentFromToolBindings("b"); err != nil {
		t.Fatal(err)
	}
	stored, _ = d.GetTool(key)
	if len(stored.Agents) != 0 {
		t.Fatalf("bulk removal=%v", stored.Agents)
	}
	if err := d.AddAgentToToolBinding("ghost", []string{"no-such-tool"}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshToolDefaultsSystemOnly(t *testing.T) {
	d := openTaskDB(t)
	systemKey := toolKey("tool-refresh")
	customKey := toolKey("tool-refresh-custom")
	t.Cleanup(func() { d.Exec(`DELETE FROM tools WHERE key=$1 OR key=$2`, systemKey, customKey) })

	if err := d.SeedTool(systemKey, "old", json.RawMessage(`{"type":"object"}`), json.RawMessage(`["worker"]`)); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateTool(systemKey, "user edited", json.RawMessage(`{"type":"object"}`), json.RawMessage(`["worker"]`), false); err != nil {
		t.Fatal(err)
	}
	if err := d.RefreshToolDefaults(systemKey, "new code", nil); err != nil {
		t.Fatal(err)
	}
	system, _ := d.GetTool(systemKey)
	if system.Description != "new code" || string(system.Schema) != "{}" || system.Enabled || len(system.Agents) != 1 {
		t.Fatalf("system refresh=%+v", system)
	}

	if err := d.CreateCustomTool(&Tool{Key: customKey, Description: "custom", Kind: "script", Agents: []string{"worker"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.RefreshToolDefaults(customKey, "should not apply", nil); err != nil {
		t.Fatal(err)
	}
	custom, _ := d.GetTool(customKey)
	if custom.Description != "custom" {
		t.Fatalf("custom refreshed=%+v", custom)
	}
}

func TestSystemToolProtectionAndEmptyDefaults(t *testing.T) {
	d := openTaskDB(t)
	systemKey := toolKey("tool-protect")
	t.Cleanup(func() { d.Exec(`DELETE FROM tools WHERE key=$1`, systemKey) })
	if err := d.SeedTool(systemKey, "system", nil, nil); err != nil {
		t.Fatal(err)
	}

	if err := d.UpdateCustomTool(&Tool{Key: systemKey, Description: "customized", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if stored, _ := d.GetTool(systemKey); stored.Description != "system" {
		t.Fatalf("system row updated by custom update: %+v", stored)
	}
	if err := d.DeleteCustomTool(systemKey); err != nil {
		t.Fatal(err)
	}
	if stored, _ := d.GetTool(systemKey); stored == nil {
		t.Fatal("system row deleted")
	}

	customKey := toolKey("tool-empty")
	t.Cleanup(func() { d.Exec(`DELETE FROM tools WHERE key=$1`, customKey) })
	if err := d.CreateCustomTool(&Tool{Key: customKey, Kind: "command"}); err != nil {
		t.Fatal(err)
	}
	stored, _ := d.GetTool(customKey)
	if string(stored.Schema) != "{}" || string(stored.Exec) != "{}" || len(stored.Agents) != 0 {
		t.Fatalf("empty defaults=%+v", stored)
	}
}
