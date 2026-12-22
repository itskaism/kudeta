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

	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/traffic"
)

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
