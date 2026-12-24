// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/traffic"
)

func TestSystemMetricsDurationHistograms(t *testing.T) {
	agent.ResetDurationHistograms()
	t.Cleanup(agent.ResetDurationHistograms)
	agent.ObserveLLMCall("planner", 750*time.Millisecond, false)
	agent.ObserveLLMCall("worker:sqli", 3*time.Second, true)
	agent.ObserveToolExec("worker", 120*time.Millisecond, false)

	s := &Server{startedAt: time.Now().Add(-5 * time.Second)}
	rec := httptest.NewRecorder()
	s.getSystemMetrics(rec, httptest.NewRequest(http.MethodGet, "/api/system/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE kudeta_llm_call_duration_seconds histogram",
		`kudeta_llm_call_duration_seconds_bucket{role="planner",status="ok",le="1"} 1`,
		`kudeta_llm_call_duration_seconds_bucket{role="planner",status="ok",le="+Inf"} 1`,
		`kudeta_llm_call_duration_seconds_count{role="planner",status="ok"} 1`,
		`kudeta_llm_call_duration_seconds_count{role="worker",status="error"} 1`,
		"# TYPE kudeta_tool_exec_duration_seconds histogram",
		`kudeta_tool_exec_duration_seconds_bucket{role="worker",status="ok",le="0.25"} 1`,
		`kudeta_tool_exec_duration_seconds_count{role="worker",status="ok"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
}

func TestHARImportAndExportRoundTrip(t *testing.T) {
	tr, err := traffic.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })

	s := &Server{m: &Manager{traffic: tr}}

	harPayload := map[string]any{
		"log": map[string]any{
			"version": "1.2",
			"entries": []map[string]any{
				{
					"request": map[string]any{
						"method": "POST",
						"url":    "https://user:secret@app.example.test/api/login",
						"headers": []map[string]string{
							{"name": "Content-Type", "value": "application/json"},
							{"name": "Authorization", "value": "Bearer tok123"},
						},
						"postData": map[string]string{
							"mimeType": "application/json",
							"text":     `{"user":"alice"}`,
						},
					},
					"response": map[string]any{
						"status": 200,
						"headers": []map[string]string{
							{"name": "Content-Type", "value": "application/json"},
						},
						"content": map[string]any{
							"mimeType": "application/json",
							"encoding": "base64",
							"text":     base64.StdEncoding.EncodeToString([]byte(`{"ok":true}`)),
						},
					},
				},
				{
					"request": map[string]any{
						"method": "GET",
						"url":    "file:///etc/passwd",
					},
					"response": map[string]any{"status": 200},
				},
			},
		},
	}
	raw, _ := json.Marshal(harPayload)
	rec := httptest.NewRecorder()
	s.importTrafficHAR(rec, httptest.NewRequest(http.MethodPost, "/api/traffic/import/har", bytes.NewReader(raw)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", rec.Code, rec.Body.String())
	}
	var impResp struct {
		Imported int `json:"imported"`
		Skipped  int `json:"skipped"`
		Failed   int `json:"failed"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &impResp)
	if impResp.Imported != 1 || impResp.Skipped != 1 || impResp.Failed != 0 {
		t.Fatalf("import counts = %+v, want imported=1 skipped=1 failed=0", impResp)
	}

	// Task-scoped export must fail closed (503) when asset store is unavailable.
	recTaskErr := httptest.NewRecorder()
	s.exportTrafficHAR(recTaskErr, httptest.NewRequest(http.MethodGet, "/api/traffic/export/har?task_id=42", nil))
	if recTaskErr.Code != http.StatusServiceUnavailable {
		t.Fatalf("task-scoped HAR export without asset store: status=%d want 503", recTaskErr.Code)
	}

	// Unscoped HAR export returns the imported exchange with URL userinfo stripped.
	recExp := httptest.NewRecorder()
	s.exportTrafficHAR(recExp, httptest.NewRequest(http.MethodGet, "/api/traffic/export/har?host=app.example.test", nil))
	if recExp.Code != http.StatusOK {
		t.Fatalf("export status=%d body=%s", recExp.Code, recExp.Body.String())
	}
	var doc harDocument
	if err := json.Unmarshal(recExp.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode exported HAR: %v", err)
	}
	if doc.Log.Version != "1.2" || len(doc.Log.Entries) != 1 {
		t.Fatalf("unexpected exported HAR: version=%q entries=%d", doc.Log.Version, len(doc.Log.Entries))
	}
	gotURL := doc.Log.Entries[0].Request.URL
	if strings.Contains(gotURL, "secret") || gotURL != "https://app.example.test/api/login" {
		t.Fatalf("URL userinfo was not stripped: %q", gotURL)
	}
	if doc.Log.Entries[0].Response.Content.Text != `{"ok":true}` {
		t.Fatalf("base64 response body was not decoded cleanly: %q", doc.Log.Entries[0].Response.Content.Text)
	}

	// Export with ?redact=1 masks sensitive Authorization header values.
	recRedacted := httptest.NewRecorder()
	s.exportTrafficHAR(recRedacted, httptest.NewRequest(http.MethodGet, "/api/traffic/export/har?host=app.example.test&redact=1", nil))
	if recRedacted.Code != http.StatusOK {
		t.Fatalf("redacted export status=%d body=%s", recRedacted.Code, recRedacted.Body.String())
	}
	if strings.Contains(recRedacted.Body.String(), "tok123") || !strings.Contains(recRedacted.Body.String(), "[REDACTED]") {
		t.Fatalf("expected Authorization header to be redacted in HAR export: %s", recRedacted.Body.String())
	}
}

func TestDiffIdentityTrafficComparesRecordedExchanges(t *testing.T) {
	tr, err := traffic.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })

	if err := tr.RecordExternal(traffic.ExternalExchange{
		Method: "GET", URL: "https://api.example.test/users/1", Status: 200,
		RequestHeaders:  map[string]string{"authorization": "Bearer alice-tok"},
		ResponseHeaders: map[string]string{"content-type": "application/json"},
		ResponseBody:    `{"id":1,"email":"alice@example.test","role":"admin"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tr.RecordExternal(traffic.ExternalExchange{
		Method: "GET", URL: "https://api.example.test/users/1", Status: 200,
		RequestHeaders:  map[string]string{"authorization": "Bearer bob-tok"},
		ResponseHeaders: map[string]string{"content-type": "application/json"},
		ResponseBody:    `{"id":1,"email":"alice@example.test","role":"admin"}`,
	}); err != nil {
		t.Fatal(err)
	}

	metas, err := tr.Search("api.example.test", 0, 10)
	if err != nil || len(metas) != 2 {
		t.Fatalf("expected 2 exchanges, got %d err=%v", len(metas), err)
	}

	s := &Server{m: &Manager{traffic: tr}}
	body, _ := json.Marshal(map[string]string{
		"exchange_id_a": metas[0].ID,
		"exchange_id_b": metas[1].ID,
	})
	rec := httptest.NewRecorder()
	s.diffIdentityTraffic(rec, httptest.NewRequest(http.MethodPost, "/api/traffic/diff-identity", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("diff-identity status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		StatusSame    bool    `json:"status_same"`
		BodyExactSame bool    `json:"body_exact_same"`
		Similarity    float64 `json:"similarity"`
		Verdict       string  `json:"verdict"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.StatusSame || !out.BodyExactSame || out.Similarity != 1.0 || out.Verdict != "identical_response" {
		t.Fatalf("unexpected diff-identity result: %+v", out)
	}
}

func TestEmergencyStopFreezesGuardAndResumesCleanly(t *testing.T) {
	t.Cleanup(func() { guard.SetGlobalToolFreeze(false, "test cleanup", "test") })

	s := &Server{}
	g := guard.New()

	rec := httptest.NewRecorder()
	s.activateEmergencyStop(rec, httptest.NewRequest(http.MethodPost, "/api/system/emergency-stop", strings.NewReader(`{"reason":"incident drill"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("activate status=%d body=%s", rec.Code, rec.Body.String())
	}

	blocked, msg, _ := g.Hooks().PreToolUse(context.Background(), "Bash", json.RawMessage(`{"command":"echo hi"}`))
	if !blocked || !strings.Contains(msg, "emergency stop active") {
		t.Fatalf("expected guard to block during emergency stop, got blocked=%v msg=%q", blocked, msg)
	}

	recResume := httptest.NewRecorder()
	s.resumeEmergencyStop(recResume, httptest.NewRequest(http.MethodPost, "/api/system/emergency-resume", strings.NewReader(`{}`)))
	if recResume.Code != http.StatusOK {
		t.Fatalf("resume status=%d body=%s", recResume.Code, recResume.Body.String())
	}
	blockedAfter, msgAfter, _ := g.Hooks().PreToolUse(context.Background(), "Bash", json.RawMessage(`{"command":"echo hi"}`))
	if blockedAfter {
		t.Fatalf("expected guard to allow after emergency resume, got blocked=%v msg=%q", blockedAfter, msgAfter)
	}
}

func TestDiscoverLocalLLMsFindsReachableGateway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-coder"},{"id":"llama3.3"}]}`))
	}))
	defer srv.Close()

	found := discoverLocalLLMs(context.Background(), []localLLMProbe{
		{Name: "MockOllama", Format: "ollama", BaseURL: srv.URL + "/v1", Path: "/models"},
		{Name: "Unreachable", Format: "openai", BaseURL: "http://127.0.0.1:1/v1", Path: "/models"},
	}, srv.Client())
	if len(found) != 1 || found[0].Name != "MockOllama" || len(found[0].Models) != 2 {
		t.Fatalf("unexpected discovered local gateways: %+v", found)
	}
}

