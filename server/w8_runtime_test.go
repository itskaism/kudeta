// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmpool"
	sqlite "modernc.org/sqlite"
)

var w8RegisterSQLiteNowOnce sync.Once

func ensureW8SQLiteNow() {
	w8RegisterSQLiteNowOnce.Do(func() {
		_ = sqlite.RegisterScalarFunction("now", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			return time.Now().UTC().Format(time.RFC3339), nil
		})
	})
}

// newW8SQLiteDB opens a self-contained in-memory SQLite DB with the subset of
// tables used by Wave 8 runtime unit tests so every test executes without
// requiring an external PostgreSQL server.
func newW8SQLiteDB(t *testing.T) *db.DB {
	t.Helper()
	ensureW8SQLiteNow()
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })

	ddl := []string{
		`CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TIMESTAMP)`,
		`CREATE TABLE llm_usage(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ts TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			session_id TEXT,
			task_id TEXT,
			worker TEXT,
			model TEXT,
			profile_name TEXT,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read INTEGER NOT NULL DEFAULT 0,
			cache_write INTEGER NOT NULL DEFAULT 0,
			latency_ms INTEGER NOT NULL DEFAULT 0,
			is_error BOOLEAN NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE conversation_activities(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			conversation_id INTEGER NOT NULL,
			worker TEXT,
			kind TEXT,
			tool TEXT,
			tool_use_id TEXT,
			is_error BOOLEAN NOT NULL DEFAULT 0,
			summary TEXT,
			detail TEXT,
			input_tokens INTEGER,
			output_tokens INTEGER,
			cache_read_tokens INTEGER,
			cache_write_tokens INTEGER,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE agents(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			key TEXT UNIQUE NOT NULL,
			name TEXT NOT NULL,
			description TEXT,
			role TEXT NOT NULL,
			builtin BOOLEAN NOT NULL DEFAULT 1,
			enabled BOOLEAN NOT NULL DEFAULT 1,
			max_turns INTEGER NOT NULL DEFAULT 0,
			run_seconds INTEGER NOT NULL DEFAULT 600,
			web_search BOOLEAN NOT NULL DEFAULT 0,
			interactive_shell BOOLEAN NOT NULL DEFAULT 0,
			wrapup_prompt TEXT,
			wrapup_max_turns INTEGER NOT NULL DEFAULT 0,
			task_timeout_wrapup_prompt TEXT,
			task_timeout_wrapup_max_turns INTEGER NOT NULL DEFAULT 0,
			trigger_run_mode TEXT DEFAULT 'serial',
			trigger_merge_mode TEXT DEFAULT 'all',
			trigger_max_parallel INTEGER DEFAULT 5,
			llm_profile_id INTEGER,
			current_prompt_id INTEGER
		)`,
		`CREATE TABLE agent_prompts(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_id INTEGER NOT NULL,
			version INTEGER NOT NULL,
			template_text TEXT NOT NULL,
			note TEXT,
			updated_by TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE llm_profiles(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT UNIQUE NOT NULL,
			format TEXT NOT NULL,
			base_url TEXT,
			proxy TEXT,
			model TEXT NOT NULL,
			api_key TEXT,
			api_key_hint TEXT,
			rate_per_second REAL NOT NULL DEFAULT 0,
			rate_per_minute REAL NOT NULL DEFAULT 0,
			max_concurrency INTEGER NOT NULL DEFAULT 0,
			context_window_k INTEGER NOT NULL DEFAULT 0,
			reasoning_effort TEXT,
			is_default BOOLEAN NOT NULL DEFAULT 0,
			priority INTEGER NOT NULL DEFAULT 0,
			pool_exclude BOOLEAN NOT NULL DEFAULT 0,
			thinking_type TEXT,
			streaming BOOLEAN NOT NULL DEFAULT 1,
			max_tokens INTEGER NOT NULL DEFAULT 0,
			max_tokens_field TEXT,
			session_header_key TEXT,
			retry_connect_attempts INTEGER NOT NULL DEFAULT 0,
			retry_connect_interval_ms INTEGER NOT NULL DEFAULT 0,
			retry_empty_attempts INTEGER NOT NULL DEFAULT 0,
			retry_empty_interval_ms INTEGER NOT NULL DEFAULT 0,
			retry_stream_attempts INTEGER NOT NULL DEFAULT 0,
			retry_stream_interval_ms INTEGER NOT NULL DEFAULT 0,
			price_input_per_m REAL NOT NULL DEFAULT 0,
			price_output_per_m REAL NOT NULL DEFAULT 0,
			price_cache_read_per_m REAL NOT NULL DEFAULT 0,
			price_cache_write_per_m REAL NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE llm_oauth_accounts(
			profile_id INTEGER PRIMARY KEY,
			provider_id TEXT,
			auth_mode TEXT,
			email TEXT,
			account_id TEXT,
			access_token TEXT,
			refresh_token TEXT,
			expires_at TIMESTAMP
		)`,
	}
	for _, stmt := range ddl {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("sqlite ddl failed: %v", err)
		}
	}
	return &db.DB{DB: raw}
}

