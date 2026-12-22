// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/traffic"
)

func TestW7B2TrafficPassiveEndpoint(t *testing.T) {
	t.Run("disabled_when_traffic_nil", func(t *testing.T) {
		s := &Server{m: &Manager{tasks: map[string]*Task{}}}
		req := httptest.NewRequest(http.MethodGet, "/api/traffic/passive", nil)
		rec := httptest.NewRecorder()
		s.getTrafficPassive(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		if !strings.Contains(raw, `"findings":[]`) {
			t.Fatalf("expected non-null empty findings array, got: %s", raw)
		}
		var out struct {
			Enabled  bool                     `json:"enabled"`
			Count    int                      `json:"count"`
			Findings []traffic.PassiveFinding `json:"findings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Enabled || out.Count != 0 || len(out.Findings) != 0 {
			t.Fatalf("unexpected disabled response: %+v", out)
		}
	})

	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	// Seed two non-secret passive findings across two tasks/hosts.
	if _, err := tr.RecordObserved(traffic.ObservedExchange{
		Method: "GET",
		URL:    "https://app.example.test/api/profile",
		Status: 200,
		RequestHeaders: http.Header{
			"Origin": []string{"https://untrusted.example.test"},
		},
		ResponseHeaders: http.Header{
			"Access-Control-Allow-Origin":      []string{"https://untrusted.example.test"},
			"Access-Control-Allow-Credentials": []string{"true"},
			"Set-Cookie":                       []string{"session_id=demo-session-value; Path=/"},
			"Content-Type":                     []string{"application/json"},
		},
		ResponseBody: []byte(`{"user":"alice"}`),
		CapturedAt:   time.Now(),
	}, traffic.ExchangeSource{TaskID: 101}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.RecordObserved(traffic.ObservedExchange{
		Method: "GET",
		URL:    "https://other.example.test/debug",
		Status: 500,
		ResponseHeaders: http.Header{
			"Content-Type": []string{"text/plain"},
		},
		ResponseBody: []byte("goroutine 1 [running]:\nmain.handle()\n\t/srv/main.go:42 +0x1a\n"),
		CapturedAt:   time.Now(),
	}, traffic.ExchangeSource{TaskID: 202}); err != nil {
		t.Fatal(err)
	}
	tr.Flush()

	s := &Server{m: &Manager{traffic: tr, tasks: map[string]*Task{}}}

	t.Run("bad_query_params", func(t *testing.T) {
		for _, target := range []string{
			"/api/traffic/passive?task_id=abc",
			"/api/traffic/passive?task_id=0",
			"/api/traffic/passive?task_id=-3",
			"/api/traffic/passive?min_severity=critical",
		} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			rec := httptest.NewRecorder()
			s.getTrafficPassive(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET %s status=%d want 400 body=%s", target, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("filtered_scan_and_limit_clamping", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/traffic/passive?task_id=101&host=app.example.test&min_severity=medium&limit=999", nil)
		rec := httptest.NewRecorder()
		s.getTrafficPassive(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Enabled  bool                     `json:"enabled"`
			Count    int                      `json:"count"`
			Findings []traffic.PassiveFinding `json:"findings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !out.Enabled || out.Count == 0 || out.Count != len(out.Findings) {
			t.Fatalf("expected passive findings for task 101, got: %+v", out)
		}
		for _, f := range out.Findings {
			if f.Host != "app.example.test" {
				t.Fatalf("unexpected host %q in filtered findings", f.Host)
			}
		}

		// Clamp negative/zero limit to 1.
		reqClamp := httptest.NewRequest(http.MethodGet, "/api/traffic/passive?limit=-5", nil)
		recClamp := httptest.NewRecorder()
		s.getTrafficPassive(recClamp, reqClamp)
		if recClamp.Code != http.StatusOK {
			t.Fatalf("clamp status=%d body=%s", recClamp.Code, recClamp.Body.String())
		}
		var outClamp struct {
			Count    int                      `json:"count"`
			Findings []traffic.PassiveFinding `json:"findings"`
		}
		if err := json.Unmarshal(recClamp.Body.Bytes(), &outClamp); err != nil {
			t.Fatal(err)
		}
		if outClamp.Count != 1 || len(outClamp.Findings) != 1 {
			t.Fatalf("expected limit clamped to 1, got count=%d len=%d", outClamp.Count, len(outClamp.Findings))
		}

		// No matching task returns empty [] (not null).
		reqEmpty := httptest.NewRequest(http.MethodGet, "/api/traffic/passive?task_id=9999", nil)
		recEmpty := httptest.NewRecorder()
		s.getTrafficPassive(recEmpty, reqEmpty)
		if recEmpty.Code != http.StatusOK {
			t.Fatalf("empty status=%d body=%s", recEmpty.Code, recEmpty.Body.String())
		}
		if !strings.Contains(recEmpty.Body.String(), `"findings":[]`) {
			t.Fatalf("expected non-null empty findings array, got: %s", recEmpty.Body.String())
		}
	})
}

func TestW7B2TrafficReplayScopeAndEgress(t *testing.T) {
	t.Setenv("KUDETA_EGRESS_ALLOW_DIRECT", "1")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		switch r.URL.Path {
		case "/echo":
			raw, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Replay-Echo", r.Header.Get("X-Test-Header"))
			_ = json.NewEncoder(w).Encode(map[string]string{
				"method": r.Method,
				"header": r.Header.Get("X-Test-Header"),
				"body":   string(raw),
			})
		case "/redirect":
			w.Header().Set("Location", "https://out-of-scope.example.test/next")
			w.WriteHeader(http.StatusFound)
			_, _ = w.Write([]byte("redirecting"))
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(bytes.Repeat([]byte("A"), maxReplayResponseBodyBytes+4096))
		case "/allowed/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		}
	}))
	defer upstream.Close()

	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	newReplayServer := func(scopeText string, overrideDigest string) *Server {
		pol, compileErr := scope.Compile(scopeText)
		if compileErr != nil {
			t.Fatalf("compile scope %q: %v", scopeText, compileErr)
		}
		dig := pol.Digest()
		if overrideDigest != "" {
			dig = overrideDigest
		}
		task := &Task{ID: "42", ExpID: 420}
		return &Server{
			m: &Manager{
				traffic: tr,
				tasks:   map[string]*Task{"42": task},
			},
			replayHooks: &trafficReplayHooks{
				loadScope: func(expID int64) (string, string, *scope.Policy, error) {
					if expID != 420 {
						return "", "", nil, fmt.Errorf("unexpected expID %d", expID)
					}
					return scopeText, dig, pol, nil
				},
			},
		}
	}

	postReplay := func(s *Server, payload any) *httptest.ResponseRecorder {
		raw, mErr := json.Marshal(payload)
		if mErr != nil {
			t.Fatal(mErr)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		s.replayTraffic(rec, req)
		return rec
	}

	t.Run("input_validation_and_missing_task", func(t *testing.T) {
		s := newReplayServer("allow "+upURL.Host, "")

		badCases := []struct {
			name string
			body map[string]any
			want int
		}{
			{"missing_task_id", map[string]any{"method": "GET", "url": upstream.URL + "/allowed/ok"}, http.StatusBadRequest},
			{"missing_method", map[string]any{"task_id": "42", "method": "", "url": upstream.URL + "/allowed/ok"}, http.StatusBadRequest},
			{"method_too_long", map[string]any{"task_id": "42", "method": "ABCDEFGHIJKLMNOPQ", "url": upstream.URL + "/allowed/ok"}, http.StatusBadRequest},
			{"method_bad_token", map[string]any{"task_id": "42", "method": "GET POST", "url": upstream.URL + "/allowed/ok"}, http.StatusBadRequest},
			{"bad_scheme", map[string]any{"task_id": "42", "method": "GET", "url": "ftp://example.test/file"}, http.StatusBadRequest},
			{"empty_host", map[string]any{"task_id": "42", "method": "GET", "url": "http:///path"}, http.StatusBadRequest},
			{"url_userinfo", map[string]any{"task_id": "42", "method": "GET", "url": "http://user:pass@example.test/"}, http.StatusBadRequest},
			{"crlf_header", map[string]any{"task_id": "42", "method": "GET", "url": upstream.URL + "/allowed/ok", "headers": map[string]string{"X-Bad": "a\r\nb"}}, http.StatusBadRequest},
			{"mismatched_host_header", map[string]any{"task_id": "42", "method": "GET", "url": upstream.URL + "/allowed/ok", "headers": map[string]string{"Host": "other.example.test"}}, http.StatusBadRequest},
			{"unknown_task", map[string]any{"task_id": "999", "method": "GET", "url": upstream.URL + "/allowed/ok"}, http.StatusNotFound},
		}
		for _, tc := range badCases {
			rec := postReplay(s, tc.body)
			if rec.Code != tc.want {
				t.Errorf("%s: status=%d want %d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		}

		// Request body > 4 MiB rejected with 413.
		oversized := strings.Repeat("x", maxReplayRequestBodyBytes+1)
		recBig := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "POST",
			"url":     upstream.URL + "/echo",
			"body":    oversized,
		})
		if recBig.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body status=%d want 413 body=%s", recBig.Code, recBig.Body.String())
		}
	})

	t.Run("fail_closed_open_scope", func(t *testing.T) {
		before := upstreamHits.Load()
		s := newReplayServer("", "")
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "GET",
			"url":     upstream.URL + "/allowed/ok",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("open scope status=%d want 403 body=%s", rec.Code, rec.Body.String())
		}
		if upstreamHits.Load() != before {
			t.Fatalf("open scope still hit upstream")
		}
	})

	t.Run("fail_closed_digest_mismatch", func(t *testing.T) {
		before := upstreamHits.Load()
		s := newReplayServer("allow "+upURL.Host, "tampered-digest")
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "GET",
			"url":     upstream.URL + "/allowed/ok",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("digest mismatch status=%d want 403 body=%s", rec.Code, rec.Body.String())
		}
		if upstreamHits.Load() != before {
			t.Fatalf("digest mismatch still hit upstream")
		}
	})

	t.Run("fail_closed_out_of_scope_and_path_restriction", func(t *testing.T) {
		before := upstreamHits.Load()
		s := newReplayServer("allow "+upstream.URL+"/allowed", "")

		for _, target := range []string{
			"http://evil.example.test/admin",
			upstream.URL + "/echo",
			upstream.URL + "/allowed/../echo",
		} {
			rec := postReplay(s, map[string]any{
				"task_id": "42",
				"method":  "GET",
				"url":     target,
			})
			if rec.Code != http.StatusForbidden {
				t.Errorf("out-of-scope %s status=%d want 403 body=%s", target, rec.Code, rec.Body.String())
			}
		}
		if upstreamHits.Load() != before {
			t.Fatalf("out-of-scope requests still hit upstream")
		}
	})

	t.Run("fail_closed_control_plane_destination", func(t *testing.T) {
		// Even if scope explicitly authorizes 127.0.0.1:8787, the gateway dialer
		// blocks static control-plane ports.
		s := newReplayServer("allow 127.0.0.1:8787", "")
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "GET",
			"url":     "http://127.0.0.1:8787/api/health",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("control-plane port status=%d want 403 body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("allow_replay_records_exchange_and_captures_id", func(t *testing.T) {
		s := newReplayServer("allow "+upURL.Host, "")
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "POST",
			"url":     upstream.URL + "/echo",
			"headers": map[string]string{
				"X-Test-Header": "wave7b2-ok",
				"Content-Type":  "text/plain",
			},
			"body": "hello repeater",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("allowed replay status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Status        int                 `json:"status"`
			StatusText    string              `json:"status_text"`
			Headers       map[string][]string `json:"headers"`
			Body          string              `json:"body"`
			BodyTruncated bool                `json:"body_truncated"`
			DurationMs    int64               `json:"duration_ms"`
			Bytes         int                 `json:"bytes"`
			ExchangeID    string              `json:"exchange_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Status != http.StatusOK || out.BodyTruncated || out.Bytes != len(out.Body) {
			t.Fatalf("unexpected replay response: %+v", out)
		}
		if out.ExchangeID == "" {
			t.Fatalf("expected recorded exchange_id, got empty")
		}
		if !strings.Contains(out.Body, "hello repeater") || !strings.Contains(out.Body, "wave7b2-ok") {
			t.Fatalf("echo body missing payload/header: %s", out.Body)
		}
		reqHead, respHead, err := tr.Get(out.ExchangeID)
		if err != nil || !strings.Contains(reqHead, "hello repeater") || !strings.Contains(respHead, "wave7b2-ok") {
			t.Fatalf("recorded exchange %s missing expected content: err=%v", out.ExchangeID, err)
		}
	})

	t.Run("record_false_skips_traffic_capture", func(t *testing.T) {
		s := newReplayServer("allow "+upURL.Host, "")
		beforeCount, _ := tr.Count()
		recFlag := false
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "GET",
			"url":     upstream.URL + "/allowed/ok",
			"record":  &recFlag,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("record=false status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Status     int    `json:"status"`
			Body       string `json:"body"`
			ExchangeID string `json:"exchange_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Status != http.StatusOK || out.Body != "ok" || out.ExchangeID != "" {
			t.Fatalf("unexpected record=false output: %+v", out)
		}
		afterCount, _ := tr.Count()
		if afterCount != beforeCount {
			t.Fatalf("traffic count increased despite record=false: before=%d after=%d", beforeCount, afterCount)
		}
	})

	t.Run("redirect_never_followed", func(t *testing.T) {
		s := newReplayServer("allow "+upURL.Host, "")
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "GET",
			"url":     upstream.URL + "/redirect",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("redirect status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Status  int                 `json:"status"`
			Headers map[string][]string `json:"headers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Status != http.StatusFound {
			t.Fatalf("expected 302 returned verbatim, got %d", out.Status)
		}
		if locs := out.Headers["Location"]; len(locs) != 1 || locs[0] != "https://out-of-scope.example.test/next" {
			t.Fatalf("unexpected Location header: %v", locs)
		}
	})

	t.Run("response_body_truncated_at_2mib", func(t *testing.T) {
		s := newReplayServer("allow "+upURL.Host, "")
		rec := postReplay(s, map[string]any{
			"task_id": "42",
			"method":  "GET",
			"url":     upstream.URL + "/big",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("big response status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Status        int    `json:"status"`
			Body          string `json:"body"`
			BodyTruncated bool   `json:"body_truncated"`
			Bytes         int    `json:"bytes"`
			ExchangeID    string `json:"exchange_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Status != http.StatusOK || !out.BodyTruncated || out.Bytes != maxReplayResponseBodyBytes || len(out.Body) != maxReplayResponseBodyBytes {
			t.Fatalf("expected 2 MiB truncated response, got status=%d truncated=%v bytes=%d len=%d",
				out.Status, out.BodyTruncated, out.Bytes, len(out.Body))
		}
		if out.ExchangeID == "" {
			t.Fatalf("expected exchange_id captured even on truncated response")
		}
	})
}

