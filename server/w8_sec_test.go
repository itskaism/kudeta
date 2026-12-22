// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/traffic"
)

func TestW8SecRBACTrafficReplayAndPassive(t *testing.T) {
	t.Setenv("KUDETA_EGRESS_ALLOW_DIRECT", "1")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("replay-ok"))
	}))
	defer upstream.Close()
	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := scope.Compile("allow " + upURL.Host)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	// Seed one passive finding for alice (task 101) and one for bob (task 202).
	if _, err := tr.RecordObservedSync(traffic.ObservedExchange{
		Method: "GET", URL: "https://alice.example.test/debug", Status: 500,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("goroutine 1 [running]:\nmain.alice()\n"),
		CapturedAt:      time.Now(),
	}, traffic.ExchangeSource{TaskID: 101}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.RecordObservedSync(traffic.ObservedExchange{
		Method: "GET", URL: "https://bob.example.test/debug", Status: 500,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("goroutine 2 [running]:\nmain.bob()\n"),
		CapturedAt:      time.Now(),
	}, traffic.ExchangeSource{TaskID: 202}); err != nil {
		t.Fatal(err)
	}

	taskAlice := &Task{ID: "101", ExpID: 1010, CreatedBy: "alice"}
	taskBob := &Task{ID: "202", ExpID: 2020, CreatedBy: "bob"}
	taskLegacy := &Task{ID: "303", ExpID: 3030, CreatedBy: ""}

	s := &Server{
		m: &Manager{
			traffic: tr,
			tasks: map[string]*Task{
				"101": taskAlice,
				"202": taskBob,
				"303": taskLegacy,
			},
		},
		replayHooks: &trafficReplayHooks{
			loadScope: func(expID int64) (string, string, *scope.Policy, error) {
				return pol.Source(), pol.Digest(), pol, nil
			},
		},
	}

	aliceID := &authIdentity{Operator: db.Operator{Username: "alice", Role: db.RoleOperator}, Role: db.RoleOperator}
	charlieID := &authIdentity{Operator: db.Operator{Username: "charlie", Role: db.RoleOperator}, Role: db.RoleOperator}

	t.Run("replay_own_task_allowed_and_body_restored", func(t *testing.T) {
		payload := `{"task_id":"101","method":"GET","url":"` + upstream.URL + `/ok"}`
		req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(payload))
		req = withOperator(req, aliceID)
		rec := httptest.NewRecorder()
		if !s.authorizeTaskRequest(rec, req, aliceID) {
			t.Fatalf("own task replay denied: status=%d body=%s", rec.Code, rec.Body.String())
		}
		// Body must still be intact for replayTraffic handler.
		s.replayTraffic(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("own task replay handler status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"replay-ok"`) {
			t.Fatalf("replay response missing upstream body: %s", rec.Body.String())
		}
	})

	t.Run("replay_foreign_legacy_unknown_and_missing_task", func(t *testing.T) {
		cases := []struct {
			name string
			body string
			want int
		}{
			{"foreign_task", `{"task_id":"202","method":"GET","url":"` + upstream.URL + `"}`, http.StatusForbidden},
			{"legacy_task", `{"task_id":"303","method":"GET","url":"` + upstream.URL + `"}`, http.StatusForbidden},
			{"unknown_task", `{"task_id":"999","method":"GET","url":"` + upstream.URL + `"}`, http.StatusNotFound},
			{"missing_task_id", `{"method":"GET","url":"` + upstream.URL + `"}`, http.StatusBadRequest},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			if s.authorizeTaskRequest(rec, req, aliceID) {
				t.Errorf("%s unexpectedly authorized", tc.name)
				continue
			}
			if rec.Code != tc.want {
				t.Errorf("%s status=%d, want %d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		}
	})

	t.Run("passive_scoped_to_owned_task_only", func(t *testing.T) {
		// Omitted task_id is pinned to alice's owned task 101, never leaking bob's task 202.
		req := httptest.NewRequest(http.MethodGet, "/api/traffic/passive", nil)
		rec := httptest.NewRecorder()
		if !s.authorizeTaskRequest(rec, req, aliceID) {
			t.Fatalf("alice passive denied: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := req.URL.Query().Get("task_id"); got != "101" {
			t.Fatalf("injected task_id=%q, want 101", got)
		}
		s.getTrafficPassive(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("passive status=%d body=%s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, "alice.example.test") || strings.Contains(body, "bob.example.test") {
			t.Fatalf("passive scan leaked foreign task data: %s", body)
		}

		// Explicit foreign task_id returns 403.
		reqForeign := httptest.NewRequest(http.MethodGet, "/api/traffic/passive?task_id=202", nil)
		recForeign := httptest.NewRecorder()
		if s.authorizeTaskRequest(recForeign, reqForeign, aliceID) || recForeign.Code != http.StatusForbidden {
			t.Fatalf("foreign passive expected 403, got %d body=%s", recForeign.Code, recForeign.Body.String())
		}

		// Operator with no owned tasks receives 403.
		reqNoTask := httptest.NewRequest(http.MethodGet, "/api/traffic/passive", nil)
		recNoTask := httptest.NewRecorder()
		if s.authorizeTaskRequest(recNoTask, reqNoTask, charlieID) || recNoTask.Code != http.StatusForbidden {
			t.Fatalf("operator without task expected 403, got %d body=%s", recNoTask.Code, recNoTask.Body.String())
		}

		// Global /api/traffic remains admin-only.
		reqGlobal := httptest.NewRequest(http.MethodGet, "/api/traffic", nil)
		recGlobal := httptest.NewRecorder()
		if s.authorizeTaskRequest(recGlobal, reqGlobal, aliceID) || recGlobal.Code != http.StatusForbidden {
			t.Fatalf("global /api/traffic expected 403 for operator, got %d", recGlobal.Code)
		}
	})
}

func TestW8SecAuthClientIPCaddyAndLimiterIsolation(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		xffHeaders []string
		want       string
	}{
		{
			name:       "direct_public_peer_ignores_spoofed_xff",
			remoteAddr: "198.51.100.7:44000",
			xffHeaders: []string{"203.0.113.99"},
			want:       "198.51.100.7",
		},
		{
			name:       "caddy_docker_bridge_single_public_xff",
			remoteAddr: "172.18.0.2:50123",
			xffHeaders: []string{"203.0.113.42"},
			want:       "203.0.113.42",
		},
		{
			name:       "caddy_docker_bridge_picks_rightmost_public_blocking_spoof",
			remoteAddr: "172.17.0.3:50124",
			xffHeaders: []string{"1.2.3.4, 198.51.100.55"},
			want:       "198.51.100.55",
		},
		{
			name:       "caddy_multiple_xff_header_lines_picks_rightmost_public",
			remoteAddr: "127.0.0.1:40100",
			xffHeaders: []string{"1.2.3.4", "203.0.113.88"},
			want:       "203.0.113.88",
		},
		{
			name:       "caddy_loopback_ipv6_skips_internal_hop_right_of_public",
			remoteAddr: "[::1]:40101",
			xffHeaders: []string{"1.1.1.1, 203.0.113.15, 10.0.0.5"},
			want:       "203.0.113.15",
		},
		{
			name:       "caddy_all_private_xff_picks_leftmost",
			remoteAddr: "172.18.0.2:50125",
			xffHeaders: []string{"10.20.30.40, 192.168.1.1"},
			want:       "10.20.30.40",
		},
		{
			name:       "caddy_without_xff_falls_back_to_peer",
			remoteAddr: "127.0.0.1:40102",
			want:       "127.0.0.1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
			req.RemoteAddr = tc.remoteAddr
			for _, h := range tc.xffHeaders {
				req.Header.Add("X-Forwarded-For", h)
			}
			if got := authClientIP(req); got != tc.want {
				t.Fatalf("authClientIP=%q, want %q", got, tc.want)
			}
			if got := clientKey(req); got != tc.want {
				t.Fatalf("clientKey=%q, want %q", got, tc.want)
			}
		})
	}

	t.Run("limiter_behind_caddy_isolates_clients", func(t *testing.T) {
		l := newAuthLimiter()
		attackerReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		attackerReq.RemoteAddr = "172.18.0.2:55001"
		attackerReq.Header.Set("X-Forwarded-For", "198.51.100.200")

		legitReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		legitReq.RemoteAddr = "172.18.0.2:55002"
		legitReq.Header.Set("X-Forwarded-For", "203.0.113.10")

		attackerKey := clientKey(attackerReq)
		legitKey := clientKey(legitReq)
		if attackerKey == legitKey {
			t.Fatalf("distinct clients behind Caddy collided on limiter key %q", attackerKey)
		}
		for range authFreeFailures + 1 {
			l.fail(attackerKey)
		}
		if l.allow(attackerKey) {
			t.Fatal("attacker should be in cooldown after exceeding failures")
		}
		if !l.allow(legitKey) {
			t.Fatal("legitimate operator behind Caddy was locked out by attacker failures")
		}
	})
}

func TestW8SecReplayMultiValueHeadersAndInternalIPHardening(t *testing.T) {
	t.Setenv("KUDETA_EGRESS_ALLOW_DIRECT", "1")

	var (
		mu          sync.Mutex
		gotHeaders  http.Header
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotHeaders = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"x_custom":        r.Header.Values("X-Custom"),
			"x_forwarded_for": r.Header.Values("X-Forwarded-For"),
			"cookie":          r.Header.Values("Cookie"),
		})
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)
	pol, err := scope.Compile("allow " + upURL.Host)
	if err != nil {
		t.Fatal(err)
	}

	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	s := &Server{
		m: &Manager{
			traffic: tr,
			tasks:   map[string]*Task{"42": {ID: "42", ExpID: 420}},
		},
		replayHooks: &trafficReplayHooks{
			loadScope: func(int64) (string, string, *scope.Policy, error) {
				return pol.Source(), pol.Digest(), pol, nil
			},
		},
	}

	t.Run("multi_value_headers_preserved", func(t *testing.T) {
		raw := `{
			"task_id": "42",
			"method": "GET",
			"url": "` + upstream.URL + `/headers",
			"headers": {
				"X-Single": "one",
				"X-Custom": ["alpha", "beta"],
				"X-Forwarded-For": ["203.0.113.1", "203.0.113.2"],
				"Cookie": ["a=1", "b=2"]
			}
		}`
		req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(raw))
		rec := httptest.NewRecorder()
		s.replayTraffic(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		mu.Lock()
		hdrs := gotHeaders
		mu.Unlock()
		if vals := hdrs.Values("X-Custom"); len(vals) != 2 || vals[0] != "alpha" || vals[1] != "beta" {
			t.Fatalf("X-Custom=%v, want [alpha beta]", vals)
		}
		if vals := hdrs.Values("X-Forwarded-For"); len(vals) != 2 || vals[0] != "203.0.113.1" || vals[1] != "203.0.113.2" {
			t.Fatalf("X-Forwarded-For=%v, want [203.0.113.1 203.0.113.2]", vals)
		}
		if got := hdrs.Get("X-Single"); got != "one" {
			t.Fatalf("X-Single=%q, want one", got)
		}
		cookieJoined := strings.Join(hdrs.Values("Cookie"), "; ")
		if !strings.Contains(cookieJoined, "a=1") || !strings.Contains(cookieJoined, "b=2") {
			t.Fatalf("Cookie headers missing values: %v", hdrs.Values("Cookie"))
		}
	})

	t.Run("multi_value_header_validation_rejects_crlf_and_multi_host", func(t *testing.T) {
		badPayloads := []string{
			`{"task_id":"42","method":"GET","url":"` + upstream.URL + `","headers":{"X-Custom":["ok","bad\r\nX-Evil: 1"]}}`,
			`{"task_id":"42","method":"GET","url":"` + upstream.URL + `","headers":{"Host":["` + upURL.Host + `","` + upURL.Host + `"]}}`,
			`{"task_id":"42","method":"GET","url":"` + upstream.URL + `","headers":{"X-Bad":123}}`,
		}
		for _, p := range badPayloads {
			req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(p))
			rec := httptest.NewRecorder()
			s.replayTraffic(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("payload %s status=%d, want 400 body=%s", p, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("replay_internal_ip_hardening_cgnat_nat64_and_special", func(t *testing.T) {
		// Policy authorizes only a hostname, not explicit internal IPs.
		hostPol, err := scope.Compile("allow target.example.test")
		if err != nil {
			t.Fatal(err)
		}
		for _, ipStr := range []string{
			"100.100.100.200",
			"100.64.0.1",
			"0.1.2.3",
			"192.0.0.1",
			"198.18.0.1",
			"240.0.0.1",
			"64:ff9b::169.254.169.254",
			"64:ff9b:1::1",
		} {
			ip := net.ParseIP(ipStr)
			if !isInternalIP(ip) {
				t.Errorf("server isInternalIP(%q)=false, want true", ipStr)
			}
			rawURL := "http://" + net.JoinHostPort(ipStr, "80") + "/"
			u, _ := url.Parse(rawURL)
			if err := checkReplayPolicyURL(hostPol, u, ipStr, 80); err == nil {
				t.Errorf("checkReplayPolicyURL admitted %s without explicit IP rule", ipStr)
			}
		}
	})
}

func TestW8SecReplayLargeBodyObserveTimeoutNoBodyLeak(t *testing.T) {
	t.Setenv("KUDETA_EGRESS_ALLOW_DIRECT", "1")

	marker := "SENSITIVE_UPSTREAM_BODY_MARKER_"
	bigBody := bytes.Repeat([]byte(marker), (maxReplayResponseBodyBytes/len(marker))+256)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(bigBody)
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)
	pol, err := scope.Compile("allow " + upURL.Host)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("slow_observe_returns_200_empty_exchange_id_without_502_or_body_leak", func(t *testing.T) {
		tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			// Allow delayed observe goroutine to unwind before closing store.
			time.Sleep(180 * time.Millisecond)
			_ = tr.Close()
		})

		s := &Server{
			m: &Manager{
				traffic: tr,
				tasks:   map[string]*Task{"42": {ID: "42", ExpID: 420}},
			},
			replayHooks: &trafficReplayHooks{
				loadScope: func(int64) (string, string, *scope.Policy, error) {
					return pol.Source(), pol.Digest(), pol, nil
				},
				observeDelay: 120 * time.Millisecond,
				observeWait:  20 * time.Millisecond,
			},
		}

		raw := `{"task_id":"42","method":"GET","url":"` + upstream.URL + `/big"}`
		req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(raw))
		rec := httptest.NewRecorder()
		s.replayTraffic(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200 (must not return 502 on slow Observe)", rec.Code)
		}
		var out struct {
			Error         string `json:"error"`
			Status        int    `json:"status"`
			Body          string `json:"body"`
			BodyTruncated bool   `json:"body_truncated"`
			Bytes         int    `json:"bytes"`
			ExchangeID    string `json:"exchange_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Error != "" {
			t.Fatalf("unexpected error field leaking body: %q", out.Error[:min(len(out.Error), 120)])
		}
		if out.Status != http.StatusOK || !out.BodyTruncated || out.Bytes != maxReplayResponseBodyBytes {
			t.Fatalf("unexpected replay payload: status=%d truncated=%v bytes=%d", out.Status, out.BodyTruncated, out.Bytes)
		}
		if out.ExchangeID != "" {
			t.Fatalf("expected empty exchange_id when Observe timed out, got %q", out.ExchangeID)
		}
	})

	t.Run("failed_record_sync_never_returns_dangling_exchange_id", func(t *testing.T) {
		tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_ = tr.Close() // Force RecordObservedSync failure.

		s := &Server{
			m: &Manager{
				traffic: tr,
				tasks:   map[string]*Task{"42": {ID: "42", ExpID: 420}},
			},
			replayHooks: &trafficReplayHooks{
				loadScope: func(int64) (string, string, *scope.Policy, error) {
					return pol.Source(), pol.Digest(), pol, nil
				},
			},
		}
		raw := `{"task_id":"42","method":"GET","url":"` + upstream.URL + `/small"}`
		req := httptest.NewRequest(http.MethodPost, "/api/traffic/replay", strings.NewReader(raw))
		rec := httptest.NewRecorder()
		s.replayTraffic(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200", rec.Code)
		}
		var out struct {
			ExchangeID string `json:"exchange_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.ExchangeID != "" {
			t.Fatalf("dangling exchange_id returned after failed commit: %q", out.ExchangeID)
		}
	})
}

func TestW8SecPassiveMalformedHostReturns400AndTrafficListCount(t *testing.T) {
	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	if _, err := tr.RecordObservedSync(traffic.ObservedExchange{
		Method: "GET", URL: "https://ok.example.test/ping", Status: 200,
		ResponseBody: []byte("pong"), CapturedAt: time.Now(),
	}, traffic.ExchangeSource{TaskID: 1}); err != nil {
		t.Fatal(err)
	}

	s := &Server{m: &Manager{traffic: tr, tasks: map[string]*Task{}}}

	for _, badHost := range []string{"http://", "://bad", "[]", "example.com:99999"} {
		req := httptest.NewRequest(http.MethodGet, "/api/traffic/passive?host="+url.QueryEscape(badHost), nil)
		rec := httptest.NewRecorder()
		s.getTrafficPassive(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("host=%q status=%d, want 400 body=%s", badHost, rec.Code, rec.Body.String())
		}
	}

	reqList := httptest.NewRequest(http.MethodGet, "/api/traffic", nil)
	recList := httptest.NewRecorder()
	s.getTraffic(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("getTraffic status=%d body=%s", recList.Code, recList.Body.String())
	}
	var out struct {
		Count int `json:"count"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || out.Total != 1 {
		t.Fatalf("getTraffic count=%d total=%d, want 1 and 1", out.Count, out.Total)
	}
}

func TestW8SecFindingScoringPatchValidationAndDTO(t *testing.T) {
	t.Run("validation_helpers", func(t *testing.T) {
		for _, good := range []string{
			"",
			"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
			"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
			"CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:N",
		} {
			if _, err := validateCVSSVector(good); err != nil {
				t.Errorf("validateCVSSVector(%q) unexpected err: %v", good, err)
			}
		}
		for _, bad := range []string{
			"CVSS:2.0/AV:N/AC:L/Au:N/C:P/I:P/A:P",
			"invalid-vector",
			"CVSS:4.0/AV:N bad",
		} {
			if _, err := validateCVSSVector(bad); err == nil {
				t.Errorf("validateCVSSVector(%q) accepted invalid input", bad)
			}
		}

		for _, good := range []float64{0, 5.3, 9.8, 10} {
			if err := validateCVSSScore(good); err != nil {
				t.Errorf("validateCVSSScore(%v) unexpected err: %v", good, err)
			}
		}
		for _, bad := range []float64{-0.1, 10.1, math.NaN(), math.Inf(1), math.Inf(-1)} {
			if err := validateCVSSScore(bad); err == nil {
				t.Errorf("validateCVSSScore(%v) accepted invalid input", bad)
			}
		}

		cweCases := map[string]string{
			"":           "",
			"cwe-89":     "CWE-89",
			"CWE-79":     "CWE-79",
			" Cwe-123456 ": "CWE-123456",
		}
		for in, want := range cweCases {
			got, err := normalizeCWEID(in)
			if err != nil || got != want {
				t.Errorf("normalizeCWEID(%q)=(%q,%v), want (%q,nil)", in, got, err, want)
			}
		}
		for _, bad := range []string{"89", "CWE-", "CWE-1234567", "CWE-abc"} {
			if _, err := normalizeCWEID(bad); err == nil {
				t.Errorf("normalizeCWEID(%q) accepted invalid input", bad)
			}
		}
	})

	t.Run("patch_handler_validation_rejects_invalid_scoring", func(t *testing.T) {
		s := &Server{m: &Manager{tasks: map[string]*Task{}}}
		mux := http.NewServeMux()
		mux.HandleFunc("PATCH /api/exploration/findings/{id}", s.patchFinding)

		badBodies := []string{
			`{}`,
			`{"cvss_vector":"CVSS:2.0/AV:N"}`,
			`{"cvss_score":-0.5}`,
			`{"cvss_score":10.1}`,
			`{"cvss_score":"high"}`,
			`{"cwe_id":"89"}`,
			`{"cwe_id":"CWE-1234567"}`,
		}
		for _, body := range badBodies {
			req := httptest.NewRequest(http.MethodPatch, "/api/exploration/findings/12", strings.NewReader(body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("PATCH %s status=%d, want 400 body=%s", body, rec.Code, rec.Body.String())
			}
		}

		// Valid scoring payload passes validation and reaches DB check (503 when pg is nil).
		for _, validBody := range []string{
			`{"cvss_vector":"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N","cvss_score":9.3,"cwe_id":"cwe-89"}`,
			`{"cvss_score":null}`,
			`{"cvss_score":0,"cvss_vector":"","cwe_id":""}`,
		} {
			req := httptest.NewRequest(http.MethodPatch, "/api/exploration/findings/12", strings.NewReader(validBody))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("valid PATCH %s status=%d, want 503 (passed validation, no pg) body=%s", validBody, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("dto_maps_cvss_and_cwe", func(t *testing.T) {
		score := 0.0
		dto := findingFromDB(&db.DBFinding{
			ID:         7,
			VulnClass:  "sqli",
			Severity:   "high",
			Status:     db.FindingConfirmed,
			CVSSVector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
			CVSSScore:  &score,
			CWEID:      "CWE-89",
			CreatedAt:  time.Unix(1700000000, 0).UTC(),
		}, nil)
		raw, err := json.Marshal(dto)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, want := range []string{
			`"cvss_vector":"CVSS:4.0/`,
			`"cvss_score":0`,
			`"cwe_id":"CWE-89"`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("DTO JSON missing %s: %s", want, text)
			}
		}

		// Also verify findingDTOsForOwner maps FindingMeta scoring fields.
		metaScore := 8.1
		ownerDTOs := findingDTOsForOwner(
			"101",
			"desc",
			[]*db.Node{{ID: 55, Payload: json.RawMessage(`{"vulnclass":"xss","severity":"high"}`), CreatedAt: time.Unix(1700000000, 0).UTC()}},
			map[int64]db.FindingMeta{
				55: {
					ID:         9,
					Status:     db.FindingConfirmed,
					CVSSVector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:A/VC:H/VI:H/VA:N/SC:N/SI:N/SA:N",
					CVSSScore:  &metaScore,
					CWEID:      "CWE-79",
				},
			},
			nil,
		)
		if len(ownerDTOs) != 1 || ownerDTOs[0].CWEID != "CWE-79" || ownerDTOs[0].CVSSScore == nil || *ownerDTOs[0].CVSSScore != 8.1 || !strings.HasPrefix(ownerDTOs[0].CVSSVector, "CVSS:4.0/") {
			t.Fatalf("findingDTOsForOwner scoring mismatch: %+v", ownerDTOs)
		}
	})
}
