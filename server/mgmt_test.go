// SPDX-License-Identifier: AGPL-3.0-or-later
// Round-trip coverage for the PostgreSQL-backed management API over the real mux.

package server

import (
	"context"
	"strconv"
	"testing"
)

// itoaTest renders a database id for URL paths.
func itoaTest(n int64) string {
	return strconv.FormatInt(n, 10)
}

// TestMgmtAPI exercises agent listing, prompt-template validation and preview,
// then an MCP visibility round trip.
func TestMgmtAPI(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("database unavailable (%v) — skipping management API test", err)
	}
	if m.pg == nil {
		t.Skip("postgres unavailable — skipping management API test")
	}
	defer m.Close()
	td := t.TempDir()
	s := New(context.Background(), m, td, td, td)
	h := s.Handler()
	tok, err := authTestToken(s)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	call := muxCaller{t: t, h: h, token: tok}

	t.Run("agentsSeeded", func(t *testing.T) {
		code, out := call.do("GET", "/api/agents", nil)
		if code != 200 {
			t.Fatalf("GET agents: %d", code)
		}
		if ags, _ := out["agents"].([]any); len(ags) < 5 {
			t.Fatalf("want >=5 agents (seeded builtins), got %d", len(ags))
		}
	})

	t.Run("promptTemplateUnknownVar", func(t *testing.T) {
		code, out := call.do("PUT", "/api/agents/planner/prompt", map[string]string{"template": "hi {{.Nope}}"})
		if code != 400 {
			t.Fatalf("bad var should be 400, got %d (%v)", code, out)
		}
	})

	const goodTemplate = "You are the planner. Goal: {{.Goal}}, summary {{.AssetSummary}}"

	t.Run("promptTemplateCatalogVars", func(t *testing.T) {
		code, _ := call.do("PUT", "/api/agents/planner/prompt", map[string]string{"template": goodTemplate})
		if code != 200 {
			t.Fatalf("valid prompt save: %d", code)
		}
	})

	t.Run("promptPreviewSubstitutes", func(t *testing.T) {
		code, out := call.do("POST", "/api/agents/planner/prompt/preview", map[string]any{})
		if code != 200 {
			t.Fatalf("preview: %d", code)
		}
		if rendered, _ := out["rendered"].(string); rendered == "" || rendered == goodTemplate {
			t.Fatalf("preview did not substitute: %q", out["rendered"])
		}
	})

	t.Run("mcpVisibilityRoundTrip", func(t *testing.T) {
		// Drop any row left behind by an earlier run so the name stays unique.
		m.pg.Exec(`DELETE FROM mcp_servers WHERE name = 't-itest'`)
		code, out := call.do("POST", "/api/mcp", map[string]any{"name": "t-itest", "transport": "stdio", "command": "x", "enabled": true})
		if code != 200 {
			t.Fatalf("create mcp: %d", code)
		}
		mid := int64(out["id"].(float64))

		ag, _ := m.pg.GetAgentByKey("planner")
		code, _ = call.do("PUT", "/api/agents/planner/visibility", map[string]any{"mcp": []int64{mid}, "skill": []int64{}})
		if code != 200 {
			t.Fatalf("set visibility: %d", code)
		}
		code, out = call.do("GET", "/api/visibility/mcp/"+itoaTest(mid), nil)
		if code != 200 {
			t.Fatalf("resource visibility: %d", code)
		}
		if agents, _ := out["agents"].([]any); len(agents) != 1 || agents[0].(string) != itoaTest(ag.ID) {
			t.Fatalf("resource-side should list planner, got %v", out["agents"])
		}

		call.do("DELETE", "/api/mcp/"+itoaTest(mid), nil)
		m.pg.Exec(`DELETE FROM agent_prompts WHERE agent_id=$1`, ag.ID)
		m.pg.Exec(`UPDATE agents SET current_prompt_id=NULL WHERE id=$1`, ag.ID)
	})
}
