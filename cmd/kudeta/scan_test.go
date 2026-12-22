// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestScanEndToEndCreateScopePollExportsPass(t *testing.T) {
	const wantToken = "ci-local-" + "bearer-val"

	var (
		createdReq  scanCreateTaskReq
		pollCount   atomic.Int32
		exportCalls = map[string]int{}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/tasks":
			if err := json.NewDecoder(r.Body).Decode(&createdReq); err != nil {
				t.Errorf("decode create task: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "42", Status: "created"})

		case r.Method == http.MethodGet && r.URL.Path == "/api/tasks/42":
			n := pollCount.Add(1)
			status := "running"
			inFlight := 1
			if n >= 2 {
				status = "done"
				inFlight = 0
			}
			_ = json.NewEncoder(w).Encode(scanTaskResp{
				ID:         "42",
				Status:     status,
				GoalsTotal: 2,
				GoalsMet:   int(n),
				InFlight:   inFlight,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/exploration/findings":
			q := r.URL.Query()
			if got := q.Get("task"); got != "" {
				t.Errorf("unexpected legacy task query = %q", got)
			}
			if got := q.Get("task_id"); got != "42" {
				t.Errorf("findings task_id query = %q, want 42", got)
			}
			if got := q.Get("page"); got != "1" {
				t.Errorf("findings page query = %q, want 1", got)
			}
			if got := q.Get("limit"); got != "200" {
				t.Errorf("findings limit query = %q, want 200", got)
			}
			items := []scanFinding{
				{ID: "1", Name: "False positive RCE", Severity: "critical", Status: "false_positive"},
				{ID: "2", Name: "Duplicate SSRF", Severity: "high", Status: "duplicate"},
				{ID: "3", Name: "Ignored SQLi", Severity: "high", Status: "ignored"},
				{ID: "4", Name: "Resolved IDOR", Severity: "critical", Status: "resolved"},
				{ID: "5", Name: "Fixed XSS", Severity: "high", Status: "fixed"},
				{ID: "6", Name: "Accepted CORS", Severity: "high", Status: "risk_accepted"},
				{ID: "7", Name: "Info leak header", Severity: "low", Status: "confirmed"},
			}
			_ = json.NewEncoder(w).Encode(scanFindingsPage{
				Items:    items,
				Total:    len(items),
				Page:     1,
				PageSize: 200,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/exploration/findings/export":
			q := r.URL.Query()
			if q.Get("scope") != "filtered" || q.Get("task_id") != "42" {
				t.Errorf("unexpected export query: %s", r.URL.RawQuery)
			}
			format := q.Get("format")
			exportCalls[format]++
			switch format {
			case "sarif":
				w.Header().Set("Content-Type", "application/sarif+json")
				_, _ = w.Write([]byte(`{"version":"2.1.0","runs":[]}`))
			case "html":
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<!doctype html><html><body>report</body></html>`))
			case "json":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[{"id":"7","severity":"low"}]`))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	outDir := t.TempDir()
	sarifPath := filepath.Join(outDir, "nested", "findings.sarif")
	htmlPath := filepath.Join(outDir, "findings.html")
	jsonPath := filepath.Join(outDir, "findings.json")

	var stdout, stderr bytes.Buffer
	code := runScanWithIO([]string{
		"--url", srv.URL,
		"--token", wantToken,
		"--name", "nightly-ci",
		"--target", "https://staging.example.invalid",
		"--scope", "allow staging.example.invalid, deny admin.staging.example.invalid",
		"--timeout-minutes", "15",
		"--poll-interval", "5ms",
		"--fail-on", "high",
		"--sarif", sarifPath,
		"--html", htmlPath,
		"--json", jsonPath,
	}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if createdReq.Name != "nightly-ci" || createdReq.Description != "https://staging.example.invalid" || createdReq.TimeoutSeconds != 900 {
		t.Fatalf("unexpected create task payload: %+v", createdReq)
	}
	if !strings.Contains(createdReq.Goal, "https://staging.example.invalid") {
		t.Fatalf("goal %q should contain target", createdReq.Goal)
	}
	wantScope := "allow staging.example.invalid\ndeny admin.staging.example.invalid"
	if createdReq.AuthorizedScope != wantScope {
		t.Fatalf("create task authorized_scope = %q, want %q", createdReq.AuthorizedScope, wantScope)
	}
	if pollCount.Load() < 2 {
		t.Fatalf("pollCount = %d, want >= 2", pollCount.Load())
	}
	for _, format := range []string{"sarif", "html", "json"} {
		if exportCalls[format] != 1 {
			t.Fatalf("export format %q calls = %d, want 1", format, exportCalls[format])
		}
	}
	for _, path := range []string{sarifPath, htmlPath, jsonPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("export %s permissions = %04o, want 0600", path, perm)
		}
	}
	sarifBytes, err := os.ReadFile(sarifPath)
	if err != nil || !strings.Contains(string(sarifBytes), `"2.1.0"`) {
		t.Fatalf("sarif file = %q err=%v", string(sarifBytes), err)
	}
	htmlBytes, err := os.ReadFile(htmlPath)
	if err != nil || !strings.Contains(string(htmlBytes), "<html>") {
		t.Fatalf("html file = %q err=%v", string(htmlBytes), err)
	}
	jsonBytes, err := os.ReadFile(jsonPath)
	if err != nil || !strings.Contains(string(jsonBytes), `"low"`) {
		t.Fatalf("json file = %q err=%v", string(jsonBytes), err)
	}
	if !strings.Contains(stdout.String(), "Active findings: 1 (critical=0, high=0, medium=0, low=1, excluded=6)") {
		t.Fatalf("unexpected stdout summary:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Gate: PASSED (fail-on=high)") {
		t.Fatalf("stdout missing PASSED gate:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "status=running") || !strings.Contains(stderr.String(), "status=done") {
		t.Fatalf("stderr missing poll transitions:\n%s", stderr.String())
	}
}

func TestScanThresholdExitCodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/tasks/77":
			_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "77", Status: "done"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/exploration/findings":
			items := []scanFinding{
				{ID: "10", Name: "Auth bypass", Severity: "high", Status: "confirmed"},
				{ID: "11", Name: "False crit", Severity: "critical", Status: "false_positive"},
				{ID: "12", Name: "Resolved crit", Severity: "critical", Status: "resolved"},
				{ID: "13", Name: "Fixed crit", Severity: "critical", Status: "fixed"},
				{ID: "14", Name: "Risk accepted crit", Severity: "critical", Status: "risk_accepted"},
			}
			_ = json.NewEncoder(w).Encode(scanFindingsPage{
				Items:    items,
				Total:    len(items),
				Page:     1,
				PageSize: 200,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cases := []struct {
		name     string
		failOn   string
		wantCode int
	}{
		{name: "high triggers fail-on high", failOn: "high", wantCode: 2},
		{name: "high triggers fail-on medium", failOn: "medium", wantCode: 2},
		{name: "high triggers fail-on low", failOn: "low", wantCode: 2},
		{name: "high passes fail-on critical", failOn: "critical", wantCode: 0},
		{name: "high passes fail-on none", failOn: "none", wantCode: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runScanWithIO([]string{
				"--url", srv.URL,
				"--task", "77",
				"--poll-interval", "5ms",
				"--fail-on", tc.failOn,
			}, &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tc.wantCode, stdout.String(), stderr.String())
			}
		})
	}
}

func TestScanErrorsExit1(t *testing.T) {
	t.Run("missing target when creating task", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{"--scope", "allow example.invalid"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})

	t.Run("missing scope when creating task", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{"--target", "https://example.invalid"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})

	t.Run("invalid fail-on level", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{"--task", "1", "--fail-on", "severe"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})

	t.Run("unknown flag exits 1 not 2", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{"--nonexistent-flag"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
	})

	t.Run("auth failure returns exit 1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid token"})
		}))
		defer srv.Close()

		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{
			"--url", srv.URL,
			"--target", "https://example.invalid",
			"--scope", "example.invalid",
		}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "HTTP 401") {
			t.Fatalf("stderr missing HTTP 401:\n%s", stderr.String())
		}
	})

	t.Run("failed terminal task returns exit 1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/tasks/88":
				_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "88", Status: "failed"})
			case "/api/exploration/findings":
				_ = json.NewEncoder(w).Encode(scanFindingsPage{Items: []scanFinding{}, Total: 0, Page: 1, PageSize: 200})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{
			"--url", srv.URL,
			"--task", "88",
			"--poll-interval", "5ms",
		}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		}
	})

	t.Run("context cancellation during poll returns exit 1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "99", Status: "running"})
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer cancel()

		var stdout, stderr bytes.Buffer
		code := runScanWithContext(ctx, []string{
			"--url", srv.URL,
			"--task", "99",
			"--poll-interval", "10ms",
		}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "interrupted") {
			t.Fatalf("stderr missing interruption note:\n%s", stderr.String())
		}
	})
	t.Run("paused task fast-fails with exit 1", func(t *testing.T) {
		var polls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/tasks/91" {
				n := polls.Add(1)
				status := "running"
				if n >= 2 {
					status = "paused"
				}
				_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "91", Status: status})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{
			"--url", srv.URL,
			"--task", "91",
			"--poll-interval", "5ms",
		}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "paused") {
			t.Fatalf("stderr missing paused message:\n%s", stderr.String())
		}
		if polls.Load() != 2 {
			t.Fatalf("polls = %d, want 2 (must stop immediately on paused)", polls.Load())
		}
	})

	t.Run("wait=false fails cleanly on missing task", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/tasks/404" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "task not found"})
				return
			}
			t.Errorf("unexpected request after 404 task check: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		var stdout, stderr bytes.Buffer
		code := runScanWithIO([]string{
			"--url", srv.URL,
			"--task", "404",
			"--wait=false",
		}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "HTTP 404") {
			t.Fatalf("stderr missing HTTP 404:\n%s", stderr.String())
		}
	})

	t.Run("client-side wait timeout returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "92", Status: "running"})
		}))
		defer srv.Close()

		client := &scanClient{
			baseURL: srv.URL,
			http:    &http.Client{Timeout: 5 * time.Second},
		}
		var stderr bytes.Buffer
		_, err := client.waitForTask(context.Background(), "92", 5*time.Millisecond, 30*time.Millisecond, &stderr)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("waitForTask err = %v, want timeout error", err)
		}
		if got := scanWaitTimeout(15); got != 17*time.Minute {
			t.Fatalf("scanWaitTimeout(15) = %s, want 17m", got)
		}
		if got := scanWaitTimeout(0); got != 0 {
			t.Fatalf("scanWaitTimeout(0) = %s, want 0", got)
		}
	})
}

