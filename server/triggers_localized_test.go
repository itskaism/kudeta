// SPDX-License-Identifier: AGPL-3.0-or-later
// Trigger validation messages stay Korean and cover every accepted condition.

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTriggerMessagesAreKorean(t *testing.T) {
	for name, msg := range map[string]string{
		"no_condition":   errTriggerNoCondition,
		"tool_set_empty": errTriggerToolSetEmpty,
		"custom_only":    errTriggerCustomOnly,
	} {
		assertKoreanError(t, name, msg)
	}
}

func TestValidateTriggerRules(t *testing.T) {
	if got := validateTrigger(&triggerReq{}); got != errTriggerNoCondition {
		t.Fatalf("empty trigger = %q, want %q", got, errTriggerNoCondition)
	}
	if got := validateTrigger(&triggerReq{OnToolCall: true}); got != errTriggerToolSetEmpty {
		t.Fatalf("tool-call without names = %q, want %q", got, errTriggerToolSetEmpty)
	}
	if got := validateTrigger(&triggerReq{OnToolCall: true, ToolNames: []string{"nmap"}}); got != "" {
		t.Fatalf("valid tool-call rejected: %q", got)
	}
	for name, req := range map[string]*triggerReq{
		"interval":     {IntervalSec: 30},
		"finding":      {OnFinding: true},
		"goal":         {OnGoalMet: true},
		"timeout":      {OnTaskTimeout: true},
		"task-created": {OnTaskCreate: true},
	} {
		if got := validateTrigger(req); got != "" {
			t.Fatalf("%s condition rejected: %q", name, got)
		}
	}
}

// Trigger CRUD over the handler surface: custom agents only, validation is a
// 400, and update/delete/list round-trip.
func TestTriggerCRUDContract(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	_ = m.pg.DeleteAgent("ztrigger")
	if old, err := m.pg.ListTriggersFor("ztrigger"); err == nil {
		for _, tr := range old {
			_ = m.pg.DeleteTrigger(tr.ID)
		}
	}
	if _, err := m.pg.CreateAgent("ztrigger", "Trigger probe", "test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteAgent("ztrigger") })
	s := &Server{m: m}

	call := func(handler func(http.ResponseWriter, *http.Request), method, key, id, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, "/api/agents/"+key+"/triggers", strings.NewReader(body))
		req.SetPathValue("key", key)
		if id != "" {
			req.SetPathValue("id", id)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, created := call(s.pgCreateTrigger, http.MethodPost, "ztrigger", "", `{"enabled":true,"on_finding":true,"finding_message":"m"}`)
	if code != http.StatusOK {
		t.Fatalf("create status=%d body=%v", code, created)
	}
	id := fmt.Sprint(created["id"])

	code, body := call(s.pgCreateTrigger, http.MethodPost, "ztrigger", "", `{}`)
	if code != http.StatusBadRequest {
		t.Fatalf("empty condition status=%d", code)
	}
	if got := fmt.Sprint(body["error"]); got != trMsg(errTriggerNoCondition) {
		t.Fatalf("empty condition message=%q", got)
	}
	code, body = call(s.pgCreateTrigger, http.MethodPost, "ztrigger", "", `{"on_tool_call":true}`)
	if code != http.StatusBadRequest || fmt.Sprint(body["error"]) != trMsg(errTriggerToolSetEmpty) {
		t.Fatalf("empty tool set status=%d body=%v", code, body)
	}
	code, body = call(s.pgCreateTrigger, http.MethodPost, "planner", "", `{"on_finding":true}`)
	if code != http.StatusBadRequest || fmt.Sprint(body["error"]) != trMsg(errTriggerCustomOnly) {
		t.Fatalf("builtin status=%d body=%v", code, body)
	}

	code, _ = call(s.pgUpdateTrigger, http.MethodPatch, "ztrigger", id, `{"enabled":false,"interval_sec":30,"interval_message":"i"}`)
	if code != http.StatusOK {
		t.Fatalf("update status=%d", code)
	}
	code, listed := call(s.pgListTriggers, http.MethodGet, "ztrigger", "", "")
	if code != http.StatusOK {
		t.Fatalf("list status=%d", code)
	}
	triggers, _ := listed["triggers"].([]any)
	if len(triggers) != 1 {
		t.Fatalf("triggers=%v", listed)
	}
	first, _ := triggers[0].(map[string]any)
	if first["interval_sec"] != float64(30) || first["enabled"] != false {
		t.Fatalf("updated trigger=%v", first)
	}

	code, deleted := call(s.pgDeleteTrigger, http.MethodDelete, "ztrigger", id, "")
	if code != http.StatusOK || fmt.Sprint(deleted["deleted"]) != id {
		t.Fatalf("delete status=%d body=%v", code, deleted)
	}
}