func TestEmergencyStopPauseCauseAdmissionGateAndMetrics(t *testing.T) {
	t.Cleanup(func() { guard.SetGlobalToolFreeze(false, "test cleanup", "test") })

	if !taskExecutionPaused(agent.Causef("emergency_stop", "halted", "drill")) {
		t.Fatal("taskExecutionPaused must recognize emergency_stop abort cause")
	}

	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())

	// Activate emergency stop and verify createTask is rejected with 423 Locked.
	recStop := httptest.NewRecorder()
	s.activateEmergencyStop(recStop, httptest.NewRequest(http.MethodPost, "/api/system/emergency-stop", strings.NewReader(`{"reason":"containment"}`)))
	if recStop.Code != http.StatusOK {
		t.Fatalf("activate status=%d body=%s", recStop.Code, recStop.Body.String())
	}

	recCreate := httptest.NewRecorder()
	s.createTask(recCreate, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{"description":"blocked task"}`)))
	if recCreate.Code != http.StatusLocked {
		t.Fatalf("createTask during emergency stop = %d, want 423", recCreate.Code)
	}
	recReplay := httptest.NewRecorder()
	s.replayTraffic(recReplay, httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(`{"task_id":"1","method":"GET","url":"https://example.test"}`)))
	if recReplay.Code != http.StatusLocked {
		t.Fatalf("replayTraffic during emergency stop = %d, want 423", recReplay.Code)
	}
	recRetest := httptest.NewRecorder()
	s.startFindingRetest(recRetest, httptest.NewRequest(http.MethodPost, "/api/exploration/findings/1/retest", strings.NewReader(`{}`)))
	if recRetest.Code != http.StatusLocked {
		t.Fatalf("startFindingRetest during emergency stop = %d, want 423", recRetest.Code)
	}
	recTool := httptest.NewRecorder()
	s.pgTestCustomTool(recTool, httptest.NewRequest(http.MethodPost, "/api/tools/custom/test", strings.NewReader(`{"kind":"command","task_id":"1"}`)))
	if recTool.Code != http.StatusLocked {
		t.Fatalf("pgTestCustomTool during emergency stop = %d, want 423", recTool.Code)
	}

	// Metrics endpoint must report emergency stop active = 1 and duration histograms in Prometheus format.
	agent.ResetDurationHistograms()
	t.Cleanup(agent.ResetDurationHistograms)
	agent.ObserveLLMCall("planner", 750*time.Millisecond, false)
	agent.ObserveToolExec("worker", 120*time.Millisecond, false)

	recMetrics := httptest.NewRecorder()
	s.getSystemMetrics(recMetrics, httptest.NewRequest(http.MethodGet, "/api/system/metrics", nil))
	if recMetrics.Code != http.StatusOK {
		t.Fatalf("metrics status=%d", recMetrics.Code)
	}
	metricsBody := recMetrics.Body.String()
	for _, want := range []string{
		"kudeta_emergency_stop_active 1",
		"# TYPE kudeta_llm_call_duration_seconds histogram",
		`kudeta_llm_call_duration_seconds_bucket{role="planner",status="ok",le="+Inf"} 1`,
		`kudeta_llm_call_duration_seconds_count{role="planner",status="ok"} 1`,
		"# TYPE kudeta_tool_exec_duration_seconds histogram",
		`kudeta_tool_exec_duration_seconds_bucket{role="worker",status="ok",le="+Inf"} 1`,
		`kudeta_tool_exec_duration_seconds_count{role="worker",status="ok"} 1`,
	} {
		if !strings.Contains(metricsBody, want) {
			t.Fatalf("metrics missing %q:\n%s", want, metricsBody)
		}
	}

	// Persistence reload test when PG is available.
	if m.pg != nil {
		guard.SetGlobalToolFreeze(false, "simulate restart", "test")
		s.restoreEmergencyStop()
		if !guard.GlobalToolFreeze().Active {
			t.Fatal("restoreEmergencyStop did not reload persisted active freeze")
		}
		// Verify audit events recorded the emergency stop activation.
		recAudit := httptest.NewRecorder()
		s.listAuditEvents(recAudit, httptest.NewRequest(http.MethodGet, "/api/system/audit-events?action=emergency_stop", nil))
		if recAudit.Code != http.StatusOK || !strings.Contains(recAudit.Body.String(), "emergency_stop.activated") {
			t.Fatalf("audit events missing emergency_stop.activated: code=%d body=%s", recAudit.Code, recAudit.Body.String())
		}
		// Config snapshot export & import round-trip.
		recSnap := httptest.NewRecorder()
		s.exportConfigSnapshot(recSnap, httptest.NewRequest(http.MethodGet, "/api/system/config-snapshot", nil))
		if recSnap.Code != http.StatusOK || !strings.Contains(recSnap.Body.String(), `"version":"1"`) {
			t.Fatalf("config snapshot export failed: code=%d body=%s", recSnap.Code, recSnap.Body.String())
		}
		recImp := httptest.NewRecorder()
		s.importConfigSnapshot(recImp, httptest.NewRequest(http.MethodPost, "/api/system/config-snapshot", bytes.NewReader(recSnap.Body.Bytes())))
		if recImp.Code != http.StatusOK {
			t.Fatalf("config snapshot import failed: code=%d body=%s", recImp.Code, recImp.Body.String())
		}
	}

	// Lift emergency stop cleanly.
	recLift := httptest.NewRecorder()
	s.resumeEmergencyStop(recLift, httptest.NewRequest(http.MethodPost, "/api/system/emergency-resume", strings.NewReader(`{"reason":"all clear"}`)))
	if recLift.Code != http.StatusOK || guard.GlobalToolFreeze().Active {
		t.Fatalf("resume failed: code=%d active=%v", recLift.Code, guard.GlobalToolFreeze().Active)
	}
}

func TestOperatorAuthorizedDiffIdentityOnlyForOwnedTaskHosts(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if m.pg == nil || m.assets == nil {
		t.Skip("postgres required")
	}
	tr, err := traffic.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	m.traffic = tr

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())

	ownedTask, err := m.CreateTask("alice-task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ownedTask.CreatedBy = "alice"
	var ownedTID int64
	_ = m.pg.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, ownedTask.ExpID).Scan(&ownedTID)
	if _, err := m.assets.UpsertRootDomain(db.UpsertRootDomainReq{Domain: "owned.example.test", TaskID: ownedTID}); err != nil {
		t.Fatal(err)
	}

	_ = tr.RecordExternal(traffic.ExternalExchange{Method: "GET", URL: "https://owned.example.test/a", Status: 200, ResponseBody: `{"ok":1}`})
	_ = tr.RecordExternal(traffic.ExternalExchange{Method: "GET", URL: "https://owned.example.test/b", Status: 200, ResponseBody: `{"ok":2}`})
	_ = tr.RecordExternal(traffic.ExternalExchange{Method: "GET", URL: "https://foreign.example.test/c", Status: 200, ResponseBody: `{"secret":3}`})

	ownedMetas, _ := tr.Search("owned.example.test", 0, 10)
	foreignMetas, _ := tr.Search("foreign.example.test", 0, 10)
	if len(ownedMetas) != 2 || len(foreignMetas) != 1 {
		t.Fatalf("unexpected captured traffic counts: owned=%d foreign=%d", len(ownedMetas), len(foreignMetas))
	}

	alice := &authIdentity{Operator: db.Operator{Username: "alice", Role: db.RoleOperator}}

	// Owned pair is allowed.
	okBody, _ := json.Marshal(map[string]string{"exchange_id_a": ownedMetas[0].ID, "exchange_id_b": ownedMetas[1].ID})
	recOK := httptest.NewRecorder()
	reqOK := httptest.NewRequest(http.MethodPost, "/api/traffic/diff-identity", bytes.NewReader(okBody))
	if !s.authorizeTaskRequest(recOK, reqOK, alice) {
		t.Fatalf("expected owned diff-identity pair to be authorized, got code=%d body=%s", recOK.Code, recOK.Body.String())
	}

	// Pair containing a foreign host must fail closed with 403.
	badBody, _ := json.Marshal(map[string]string{"exchange_id_a": ownedMetas[0].ID, "exchange_id_b": foreignMetas[0].ID})
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPost, "/api/traffic/diff-identity", bytes.NewReader(badBody))
	if s.authorizeTaskRequest(recBad, reqBad, alice) || recBad.Code != http.StatusForbidden {
		t.Fatalf("expected foreign diff-identity pair to be denied 403, got code=%d", recBad.Code)
	}
}
