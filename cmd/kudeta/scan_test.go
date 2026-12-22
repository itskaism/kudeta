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
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestScanEndToEndCreateScopePollExportsPass(t *testing.T) {
	const wantToken = "ci-local-" + "bearer-val"

	var (
		createdReq  scanCreateTaskReq
		scopeReq    scanScopePutReq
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

		case r.Method == http.MethodPut && r.URL.Path == "/api/tasks/42/authorized-scope":
			if err := json.NewDecoder(r.Body).Decode(&scopeReq); err != nil {
				t.Errorf("decode scope: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"source": scopeReq.Source, "digest": "abc123", "resumed": true})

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
			if got := r.URL.Query().Get("task"); got != "42" {
				t.Errorf("findings task query = %q, want 42", got)
			}
			_ = json.NewEncoder(w).Encode([]scanFinding{
				{ID: "1", Name: "False positive RCE", Severity: "critical", Status: "false_positive"},
				{ID: "2", Name: "Duplicate SSRF", Severity: "high", Status: "duplicate"},
				{ID: "3", Name: "Ignored SQLi", Severity: "high", Status: "ignored"},
				{ID: "4", Name: "Info leak header", Severity: "low", Status: "confirmed"},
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
				_, _ = w.Write([]byte(`[{"id":"4","severity":"low"}]`))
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
	if scopeReq.Source != wantScope || scopeReq.Digest != "" || !scopeReq.AutoResume {
		t.Fatalf("unexpected scope PUT payload: %+v", scopeReq)
	}
	if pollCount.Load() < 2 {
		t.Fatalf("pollCount = %d, want >= 2", pollCount.Load())
	}
	for _, format := range []string{"sarif", "html", "json"} {
		if exportCalls[format] != 1 {
			t.Fatalf("export format %q calls = %d, want 1", format, exportCalls[format])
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
	if !strings.Contains(stdout.String(), "Active findings: 1 (critical=0, high=0, medium=0, low=1, excluded=3)") {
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
			_ = json.NewEncoder(w).Encode([]scanFinding{
				{ID: "10", Name: "Auth bypass", Severity: "high", Status: "confirmed"},
				{ID: "11", Name: "False crit", Severity: "critical", Status: "false_positive"},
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
				_ = json.NewEncoder(w).Encode([]scanFinding{})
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
}

func TestScanScopeNormalization(t *testing.T) {
	got := normalizeScanScope("example.invalid, deny admin.example.invalid\n# comment\nallow api.example.invalid\n")
	want := "allow example.invalid\ndeny admin.example.invalid\nallow api.example.invalid"
	if got != want {
		t.Fatalf("normalizeScanScope = %q, want %q", got, want)
	}
}