func insertSQLiteProfile(t *testing.T, pg *db.DB, name, format, baseURL, apiKey, model string, ratePerSec float64, winK int, effort string, isDefault bool) int64 {
	t.Helper()
	var id int64
	err := pg.QueryRow(`INSERT INTO llm_profiles(
		name, format, base_url, api_key, api_key_hint, model,
		rate_per_second, context_window_k, reasoning_effort, is_default, streaming
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,0) RETURNING id`,
		name, format, baseURL, apiKey, "****", model, ratePerSec, winK, effort, isDefault).Scan(&id)
	if err != nil {
		t.Fatalf("insert sqlite profile %s: %v", name, err)
	}
	return id
}

func TestW8RuntimeConversationProgressSkip(t *testing.T) {
	// 1. Pure filter check: progress is ephemeral and must never hit DB persistence.
	if shouldPersistConversationActivity(db.Activity{Kind: "progress", Summary: "chunk"}) {
		t.Fatal("progress activity must not be persisted in conversations")
	}
	for _, kind := range []string{"user", "text", "thinking", "tool_use", "tool_result", "result"} {
		if !shouldPersistConversationActivity(db.Activity{Kind: kind}) {
			t.Fatalf("non-progress kind %q should be persisted", kind)
		}
	}

	// 2. Real conversationActivityEmitter backed by SQLite skips progress rows
	// and persists text/result rows cleanly.
	pg := newW8SQLiteDB(t)
	s := &Server{m: &Manager{pg: pg}}
	emit := s.conversationActivityEmitter(42)
	emit(db.Activity{Worker: "auto", Kind: "progress", Tool: "Bash", ToolUseID: "tu_1", Summary: "chunk 1", Detail: "chunk 1\n"})
	emit(db.Activity{Worker: "auto", Kind: "progress", Tool: "Bash", ToolUseID: "tu_1", Summary: "chunk 2", Detail: "chunk 2\n"})
	emit(db.Activity{Worker: "auto", Kind: "text", Summary: "final answer", Detail: "final answer"})
	emit(db.Activity{Worker: "auto", Kind: "result", Summary: "done"})

	rows, err := pg.Query(`SELECT kind FROM conversation_activities WHERE conversation_id=$1 ORDER BY id`, 42)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, k)
	}
	wantKinds := []string{"text", "result"}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("persisted conv activity kinds=%v, want %v", kinds, wantKinds)
	}
}

