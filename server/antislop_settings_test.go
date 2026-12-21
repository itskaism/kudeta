// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/sidequestion"
)

func TestAntiSlopSettingAndSkillVisibility(t *testing.T) {
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN unset")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = pg.Close() })

	prevAgent := agent.AntiSlopEnabled
	prevSide := sidequestion.AntiSlopEnabled
	t.Cleanup(func() {
		agent.AntiSlopEnabled = prevAgent
		sidequestion.AntiSlopEnabled = prevSide
		_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, settingAntiSlopResponses)
	})

	_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, settingAntiSlopResponses)

	mgr := &Manager{pg: pg}
	s := &Server{m: mgr}
	agent.AntiSlopEnabled = mgr.AntiSlopResponsesEnabled
	sidequestion.AntiSlopEnabled = mgr.AntiSlopResponsesEnabled

	// 1. Default GET /api/settings reports antislop_responses=true.
	rec := httptest.NewRecorder()
	s.getSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode GET /api/settings: %v", err)
	}
	if on, ok := payload["antislop_responses"].(bool); !ok || !on {
		t.Fatalf("expected default antislop_responses=true, got %#v", payload["antislop_responses"])
	}
	if !agent.AntiSlopEnabled() || !sidequestion.AntiSlopEnabled() {
		t.Fatal("expected agent and sidequestion hooks enabled by default")
	}

	// 2. PUT /api/settings disables it immediately for later runs.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"antislop_responses":false}`)))
	if rec.Code != 200 {
		t.Fatalf("PUT disable status=%d body=%s", rec.Code, rec.Body.String())
	}
	if agent.AntiSlopEnabled() || sidequestion.AntiSlopEnabled() {
		t.Fatal("expected hooks disabled after PUT false")
	}

	// 3. PUT /api/settings re-enables it cleanly.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewBufferString(`{"antislop_responses":true}`)))
	if rec.Code != 200 {
		t.Fatalf("PUT enable status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !agent.AntiSlopEnabled() || !sidequestion.AntiSlopEnabled() {
		t.Fatal("expected hooks re-enabled after PUT true")
	}

	// 4. Built-in agents do not bind the antislop skill by default (the runtime
	// antislop_responses contract already applies without duplicating skill text).
	if err := pg.SeedBuiltinSkillVisibility(); err != nil {
		t.Fatalf("SeedBuiltinSkillVisibility: %v", err)
	}
	for _, key := range []string{"mainagent", "planner", "worker", "auto", "pentest"} {
		a, err := pg.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("lookup built-in agent %s: %v", key, err)
		}
		skills, err := pg.AgentSkillNames(a.ID)
		if err != nil {
			t.Fatalf("AgentSkillNames(%s): %v", key, err)
		}
		if slices.Contains(skills, "antislop") {
			t.Errorf("built-in agent %s should not bind antislop skill by default: %v", key, skills)
		}
	}

	// 5. Newly created custom agents do not auto-bind the antislop skill either,
	// though operators can still toggle it on explicitly.
	const customKey = "antislop_custom_test_agent"
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM agents WHERE key=$1`, customKey) })
	_, _ = pg.Exec(`DELETE FROM agents WHERE key=$1`, customKey)

	rec = httptest.NewRecorder()
	s.pgCreateAgent(rec, httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(`{"key":"`+customKey+`","name":"Custom Test"}`)))
	if rec.Code != 200 {
		t.Fatalf("POST /api/agents status=%d body=%s", rec.Code, rec.Body.String())
	}
	custom, err := pg.GetAgentByKey(customKey)
	if err != nil || custom == nil {
		t.Fatalf("lookup custom agent: %v", err)
	}
	customSkills, err := pg.AgentSkillNames(custom.ID)
	if err != nil {
		t.Fatalf("AgentSkillNames(custom): %v", err)
	}
	if slices.Contains(customSkills, "antislop") {
		t.Errorf("new custom agent should not auto-bind antislop skill: %v", customSkills)
	}
}
