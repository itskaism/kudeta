// SPDX-License-Identifier: AGPL-3.0-or-later
// Regression guard that the responses served from server.go stay Korean.

package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestServerErrorConstantsLocalized asserts that every user-facing response
// constant is Korean. Format strings are additionally checked through real
// formatting, so substituted values cannot silently break the Hangul text.
func TestServerErrorConstantsLocalized(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		plain := map[string]string{
			"intent_control":        errTaskDeletingIntentControl,
			"intent_rerun":          errTaskDeletingIntentRerun,
			"intent_not_rerunnable": errIntentNotRerunnable,
			"source_invalid":        errCreateTaskSourceInvalid,
			"intercept_rules":       errCreateTaskInterceptRules,
			"category_invalid":      errCreateTaskCategoryInvalid,
			"company_invalid":       errCreateTaskCompanyInvalid,
			"llm_profile_invalid":   errLLMProfileInvalid,
			"asset_store_disabled":  errAssetStoreDisabled,
			"asset_id_required":     errAssetIDRequired,
			"python_not_detected":   errPythonNotDetected,
			"notify_base_url":       errNotifyBaseURLScheme,
			"notify_digest":         errNotifyDigestRange,
			"new_session":           errTaskDeletingNewSession,
			"new_message":           errTaskDeletingNewMessage,
			"main_agent_busy":       errMainAgentBusy,
			// Responses that never pass through writeErr.
			"chat_no_profile":       errChatNoLLMProfile,
			"chat_no_active":        errChatNoActiveLLMProfile,
			"chat_not_ready":        errChatLLMNotReady,
			"llm_test_no_api_key":   errLLMTestNoAPIKey,
			"web_search_no_results": errWebSearchProbeNoResults,
			// The rule-mode chat confirmations; the input text is appended.
			"fallback_intent": fallbackIntentInjected,
			"fallback_hint":   fallbackHintRecorded,
		}
		for label, msg := range plain {
			assertKoreanError(t, label, msg)
		}
	})

	t.Run("formatted", func(t *testing.T) {
		formatted := map[string]string{
			"source_limit":     fmt.Sprintf(errCreateTaskSourceLimit, 8),
			"source_not_found": fmt.Sprintf(errCreateTaskSourceNotFound, 999),
			"company_limit":    fmt.Sprintf(errCreateTaskCompanyLimit, 32),
			"llm_profile_404":  fmt.Sprintf(errLLMProfileNotFound, 7),
			// Rule-mode status summary (assets, pending intents, confirmed findings).
			"fallback_status": fmt.Sprintf(fallbackChatStatus, 3, 2, 1),
		}
		for label, msg := range formatted {
			assertKoreanError(t, label, msg)
		}
	})
}

// taskRequest builds a request with the wildcard path values the mux normally
// populates for /api/tasks/{id}/... routes.
func taskRequest(method, target string, body io.Reader, values map[string]string) *http.Request {
	r := httptest.NewRequest(method, target, body)
	for k, v := range values {
		r.SetPathValue(k, v)
	}
	return r
}

