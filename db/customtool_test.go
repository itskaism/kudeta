// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"encoding/json"
	"testing"
)

// TestCustomToolCRUD covers user-defined tool create/get/list/update/delete.
func TestCustomToolCRUD(t *testing.T) {
	d := openTaskDB(t)
	key := "ct_test_tool"
	_ = d.DeleteCustomTool(key)

	tool := &Tool{
		Key:         key,
		Description: "test tool",
		Schema:      json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`),
		Agents:      []string{"worker"},
		Enabled:     true,
		Kind:        "script",
		Exec:        json.RawMessage(`{"code":"print(1)"}`),
		Deferred:    true,
	}
	if err := d.CreateCustomTool(tool); err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _ = d.DeleteCustomTool(key) })

	stored, err := d.GetTool(key)
	if err != nil || stored == nil {
		t.Fatalf("get after create: %v nil=%v", err, stored == nil)
	}
	if stored.System || stored.Kind != "script" || !stored.Deferred || len(stored.Agents) != 1 {
		t.Fatalf("stored row=%+v", stored)
	}

	customs, err := d.ListCustomTools()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, custom := range customs {
		if custom.Key == key {
			found = true
			if custom.System {
				t.Fatal("custom tool marked system")
			}
		}
	}
	if !found {
		t.Fatal("created tool absent from custom list")
	}

	tool.Kind = "command"
	tool.Exec = json.RawMessage(`{"command":"echo hi"}`)
	tool.Enabled = false
	tool.Agents = []string{"worker", "planner"}
	tool.Deferred = false
	if err := d.UpdateCustomTool(tool); err != nil {
		t.Fatalf("update: %v", err)
	}
	updated, _ := d.GetTool(key)
	if updated.Kind != "command" || updated.Enabled || updated.Deferred || len(updated.Agents) != 2 {
		t.Fatalf("update not applied: %+v", updated)
	}

	if err := d.DeleteCustomTool(key); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if gone, _ := d.GetTool(key); gone != nil {
		t.Fatal("tool still present after delete")
	}
}