func TestW8RuntimeCompactorPromptResetRoute(t *testing.T) {
	pg := newW8SQLiteDB(t)
	var agentID int64
	if err := pg.QueryRow(`INSERT INTO agents(key, name, role, builtin, enabled) VALUES ('compactor', 'Compactor', 'compactor', 1, 1) RETURNING id`).Scan(&agentID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.SavePrompt(agentID, "temporary custom compactor body", "w8 test", "test"); err != nil {
		t.Fatal(err)
	}

	s := &Server{m: &Manager{pg: pg}}
	req := httptest.NewRequest(http.MethodPost, "/api/agents/compactor/prompt/reset", nil)
	req.SetPathValue("key", "compactor")
	rec := httptest.NewRecorder()
	s.pgResetPrompt(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/agents/compactor/prompt/reset status=%d body=%s", rec.Code, rec.Body.String())
	}

	cur, err := pg.CurrentPrompt(agentID)
	if err != nil {
		t.Fatal(err)
	}
	want := agent.BuiltinPromptSeeds()["compactor"]
	if want == "" || cur != want {
		t.Fatalf("compactor prompt after reset did not match builtin seed (got len=%d want len=%d)", len(cur), len(want))
	}
}

func TestW8RuntimeUsageByWorkerRoleAggregation(t *testing.T) {
	// Empty input returns a non-nil slice.
	if got := aggregateRoleUsage(nil); got == nil || len(got) != 0 {
		t.Fatalf("aggregateRoleUsage(nil) = %#v, want empty non-nil slice", got)
	}

	workers := []db.WorkerUsage{
		{
			Worker: "worker:Worker-1", Role: "worker", Calls: 3, AvgLatencyMs: 100,
			InputTokens: 600, OutputTokens: 100, CacheReadTokens: 200, CacheWriteTokens: 50,
		},
		{
			Worker: "worker:Worker-2", Role: "", Calls: 1, AvgLatencyMs: 500,
			InputTokens: 200, OutputTokens: 100, CacheReadTokens: 80, CacheWriteTokens: 20,
		},
		{
			Worker: "beta", Role: "beta", Calls: 2, AvgLatencyMs: 150,
			InputTokens: 300, OutputTokens: 200, CacheReadTokens: 10, CacheWriteTokens: 5,
		},
		{
			Worker: "alpha", Role: "alpha", Calls: 1, AvgLatencyMs: 90,
			InputTokens: 400, OutputTokens: 100, CacheReadTokens: 0, CacheWriteTokens: 0,
		},
		{
			Worker: "(unknown)", Role: "", Calls: 1, AvgLatencyMs: 50,
			InputTokens: 10, OutputTokens: 5,
		},
	}

	got := aggregateRoleUsage(workers)
	if len(got) != 4 {
		t.Fatalf("len(by_role)=%d, want 4 (%+v)", len(got), got)
	}

	// Order: worker (1000) > alpha (500) > beta (500, alphabetical tie-break) > (unknown) (15).
	wantOrder := []string{"worker", "alpha", "beta", "(unknown)"}
	for i, wantRole := range wantOrder {
		if got[i].Role != wantRole {
			t.Fatalf("role[%d]=%q, want %q (all=%+v)", i, got[i].Role, wantRole, got)
		}
	}

	// Weighted avg latency for worker: (3*100 + 1*500) / 4 = 200.
	w := got[0]
	if w.Calls != 4 || w.AvgLatencyMs != 200 || w.InputTokens != 800 || w.OutputTokens != 200 || w.CacheReadTokens != 280 || w.CacheWriteTokens != 70 {
		t.Fatalf("unexpected aggregated worker role: %+v", w)
	}

	// Optional PostgreSQL parity subtest when KUDETA_PG_DSN is configured.
	if os.Getenv("KUDETA_PG_DSN") != "" {
		t.Run("postgres_parity", func(t *testing.T) {
			m, s := newTestServer(t)
			task, err := m.CreateTask("w8 breakdown parity", "verify single-scan breakdown", nil, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

			for _, rec := range []struct {
				worker  string
				in, out int
				cr, cw  int
				lat     int
			}{
				{"worker:Worker-1", 500, 100, 200, 50, 100},
				{"worker:Worker-1", 500, 100, 200, 0, 200},
				{"worker:Worker-2", 400, 100, 100, 25, 450},
				{"planner", 900, 200, 300, 0, 300},
			} {
				if _, err := m.pg.Exec(`INSERT INTO llm_usage(task_id, exploration_id, worker, model, profile_name, input_tokens, output_tokens, cache_read, cache_write, latency_ms, status)
VALUES ($1, $2, $3, 'test-model', 'test-prof', $4, $5, $6, $7, $8, 'ok')`,
					task.ID, task.ExpID, rec.worker, rec.in, rec.out, rec.cr, rec.cw, rec.lat); err != nil {
					t.Fatal(err)
				}
			}

			wantRoles, err := m.pg.UsageByRole(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/usage-breakdown", nil)
			req.SetPathValue("id", task.ID)
			rec := httptest.NewRecorder()
			s.getTaskUsageBreakdown(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET usage-breakdown status=%d body=%s", rec.Code, rec.Body.String())
			}
			var resp taskUsageBreakdownResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(resp.ByRole, wantRoles) {
				t.Fatalf("by_role=%+v, want %+v", resp.ByRole, wantRoles)
			}
		})
	}
}

func TestW8RuntimeContextWindowAndCacheWarmTelemetry(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	// 1. cache_warm_remaining_seconds MUST be 0 when both cache_read and cache_write are 0,
	// even when LastInputTokens > 0 and LastLLMAt is seconds ago.
	noCacheResp := buildTaskUsageBreakdown("88", nil, nil, &db.TaskLLMTelemetry{
		LastInputTokens: 45000,
		LastCacheRead:   0,
		LastCacheWrite:  0,
		LastLLMAt:       now.Add(-15 * time.Second),
	}, 200000, now)
	if noCacheResp.CacheWarmRemainingSeconds != 0 {
		t.Fatalf("expected 0 warm seconds without cache read/write, got %d", noCacheResp.CacheWarmRemainingSeconds)
	}

	// Cache write alone or cache read alone keeps the warm countdown active.
	writeOnly := buildTaskUsageBreakdown("88", nil, nil, &db.TaskLLMTelemetry{
		LastInputTokens: 45000,
		LastCacheWrite:  4000,
		LastLLMAt:       now.Add(-100 * time.Second),
	}, 200000, now)
	if writeOnly.CacheWarmRemainingSeconds != 200 {
		t.Fatalf("cache_write warm seconds=%d, want 200", writeOnly.CacheWarmRemainingSeconds)
	}
	readOnly := buildTaskUsageBreakdown("88", nil, nil, &db.TaskLLMTelemetry{
		LastInputTokens: 45000,
		LastCacheRead:   4000,
		LastLLMAt:       now.Add(-60 * time.Second),
	}, 200000, now)
	if readOnly.CacheWarmRemainingSeconds != 240 {
		t.Fatalf("cache_read warm seconds=%d, want 240", readOnly.CacheWarmRemainingSeconds)
	}

	// 2. Clamping matches agent.Config.CompactionWindow(): 0 -> 200K, [32K, 1M].
	for inK, want := range map[int]int{
		-10:  200000,
		0:    200000,
		16:   32000,
		32:   32000,
		128:  128000,
		1000: 1000000,
		2500: 1000000,
	} {
		if got := normalizeContextWindowTokens(inK); got != want {
			t.Errorf("normalizeContextWindowTokens(%d)=%d, want %d", inK, got, want)
		}
	}

	// 3. SQLite-backed taskContextWindowTokens precedence:
	// LastProfileName > task pinned/chain profile (0 => 200K, NOT global 1M) > global llmCfg.
	pg := newW8SQLiteDB(t)
	s := &Server{
		m:      &Manager{pg: pg, tasks: map[string]*Task{}},
		llmCfg: agent.Config{ContextWindowK: 1000}, // global 1M
		llmOn:  true,
	}

	pinnedZeroID := insertSQLiteProfile(t, pg, "w8-pin-zero", "openai", "http://127.0.0.1:1", "dummy", "gpt-test", 0, 0, "", false)
	pinnedLowID := insertSQLiteProfile(t, pg, "w8-pin-low", "openai", "http://127.0.0.1:1", "dummy", "gpt-test", 0, 16, "", false)
	pinnedHighID := insertSQLiteProfile(t, pg, "w8-pin-high", "openai", "http://127.0.0.1:1", "dummy", "gpt-test", 0, 2000, "", false)
	_ = insertSQLiteProfile(t, pg, "w8-tel-128k", "openai", "http://127.0.0.1:1", "dummy", "gpt-test", 0, 128, "", false)
	_ = insertSQLiteProfile(t, pg, "w8-tel-zero", "openai", "http://127.0.0.1:1", "dummy", "gpt-test", 0, 0, "", false)

	// Pinned profile with ContextWindowK==0 MUST return 200K, NOT global 1M.
	taskZero := &Task{ID: "901", LLMProfileID: &pinnedZeroID, ActiveLLMProfileID: &pinnedZeroID}
	if got := s.taskContextWindowTokens(taskZero, nil); got != 200000 {
		t.Fatalf("pinned ContextWindowK=0 got %d, want 200000 (must not fall through to global 1M)", got)
	}

	// Pinned profiles clamp to [32K, 1M].
	taskLow := &Task{ID: "902", LLMProfileID: &pinnedLowID, ActiveLLMProfileID: &pinnedLowID}
	if got := s.taskContextWindowTokens(taskLow, nil); got != 32000 {
		t.Fatalf("pinned ContextWindowK=16 got %d, want 32000", got)
	}
	taskHigh := &Task{ID: "903", LLMProfileID: &pinnedHighID, ActiveLLMProfileID: &pinnedHighID}
	if got := s.taskContextWindowTokens(taskHigh, nil); got != 1000000 {
		t.Fatalf("pinned ContextWindowK=2000 got %d, want 1000000", got)
	}

	// Telemetry LastProfileName wins over pinned profile and global config.
	if got := s.taskContextWindowTokens(taskHigh, &db.TaskLLMTelemetry{LastProfileName: "w8-tel-128k"}); got != 128000 {
		t.Fatalf("telemetry LastProfileName 128k got %d, want 128000", got)
	}
	if got := s.taskContextWindowTokens(taskHigh, &db.TaskLLMTelemetry{LastProfileName: "w8-tel-zero"}); got != 200000 {
		t.Fatalf("telemetry LastProfileName 0k got %d, want 200000", got)
	}

	// Unknown telemetry profile falls back to pinned profile cleanly.
	if got := s.taskContextWindowTokens(taskZero, &db.TaskLLMTelemetry{LastProfileName: "deleted-prof"}); got != 200000 {
		t.Fatalf("unknown LastProfileName fallback got %d, want 200000", got)
	}

	// Unpinned task falls back to global s.llmCfg (1M).
	taskUnpinned := &Task{ID: "904"}
	if got := s.taskContextWindowTokens(taskUnpinned, nil); got != 1000000 {
		t.Fatalf("unpinned task fallback got %d, want 1000000", got)
	}
}

func TestW8RuntimeApplyLLMReusesCachedTransportAndLimiter(t *testing.T) {
	pg := newW8SQLiteDB(t)
	s := &Server{
		m:              &Manager{dir: t.TempDir(), pg: pg, tasks: map[string]*Task{}},
		provByProfile:  map[int64]*provEntry{},
		profChatAgents: map[int64]*agent.ChatAgent{},
		taskAgents:     map[string]*taskAgentBundle{},
	}
	t.Cleanup(func() { s.invalidateProfileAgents() })

	profID := insertSQLiteProfile(t, pg, "w8-apply-cache", "openai", "http://127.0.0.1:1", "cache-check-key", "gpt-cache", 1.5, 200, "", true)

	rowCfg, ok := s.loadProfileConfig(profID)
	if !ok || rowCfg.ProfileID != profID {
		t.Fatalf("loadProfileConfig(%d) ok=%v ProfileID=%d, want %d", profID, ok, rowCfg.ProfileID, profID)
	}
	loadedCfg, ok := s.loadLLMConfig()
	if !ok || loadedCfg.ProfileID != profID {
		t.Fatalf("loadLLMConfig() ok=%v ProfileID=%d, want %d", ok, loadedCfg.ProfileID, profID)
	}
	if !rowCfg.SameEndpoint(loadedCfg) {
		t.Fatal("loadProfileConfig and loadLLMConfig must satisfy SameEndpoint")
	}

	if err := s.applyLLM(loadedCfg); err != nil {
		t.Fatalf("initial applyLLM: %v", err)
	}
	cachedProv, cachedCfg, ok := s.providerForProfile(profID)
	if !ok || cachedCfg.ProfileID != profID {
		t.Fatalf("providerForProfile(%d) ok=%v ProfileID=%d", profID, ok, cachedCfg.ProfileID)
	}
	cachedSR := unwrapSharedProviderResources(cachedProv)
	if cachedSR == nil || cachedSR.SharedTransport() == nil || cachedSR.SharedRateLimiter() == nil {
		t.Fatal("cached profile provider missing transport or rate limiter")
	}

	checkShared := func(stage string) {
		t.Helper()
		s.cfgMu.Lock()
		direct := s.llmDirect
		curCfg := s.llmCfg
		s.cfgMu.Unlock()
		if curCfg.ProfileID != profID {
			t.Fatalf("%s: llmCfg.ProfileID=%d, want %d", stage, curCfg.ProfileID, profID)
		}
		sr := unwrapSharedProviderResources(direct)
		if sr == nil {
			t.Fatalf("%s: llmDirect missing sharedProviderResources", stage)
		}
		if sr.SharedTransport() != cachedSR.SharedTransport() {
			t.Fatalf("%s: applyLLM allocated duplicate http.Transport", stage)
		}
		if sr.SharedRateLimiter() != cachedSR.SharedRateLimiter() {
			t.Fatalf("%s: applyLLM allocated duplicate RateLimiter", stage)
		}
	}

	checkShared("initial")

	// Simulate PUT /api/agents/{key}/config and PUT /api/settings calling applyLLM(s.llmCfg).
	for i := 1; i <= 3; i++ {
		s.cfgMu.Lock()
		cur := s.llmCfg
		s.cfgMu.Unlock()
		if err := s.applyLLM(cur); err != nil {
			t.Fatalf("re-applyLLM #%d: %v", i, err)
		}
		checkShared(fmt.Sprintf("re-apply #%d", i))
	}

	// Even a caller passing ProfileID==0 with matching endpoint hits the cache.
	zeroIDCfg := loadedCfg
	zeroIDCfg.ProfileID = 0
	if err := s.applyLLM(zeroIDCfg); err != nil {
		t.Fatalf("zero-id applyLLM: %v", err)
	}
	checkShared("zero-id")
}

func TestW8RuntimeFailoverEffortPreservation(t *testing.T) {
	ClearEffortProviderCache()
	t.Cleanup(ClearEffortProviderCache)

	var mu sync.Mutex
	var headEfforts []string
	var backupEfforts []string

	var headFail atomic.Bool
	headSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		eff, _ := body["reasoning_effort"].(string)
		headEfforts = append(headEfforts, eff)
		mu.Unlock()
		if headFail.Load() {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient quota balance"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"head-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer headSrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		eff, _ := body["reasoning_effort"].(string)
		backupEfforts = append(backupEfforts, eff)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"backup-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer backupSrv.Close()

	// Part A: llmpool failover with roleDefault=true keeps head's explicit "high"
	// while applying role default "low" to an unset failover successor.
	headCfg := agent.Config{
		ProfileID:       810,
		Format:          llm.FormatOpenAI,
		BaseURL:         headSrv.URL,
		APIKey:          "head-key",
		Model:           "gpt-head",
		ReasoningEffort: "high",
		Retry:           agent.RetryConfig{ConnectAttempts: -1},
	}
	backupCfg := agent.Config{
		ProfileID: 820,
		Format:    llm.FormatOpenAI,
		BaseURL:   backupSrv.URL,
		APIKey:    "backup-key",
		Model:     "gpt-backup",
		Retry:     agent.RetryConfig{ConnectAttempts: -1},
	}
	headProv, err := headCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	backupProv, err := backupCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	reg := llmpool.NewRegistry(nil, nil)
	basePool := llmpool.New([]*llmpool.Member{
		{ID: 810, Name: "head", Model: "gpt-head", Format: "openai", Rank: llmpool.RankActive, Prov: headProv},
		{ID: 820, Name: "backup", Model: "gpt-backup", Format: "openai", Rank: 1, Prov: backupProv},
	}, reg)

	memberLoader := func(id int64) (agent.Config, bool) {
		if id == 820 {
			return backupCfg, true
		}
		return agent.Config{}, false
	}
	derivedPool := applyEffortOverrideInternalMode(basePool, headCfg, "low", true, reg, memberLoader, nil)

	if _, _, _, err := derivedPool.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("one")}}); err != nil {
		t.Fatalf("pool head call failed: %v", err)
	}
	headFail.Store(true)
	if _, _, _, err := derivedPool.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("two")}}); err != nil {
		t.Fatalf("pool failover call failed: %v", err)
	}

	mu.Lock()
	if !slices.Equal(headEfforts, []string{"high", "high"}) {
		t.Fatalf("pool head efforts=%v, want [high high]", headEfforts)
	}
	if !slices.Equal(backupEfforts, []string{"low"}) {
		t.Fatalf("pool backup efforts=%v, want [low]", backupEfforts)
	}
	headEfforts = nil
	backupEfforts = nil
	mu.Unlock()

	// Part B: taskLLMRuntime with SQLite profiles tests head explicit "high",
	// rotated pin to unset backup receiving role default "medium", and explicit override "low".
	pg := newW8SQLiteDB(t)
	pHeadID := insertSQLiteProfile(t, pg, "w8-chain-head", "openai", headSrv.URL, "head-key", "gpt-head", 0, 200, "high", true)
	pBackupID := insertSQLiteProfile(t, pg, "w8-chain-backup", "openai", backupSrv.URL, "backup-key", "gpt-backup", 0, 200, "", false)

	task := &Task{
		ID:                 "777",
		LLMProfileID:       &pHeadID,
		ActiveLLMProfileID: &pHeadID,
		LLMProfileIDs:      []int64{pHeadID, pBackupID},
	}
	s := &Server{
		m:              &Manager{dir: t.TempDir(), pg: pg, tasks: map[string]*Task{"777": task}},
		provByProfile:  map[int64]*provEntry{},
		profChatAgents: map[int64]*agent.ChatAgent{},
		taskAgents:     map[string]*taskAgentBundle{},
	}
	t.Cleanup(func() { s.invalidateProfileAgents() })

	rt := &taskLLMRuntime{s: s, taskID: "777", agentKey: "worker"}
	roleCtx := agent.WithRoleDefaultEffort(context.Background(), "medium")

	// 1. Head keeps explicit "high".
	headFail.Store(false)
	if _, _, _, err := rt.Complete(roleCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("head")}}); err != nil {
		t.Fatalf("chain head complete: %v", err)
	}
	// 2. Rotated pin to unset backup receives worker role default "medium".
	pinCtx := withLLMProfilePin(roleCtx, pBackupID)
	if _, _, _, err := rt.Complete(pinCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("rotated-pin")}}); err != nil {
		t.Fatalf("rotated pin complete: %v", err)
	}
	// 3. Simulated failover advancing active profile to unset backup receives worker role default "medium".
	task.setLLMState(&pHeadID, &pBackupID, []int64{pHeadID, pBackupID}, 2, "failed_over", "quota")
	if _, _, _, err := rt.Complete(roleCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("failover")}}); err != nil {
		t.Fatalf("failover complete: %v", err)
	}
	// 4. Explicit override wins on backup too.
	if _, _, _, err := rt.Complete(agent.WithReasoningEffort(roleCtx, "low"), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("explicit")}}); err != nil {
		t.Fatalf("explicit override complete: %v", err)
	}

	mu.Lock()
	gotHead := append([]string(nil), headEfforts...)
	gotBackup := append([]string(nil), backupEfforts...)
	mu.Unlock()
	if !slices.Equal(gotHead, []string{"high"}) {
		t.Fatalf("chain head efforts=%v, want [high]", gotHead)
	}
	if !slices.Equal(gotBackup, []string{"medium", "medium", "low"}) {
		t.Fatalf("chain backup efforts=%v, want [medium medium low]", gotBackup)
	}
}

