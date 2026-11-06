// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestTaskCredentialSchemaUpgradePreservesOperatorConfig(t *testing.T) {
	_, s := newTestServer(t)
	pg := s.m.pg
	const key = "list_task_credentials"
	const bindingFlag = "task_credential_bindings_v1"
	if err := pg.SeedTool(key, "fixture", json.RawMessage(`{"type":"object","properties":{}}`), json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}
	before, err := pg.GetTool(key)
	if err != nil || before == nil {
		t.Fatal("credential fixture unavailable", err)
	}
	flagBefore, _, _ := pg.GetSetting(bindingFlag)
	t.Cleanup(func() {
		bindings, _ := json.Marshal(before.Agents)
		if err := pg.UpdateTool(key, before.Description, before.Schema, bindings, before.Enabled); err != nil {
			t.Error(err)
		}
		if err := pg.SetSetting(bindingFlag, flagBefore); err != nil {
			t.Error(err)
		}
	})
	if err := pg.SetBool(bindingFlag, true); err != nil {
		t.Fatal(err)
	}
	legacy := json.RawMessage(`{"type":"object","properties":{},"required":[""],"additionalProperties":false}`)
	if err := pg.UpdateTool(key, "operator description", legacy, json.RawMessage(`["custom-role"]`), false); err != nil {
		t.Fatal(err)
	}
	s.seedTaskCredentialBindings()
	migrated, err := pg.GetTool(key)
	if err != nil || migrated == nil {
		t.Fatal(err)
	}
	if migrated.Enabled || migrated.Description != "operator description" || len(migrated.Agents) != 1 || migrated.Agents[0] != "custom-role" {
		t.Fatal("schema repair changed operator policy")
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(migrated.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if _, exists := schema["required"]; exists || string(schema["additionalProperties"]) != "false" {
		t.Fatalf("legacy schema not repaired narrowly: %s", migrated.Schema)
	}
	for _, custom := range []json.RawMessage{
		json.RawMessage(`{"type":"object","properties":{"marker":{"type":"string"}},"required":["marker"]}`),
		json.RawMessage(`{"type":"object","properties":{"":{"type":"string"}},"required":[""]}`),
	} {
		if err := pg.UpdateTool(key, "operator description", custom, json.RawMessage(`["custom-role"]`), false); err != nil {
			t.Fatal(err)
		}
		s.seedTaskCredentialBindings()
		unchanged, err := pg.GetTool(key)
		if err != nil || unchanged == nil {
			t.Fatal(err)
		}
		var want, got any
		if err := json.Unmarshal(custom, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(unchanged.Schema, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(want, got) || unchanged.Enabled || unchanged.Description != "operator description" || len(unchanged.Agents) != 1 || unchanged.Agents[0] != "custom-role" {
			t.Fatal("schema repair overwrote a customized tool")
		}
	}
}