func TestScanFindingsPaginationOver200(t *testing.T) {
	const totalFindings = 250
	var pagesSeen []int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tasks/55":
			_ = json.NewEncoder(w).Encode(scanTaskResp{ID: "55", Status: "done"})
		case "/api/exploration/findings":
			q := r.URL.Query()
			if q.Get("task") != "" {
				t.Errorf("legacy task query should not be set, got %q", q.Get("task"))
			}
			if q.Get("task_id") != "55" {
				t.Errorf("task_id = %q, want 55", q.Get("task_id"))
			}
			if q.Get("limit") != "200" {
				t.Errorf("limit = %q, want 200", q.Get("limit"))
			}
			page, err := strconv.Atoi(q.Get("page"))
			if err != nil || page < 1 {
				t.Errorf("bad page query %q", q.Get("page"))
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			pagesSeen = append(pagesSeen, page)
			start := (page - 1) * 200
			end := start + 200
			if end > totalFindings {
				end = totalFindings
			}
			var items []scanFinding
			for i := start; i < end; i++ {
				sev := "low"
				status := "confirmed"
				if i == 240 {
					// High finding on page 2 must not be missed by a 200-row cap.
					sev = "high"
				} else if i%5 == 0 {
					status = "resolved"
				}
				items = append(items, scanFinding{
					ID:       strconv.Itoa(i + 1),
					Name:     "finding-" + strconv.Itoa(i+1),
					Severity: sev,
					Status:   status,
				})
			}
			_ = json.NewEncoder(w).Encode(scanFindingsPage{
				Items:    items,
				Total:    totalFindings,
				Page:     page,
				PageSize: 200,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := runScanWithIO([]string{
		"--url", srv.URL,
		"--task", "55",
		"--wait=false",
		"--fail-on", "high",
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (high finding on page 2)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if len(pagesSeen) != 2 || pagesSeen[0] != 1 || pagesSeen[1] != 2 {
		t.Fatalf("pagesSeen = %v, want [1 2]", pagesSeen)
	}
	// Indices 0,5,...,245 excluding 240 -> 49 resolved, 1 high, 200 low.
	if !strings.Contains(stdout.String(), "Active findings: 201 (critical=0, high=1, medium=0, low=200, excluded=49)") {
		t.Fatalf("unexpected paginated tally:\n%s", stdout.String())
	}
}

func TestScanScopeNormalization(t *testing.T) {
	raw := strings.Join([]string{
		"# pure comment, with, commas, that must not become rules",
		"example.invalid, deny admin.example.invalid # inline, comment, with commas",
		"   # indented, comment, with, commas",
		"allow api.example.invalid\r",
		"sub.example.invalid",
	}, "\n")
	got := normalizeScanScope(raw)
	want := strings.Join([]string{
		"allow example.invalid",
		"deny admin.example.invalid",
		"allow api.example.invalid",
		"allow sub.example.invalid",
	}, "\n")
	if got != want {
		t.Fatalf("normalizeScanScope =\n%q\nwant:\n%q", got, want)
	}
}

func TestScanBuildGoalPassesGoalGate(t *testing.T) {
	cases := []struct {
		name   string
		goal   string
		target string
	}{
		{name: "https url", goal: defaultScanGoal, target: "https://staging.example.invalid"},
		{name: "ipv6 bracketed", goal: defaultScanGoal, target: "[::1]"},
		{name: "ipv6 bare", goal: defaultScanGoal, target: "::1"},
		{name: "ipv6 bracketed port", goal: defaultScanGoal, target: "[::1]:8443"},
		{name: "bare localhost", goal: defaultScanGoal, target: "localhost"},
		{name: "single label host", goal: defaultScanGoal, target: "intranet"},
		{name: "single label host port", goal: defaultScanGoal, target: "app:8080"},
		{name: "short domain", goal: "Check auth", target: "a.io"},
		{name: "goal already names bare localhost", goal: "Test localhost login", target: "localhost"},
		{name: "short custom goal ipv6", goal: "Scan", target: "[2001:db8::1]"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildScanGoal(tc.goal, tc.target)
			if len(got) < 80 {
				t.Fatalf("goal len = %d (< 80): %q", len(got), got)
			}
			if !hasGoalGateTarget(got) {
				t.Fatalf("goal fails goal gate target check: %q", got)
			}
		})
	}

	if got := buildScanGoal("Analyze [targetless] notes", "localhost"); got != "Analyze [targetless] notes" {
		t.Fatalf("targetless goal altered: %q", got)
	}
}