func TestW8RuntimeMigrationFlagAndCatalogDigest(t *testing.T) {
	// Part A: reseedPromptDefault MUST NOT set the migration flag when the DB
	// lookup fails or when the agent row is absent.
	ensureW8SQLiteNow()
	brokenRaw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = brokenRaw.Close() })
	if _, err := brokenRaw.Exec(`CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	brokenServer := &Server{m: &Manager{pg: &db.DB{DB: brokenRaw}}}
	brokenServer.reseedPromptDefault("w8_reseed_err_flag", "goals", "error test")
	if v, ok, _ := brokenServer.m.pg.GetSetting("w8_reseed_err_flag"); ok || v == "true" {
		t.Fatalf("reseedPromptDefault set flag despite agents lookup error: ok=%v v=%q", ok, v)
	}

	// Missing agent row leaves the flag unset; once the agent exists, reseed succeeds and sets the flag.
	pg := newW8SQLiteDB(t)
	okServer := &Server{m: &Manager{pg: pg}}
	okServer.reseedPromptDefault("w8_reseed_ok_flag", "goals", "missing then present")
	if v, ok, _ := pg.GetSetting("w8_reseed_ok_flag"); ok || v == "true" {
		t.Fatalf("reseedPromptDefault set flag when agent was missing: ok=%v v=%q", ok, v)
	}

	var goalsID int64
	if err := pg.QueryRow(`INSERT INTO agents(key, name, role, builtin, enabled) VALUES ('goals', 'Goals', 'goals', 1, 1) RETURNING id`).Scan(&goalsID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.SavePrompt(goalsID, "stale goals prompt", "old", "test"); err != nil {
		t.Fatal(err)
	}
	okServer.reseedPromptDefault("w8_reseed_ok_flag", "goals", "missing then present")
	if v, ok, _ := pg.GetSetting("w8_reseed_ok_flag"); !ok || v != "true" {
		t.Fatalf("reseedPromptDefault did not set flag after successful refresh: ok=%v v=%q", ok, v)
	}
	if cur, err := pg.CurrentPrompt(goalsID); err != nil || cur != agent.BuiltinPromptSeeds()["goals"] {
		t.Fatalf("goals prompt not refreshed after retry: err=%v len=%d", err, len(cur))
	}

	// Part B: catalogSeedDigest is deterministic and covers runtime tool seeds & default bindings.
	d1 := okServer.catalogSeedDigest()
	d2 := okServer.catalogSeedDigest()
	if len(d1) != 64 || d1 != d2 {
		t.Fatalf("catalogSeedDigest non-deterministic: %q vs %q", d1, d2)
	}
	if len(agent.RuntimeBuiltinToolSeeds()) == 0 {
		t.Fatal("expected non-empty RuntimeBuiltinToolSeeds")
	}
	if !slices.Contains(defaultPlatformToolAgents("ask_operator"), "worker") {
		t.Fatal("defaultPlatformToolAgents(ask_operator) missing worker")
	}
	if !slices.Contains(defaultOrchestrationToolAgents("bind_finding_traffic"), "reporter") {
		t.Fatal("defaultOrchestrationToolAgents(bind_finding_traffic) missing reporter")
	}
	if !slices.Contains(defaultTrafficToolAgents("traffic_passive_scan"), "planner") {
		t.Fatal("defaultTrafficToolAgents(traffic_passive_scan) missing planner")
	}
	if !slices.Contains(defaultRetestToolAgents("finish_retest"), db.FindingRetestAgentKey) {
		t.Fatal("defaultRetestToolAgents missing retester")
	}

	// Optional PostgreSQL subtest for auto report_finding unbind migration.
	if os.Getenv("KUDETA_PG_DSN") != "" {
		t.Run("postgres_auto_unbind", func(t *testing.T) {
			m, s := newTestServer(t)
			s.seedCatalog(buildDomainReg(m.Assets()))
			if err := m.pg.AddAgentToToolBinding("auto", []string{"report_finding"}); err != nil {
				t.Fatal(err)
			}
			_, _ = m.pg.Exec(`DELETE FROM settings WHERE key='auto_report_finding_unbind_v1'`)
			t.Cleanup(func() {
				_ = m.pg.RemoveAgentFromTool("auto", "report_finding")
			})

			s.runOrchestrationMigrations()
			row, err := m.pg.GetTool("report_finding")
			if err != nil || row == nil {
				t.Fatalf("report_finding row missing: %v", err)
			}
			if slices.Contains(row.Agents, "auto") {
				t.Fatalf("auto still bound to report_finding after migrations: %v", row.Agents)
			}
			if v, _, _ := m.pg.GetSetting("auto_report_finding_unbind_v1"); v != "true" {
				t.Fatalf("auto_report_finding_unbind_v1=%q, want true", v)
			}
		})
	}
}

func TestW8RuntimeOOBControlPlaneBlock(t *testing.T) {
	origLookup := boundaryPeerLookup
	t.Cleanup(func() {
		boundaryPeerLookup = origLookup
		invalidateControlPlanePeersCache()
	})
	invalidateControlPlanePeersCache()

	boundaryPeerLookup = func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "edge":
			return []net.IP{net.ParseIP("172.20.0.2")}, nil
		case "oob":
			return []net.IP{net.ParseIP("172.20.0.6"), net.ParseIP("93.184.216.99")}, nil
		case "custom-oob.internal":
			return []net.IP{net.ParseIP("172.20.0.7")}, nil
		default:
			return nil, fmt.Errorf("nxdomain: %s", host)
		}
	}

	t.Setenv("OOB_HOST", "")
	peers := resolveControlPlanePeers(context.Background())
	if _, ok := peers[netip.MustParseAddr("172.20.0.6")]; !ok {
		t.Fatal("expected resolved oob private IP 172.20.0.6 in control-plane peers")
	}
	if _, ok := peers[netip.MustParseAddr("93.184.216.99")]; ok {
		t.Fatal("public IP returned for oob must not enter control-plane peer set")
	}

	for _, addr := range []string{
		"oob:8443",
		"oob:443",
		"oob:80",
		"172.20.0.6:8443",
		"[::ffff:172.20.0.6]:8443",
		"172.20.0.6:443",
		"172.20.0.2:8443",
	} {
		if !isControlPlaneDestination(addr, peers) {
			t.Errorf("expected control-plane OOB destination %q to be blocked", addr)
		}
	}
	if !isBlockedPublicHost("oob") {
		t.Error("expected isBlockedPublicHost(oob) to be true")
	}

	// Non-peer private lab targets and public hosts on 8443 stay allowed.
	for _, addr := range []string{
		"10.10.10.50:8443",
		"172.20.0.99:8443",
		"93.184.216.99:8443",
	} {
		if isControlPlaneDestination(addr, peers) {
			t.Errorf("expected non-peer destination %q to stay allowed", addr)
		}
	}

	// Optional OOB_HOST env hostname refreshes cache and blocks both hostname and resolved IP.
	t.Setenv("OOB_HOST", "https://custom-oob.internal:8443/api")
	peersCustom := resolveControlPlanePeers(context.Background())
	if _, ok := peersCustom[netip.MustParseAddr("172.20.0.7")]; !ok {
		t.Fatal("expected OOB_HOST resolved IP 172.20.0.7 in control-plane peers")
	}
	for _, addr := range []string{"custom-oob.internal:8443", "172.20.0.7:8443", "172.20.0.7:443"} {
		if !isControlPlaneDestination(addr, peersCustom) {
			t.Errorf("expected OOB_HOST destination %q to be blocked", addr)
		}
	}
	if !isBlockedPublicHost("custom-oob.internal") {
		t.Error("expected isBlockedPublicHost(custom-oob.internal) to be true")
	}

	// Literal private IP in OOB_HOST is also added directly to control-plane peers.
	t.Setenv("OOB_HOST", "172.20.0.8:8443")
	peersLiteral := resolveControlPlanePeers(context.Background())
	if _, ok := peersLiteral[netip.MustParseAddr("172.20.0.8")]; !ok {
		t.Fatal("expected literal private OOB_HOST IP 172.20.0.8 in control-plane peers")
	}
	if !isControlPlaneDestination("172.20.0.8:8443", peersLiteral) {
		t.Error("expected literal OOB_HOST IP 172.20.0.8:8443 to be blocked")
	}

	if got := normalizePeerHostname("  OOB.Internal.:8443 "); got != "oob.internal" {
		t.Fatalf("normalizePeerHostname=%q, want oob.internal", got)
	}
	if !strings.Contains(strings.Join(controlPlanePeerHostnames(), ","), "oob") {
		t.Fatal("controlPlanePeerHostnames missing oob")
	}
}