// TestServerHandlersResponsesLocalized follows handler paths that finish without
// a database and inspects the actual HTTP body, proving the constants are wired
// into responses. Reverting a constant to Chinese breaks this test. Paths that
// need a DB, engine or asset store are pinned by the constant assertions above.
func TestServerHandlersResponsesLocalized(t *testing.T) {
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
		want    string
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
			want:    errTaskDeletingIntentControl,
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
			want:    errTaskDeletingIntentRerun,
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
			want:    errTaskDeletingIntentRerun,
		},
		{
			name: "createTask/source-limit",
			req: func() *http.Request {
				// MaxTaskSourceCount=8, so nine entries exceed the cap before the loop.
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"목표","source_task_ids":["1","2","3","4","5","6","7","8","9"]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
			want:    fmt.Sprintf(errCreateTaskSourceLimit, 8),
		},
		{
			name: "createTask/source-invalid",
			req: func() *http.Request {
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"목표","source_task_ids":["abc"]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
			want:    errCreateTaskSourceInvalid,
		},
		{
			name: "createTask/source-not-found",
			req: func() *http.Request {
				// 999 is absent from the task map, so the lookup fails before the DB.
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"목표","source_task_ids":["999"]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
			want:    fmt.Sprintf(errCreateTaskSourceNotFound, 999),
		},
		{
			name: "createTask/company-limit",
			req: func() *http.Request {
				// MaxTaskCompanyCount=32, so 33 ids trip NormalizeTaskCompanyIDs.
				ids := make([]string, 33)
				for i := range ids {
					ids[i] = fmt.Sprintf("%d", i+1)
				}
				body := `{"goal":"목표","company_ids":[` + strings.Join(ids, ",") + `]}`
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(body), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
			want:    fmt.Sprintf(errCreateTaskCompanyLimit, 32),
		},
		{
			name: "createTask/llm-profile-invalid",
			req: func() *http.Request {
				// llm_profile_ids:[0] makes validateTaskProfileIDs fail before loadProfileConfig.
				return taskRequest(http.MethodPost, "/api/tasks", strings.NewReader(
					`{"goal":"목표","llm_profile_ids":[0]}`), nil)
			},
			handler: func(s *Server) http.HandlerFunc { return s.createTask },
			server:  liveServer,
			code:    http.StatusBadRequest,
			want:    errLLMProfileInvalid,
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
			want:    errAssetStoreDisabled,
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
			want:    errAssetIDRequired,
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
			want:    errLLMTestNoAPIKey,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := c.server()
			rec := httptest.NewRecorder()
			c.handler(s)(rec, c.req())
			if rec.Code != c.code {
				t.Fatalf("상태 코드 = %d, 기대 = %d (본문 %q)", rec.Code, c.code, rec.Body.String())
			}
			got := decodeErrorField(t, rec.Body.Bytes())
			if got != c.want {
				t.Fatalf("응답 문구 = %q, 기대 = %q", got, c.want)
			}
			assertKoreanError(t, c.name, got)
		})
	}
}

// TestChatUnavailableReasonLocalized pins the "not ready" reason returned by
// chatUnavailableReason when there is no database. The other two reasons need a
// PostgreSQL handle and are pinned by the constant assertions above.
func TestChatUnavailableReasonLocalized(t *testing.T) {
	s := &Server{m: &Manager{}} // m.pg == nil → the third return path
	got := s.chatUnavailableReason()
	if got != errChatLLMNotReady {
		t.Fatalf("chatUnavailableReason() = %q, 기대 = %q", got, errChatLLMNotReady)
	}
	assertKoreanError(t, "chat_not_ready", got)
}

// TestFallbackCommandParsing checks that rule-mode chat parsing
// (fallbackCommand) understands the Korean intent/hint aliases while still
// accepting the legacy Chinese and English triggers, and strips only the
// keyword. It is pure input handling, so it runs without a database.
func TestFallbackCommandParsing(t *testing.T) {
	cases := []struct {
		name, in, cmd, text string
	}{
		{"korean-intent", "의도 SQLi 주입점 먼저 확인", "intent", "SQLi 주입점 먼저 확인"},
		{"korean-hint", "힌트 로그인 폼부터 보라", "hint", "로그인 폼부터 보라"},
		{"chinese-intent", "意图 扫描端口", "intent", "扫描端口"}, // legacy compatibility
		{"chinese-hint", "提示 看登录", "hint", "看登录"},       // legacy compatibility
		{"english-intent", "intent scan ports", "intent", "scan ports"},
		{"english-hint", "hint try admin:admin", "hint", "try admin:admin"},
		{"status-korean", "지금 상황 알려줘", "", "지금 상황 알려줘"},
		{"status-empty", "   ", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd, text := fallbackCommand(c.in)
			if cmd != c.cmd || text != c.text {
				t.Fatalf("fallbackCommand(%q) = (%q, %q), 기대 = (%q, %q)", c.in, cmd, text, c.cmd, c.text)
			}
		})
	}
}