func TestW7B2UsageBreakdownTelemetryAndRoute(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	// Empty / nil inputs must emit [] slices, default 200000 context window, and 0 warm TTL.
	emptyResp := buildTaskUsageBreakdown("77", nil, nil, nil, 0, now)
	rawEmpty, err := json.Marshal(emptyResp)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"task_id":"77"`,
		`"by_worker":[]`,
		`"by_role":[]`,
		`"context_window_tokens":200000`,
		`"last_input_tokens":0`,
		`"context_fill_pct":0`,
		`"last_llm_at":""`,
		`"cache_ttl_seconds":300`,
		`"cache_warm_remaining_seconds":0`,
	} {
		if !strings.Contains(string(rawEmpty), want) {
			t.Errorf("empty breakdown JSON missing %s: %s", want, string(rawEmpty))
		}
	}

	// Warm telemetry within 300s window.
	warmTel := &db.TaskLLMTelemetry{
		LastInputTokens: 123456,
		LastCacheRead:   80000,
		LastCacheWrite:  5000,
		LastModel:       "claude-sonnet-4-5",
		LastProfileName: "primary",
		LastLLMAt:       now.Add(-90 * time.Second),
	}
	warmResp := buildTaskUsageBreakdown(
		"77",
		[]db.WorkerUsage{{Worker: "worker:Worker-1", Role: "worker", Calls: 3, InputTokens: 123456}},
		[]db.RoleUsage{{Role: "worker", Calls: 3, InputTokens: 123456}},
		warmTel,
		200000,
		now,
	)
	if warmResp.ContextFillPct != 61.7 {
		t.Fatalf("context_fill_pct=%v want 61.7", warmResp.ContextFillPct)
	}
	if warmResp.CacheTTLSeconds != 300 || warmResp.CacheWarmRemainingSeconds != 210 {
		t.Fatalf("cache ttl=%d remaining=%d want 300 / 210", warmResp.CacheTTLSeconds, warmResp.CacheWarmRemainingSeconds)
	}
	if warmResp.LastLLMAt != "2026-12-22T11:58:30Z" {
		t.Fatalf("last_llm_at=%q want 2026-12-22T11:58:30Z", warmResp.LastLLMAt)
	}

	// Clamp context fill at 100% and return 0 remaining when cache expired.
	coldOverflow := buildTaskUsageBreakdown(
		"77",
		nil,
		nil,
		&db.TaskLLMTelemetry{
			LastInputTokens: 250000,
			LastCacheRead:   100000,
			LastLLMAt:       now.Add(-301 * time.Second),
		},
		200000,
		now,
	)
	if coldOverflow.ContextFillPct != 100 {
		t.Fatalf("overflow context_fill_pct=%v want 100", coldOverflow.ContextFillPct)
	}
	if coldOverflow.CacheWarmRemainingSeconds != 0 {
		t.Fatalf("expired cache remaining=%d want 0", coldOverflow.CacheWarmRemainingSeconds)
	}

	// Context window resolution falls back from global llmCfg to 200000 default.
	sGlobal := &Server{
		m:      &Manager{tasks: map[string]*Task{}},
		llmCfg: agent.Config{ContextWindowK: 128},
	}
	if got := sGlobal.taskContextWindowTokens(&Task{ID: "77"}); got != 128000 {
		t.Fatalf("taskContextWindowTokens(global=128k)=%d want 128000", got)
	}
	sDefault := &Server{m: &Manager{tasks: map[string]*Task{}}}
	if got := sDefault.taskContextWindowTokens(&Task{ID: "77"}); got != 200000 {
		t.Fatalf("taskContextWindowTokens(default)=%d want 200000", got)
	}

	// Verify route registration on registerBudgetRoutes.
	mux := http.NewServeMux()
	sDefault.registerBudgetRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/tasks/77/usage-breakdown", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/tasks/77/usage-breakdown without pg status=%d want 503", rec.Code)
	}
}

func TestW7B2CompactorRuntimeWiring(t *testing.T) {
	s := &Server{
		m: &Manager{
			dir:   t.TempDir(),
			tasks: map[string]*Task{},
		},
		engine:     NewEngine(nil),
		taskAgents: map[string]*taskAgentBundle{},
	}
	task := &Task{ID: "55", ExpID: 550}
	s.m.tasks[task.ID] = task

	bundle := s.agentsForTask(task)
	if bundle == nil || bundle.compactorRuntime == nil || bundle.pl == nil {
		t.Fatalf("agentsForTask returned incomplete bundle: %+v", bundle)
	}
	if bundle.compactorRuntime.agentKey != "compactor" || bundle.compactorRuntime.taskID != "55" {
		t.Fatalf("unexpected compactorRuntime: agentKey=%q taskID=%q", bundle.compactorRuntime.agentKey, bundle.compactorRuntime.taskID)
	}
	if bundle.plannerRuntime.agentKey != "planner" {
		t.Fatalf("unexpected plannerRuntime agentKey=%q", bundle.plannerRuntime.agentKey)
	}

	// Inspect Planner.compactor.prov via reflect to verify SetCompactor received
	// compactorRuntime rather than plannerRuntime.
	plVal := reflect.ValueOf(bundle.pl).Elem()
	compVal := plVal.FieldByName("compactor")
	if !compVal.IsValid() || compVal.IsNil() {
		t.Fatalf("planner compactor field is nil")
	}
	provVal := compVal.Elem().FieldByName("prov")
	if !provVal.IsValid() || provVal.IsNil() {
		t.Fatalf("compactor prov field is nil")
	}
	if provVal.Elem().Pointer() != reflect.ValueOf(bundle.compactorRuntime).Pointer() {
		t.Fatalf("planner compactor is not wired to dedicated compactorRuntime")
	}
}

func TestW7B2RouteRegistrationOnServerHandler(t *testing.T) {
	s := &Server{
		m:      &Manager{tasks: map[string]*Task{}},
		engine: NewEngine(nil),
		jwtKey: []byte("test-signing-key-for-w7b2-route-check"),
	}
	tok, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()

	// 1. GET /api/traffic/passive reaches getTrafficPassive (200 enabled=false).
	reqPassive := httptest.NewRequest(http.MethodGet, "/api/traffic/passive", nil)
	reqPassive.Header.Set("Authorization", "Bearer "+tok)
	recPassive := httptest.NewRecorder()
	h.ServeHTTP(recPassive, reqPassive)
	if recPassive.Code != http.StatusOK || !strings.Contains(recPassive.Body.String(), `"enabled":false`) {
		t.Fatalf("GET /api/traffic/passive status=%d body=%s", recPassive.Code, recPassive.Body.String())
	}

	// 2. POST /api/traffic/replay reaches replayTraffic (400 missing task_id, not 404/405).
	reqReplay := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(`{"method":"GET","url":"https://example.test/"}`))
	reqReplay.Header.Set("Authorization", "Bearer "+tok)
	recReplay := httptest.NewRecorder()
	h.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/traffic/replay status=%d want 400 body=%s", recReplay.Code, recReplay.Body.String())
	}

	// 3. GET /api/tasks/55/usage-breakdown reaches getTaskUsageBreakdown (503 no pg, not 404).
	reqUsage := httptest.NewRequest(http.MethodGet, "/api/tasks/55/usage-breakdown", nil)
	reqUsage.Header.Set("Authorization", "Bearer "+tok)
	recUsage := httptest.NewRecorder()
	h.ServeHTTP(recUsage, reqUsage)
	if recUsage.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/tasks/55/usage-breakdown status=%d want 503 body=%s", recUsage.Code, recUsage.Body.String())
	}
}
