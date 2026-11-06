// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// taskRequest builds a request with the wildcard path values the mux normally
// populates for /api/tasks/{id}/... routes.
func taskRequest(method, target string, body io.Reader, values map[string]string) *http.Request {
	r := httptest.NewRequest(method, target, body)
	for k, v := range values {
		r.SetPathValue(k, v)
	}
	return r
}

func TestServerHandlerValidationResponses(t *testing.T) {
	// A delete barrier is in place: beginTaskOperation / IsDeleting report it.
	deletingServer := func() *Server {
		s := &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: &Engine{}}
		s.engine.deleting.Store("t1", true)
		return s
	}
	// No barrier: the handler runs up to its input validation.
	liveServer := func() *Server {
		return &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: &Engine{}}
	}

	cases := []struct {
		name    string
		req     func() *http.Request
		handler func(*Server) http.HandlerFunc
		server  func() *Server
		code    int
	}{
		{
			name: "controlIntent/task-deleting",
			req: func() *http.Request {
				return taskRequest(http.MethodPost, "/api/tasks/t1/intents/5/control",
					strings.NewReader(`{"action":"pause"}`), map[string]string{"id": "t1", "iid": "5"})
			},
			handler: func(s *Server) http.HandlerFunc { return s.controlIntent },
			server:  deletingServer,
			code:    http.StatusConflict,
		},
		{
			name: "rerunIntent/task-deleting",
			req: func() *http.Request {
				return taskRequest(http.MethodPost, "/api/tasks/t1/intents/5/rerun",
					nil, map[string]string{"id": "t1", "iid": "5"})
			},
			handler: func(s *Server) http.HandlerFunc { return s.rerunIntent },
			server:  deletingServer,
			code:    http.StatusConflict,
		},
		{
			name: "rerunBlocked/task-deleting",
			req: func() *http.Request {
				return taskRequest(http.MethodPost, "/api/tasks/t1/intents/rerun-blocked",
					nil, map[string]string{"id": "t1"})
			},
			handler: func(s *Server) http.HandlerFunc { return s.rerunBlocked },
			server:  deletingServer,
			code:    http.StatusConflict,
		},
		{
			name: "createTask/source-limit",
			req: func() *http.Request {
				// MaxTaskSourceCount=8, so nine entries exceed the cap before the loop.
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"goal","source_task_ids":["1","2","3","4","5","6","7","8","9"]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
		},
		{
			name: "createTask/source-invalid",
			req: func() *http.Request {
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"goal","source_task_ids":["abc"]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
		},
		{
			name: "createTask/source-not-found",
			req: func() *http.Request {
				// 999 is absent from the task map, so the lookup fails before the DB.
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"goal","source_task_ids":["999"]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
		},
		{
			name: "createTask/company-limit",
			req: func() *http.Request {
				// MaxTaskCompanyCount=32, so 33 ids trip NormalizeTaskCompanyIDs.
				ids := make([]string, 33)
				for i := range ids {
					ids[i] = fmt.Sprintf("%d", i+1)
				}
				body := `{"goal":"goal","company_ids":[` + strings.Join(ids, ",") + `]}`
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(body), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
		},
		{
			name: "createTask/llm-profile-invalid",
			req: func() *http.Request {
				// llm_profile_ids:[0] makes validateTaskProfileIDs fail before loadProfileConfig.
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"goal","llm_profile_ids":[0]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
		},
		{
			name: "taskCoverageGraph/asset-store-disabled",
			req: func() *http.Request {
				return taskRequest(http.MethodGet, "/api/tasks/t1/coverage-graph",
					nil, map[string]string{"id": "t1"})
			},
			handler: func(s *Server) http.HandlerFunc { return s.taskCoverageGraph },
			server:  liveServer, // Manager.assets==nil → Assets()==nil → 503
			code:    http.StatusServiceUnavailable,
		},
		{
			name: "taskAssetRefs/asset-id-required",
			req: func() *http.Request {
				// No asset_id query → ParseInt("")=0 → <=0 → 400 before Assets().
				return taskRequest(http.MethodGet, "/api/tasks/t1/asset-refs",
					nil, map[string]string{"id": "t1"})
			},
			handler: func(s *Server) http.HandlerFunc { return s.taskAssetRefs },
			server:  liveServer,
			code:    http.StatusBadRequest,
		},
		{
			// No profile_id (so no DB lookup) and no api_key: the handler answers
			// writeJSON{ok:false,error} with status 200 before TestConnection.
			// liveServer also has an empty llmCfg.APIKey, so no global key exists.
			name: "testLLM/no-api-key",
			req: func() *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/llm/test", strings.NewReader(`{}`))
			},
			handler: func(s *Server) http.HandlerFunc { return s.testLLM },
			server:  liveServer,
			code:    http.StatusOK,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := c.server()
			rec := httptest.NewRecorder()
			c.handler(s)(rec, c.req())
			if rec.Code != c.code {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, c.code, rec.Body.String())
			}
			decodeErrorField(t, rec.Body.Bytes())
		})
	}
}

// TestFallbackCommandParsing checks that rule-mode chat parsing
// (fallbackCommand) accepts the intent/hint triggers case-insensitively, strips
// only the keyword, and leaves free text alone. It is pure input handling, so it
// runs without a database.
func TestFallbackCommandParsing(t *testing.T) {
	cases := []struct {
		name, in, cmd, text string
	}{
		{"intent", "intent scan ports", "intent", "scan ports"},
		{"hint", "hint try admin:admin", "hint", "try admin:admin"},
		{"case-insensitive", "Intent check /admin", "intent", "check /admin"},
		{"no-space", "introspect the API", "", "introspect the API"},
		{"free-text", "what is the status now", "", "what is the status now"},
		{"status-empty", "   ", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd, text := fallbackCommand(c.in)
			if cmd != c.cmd || text != c.text {
				t.Fatalf("fallbackCommand(%q) = (%q, %q), want (%q, %q)", c.in, cmd, text, c.cmd, c.text)
			}
		})
	}
}
