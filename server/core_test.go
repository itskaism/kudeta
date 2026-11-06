// SPDX-License-Identifier: AGPL-3.0-or-later
// HTTP-level lifecycle coverage for PostgreSQL-backed tasks and their cascade.

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

// muxCaller drives authenticated JSON requests through a live test mux and is
// shared by the PostgreSQL-backed HTTP tests in this package.
type muxCaller struct {
	t     *testing.T
	h     http.Handler
	token string
}

// do sends one request, decodes an object body (empty on non-object answers) and
// reports the status with the decoded body.
func (c muxCaller) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r *http.Request
	if body != nil {
		raw, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(raw))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, r)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// doRetry repeats a call while the server answers 5xx, because parallel test
// packages can collide on the shared database.
func (c muxCaller) doRetry(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var code int
	var out map[string]any
	for range 5 {
		code, out = c.do(method, path, body)
		if code < 500 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	return code, out
}

// newLifecycleServer starts a manager and a server sharing one temporary data
// directory. It skips when PostgreSQL is not reachable.
func newLifecycleServer(t *testing.T) (*Manager, *Server) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })
	baseline := map[string]bool{}
	for _, task := range m.List() {
		baseline[task.ID] = true
	}
	td := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, td, td, td)
	t.Cleanup(func() {
		cancel()
		for _, task := range m.List() {
			s.engine.StopTask(task.ID)
		}
		s.archiveWG.Wait()
		if s.side != nil {
			<-s.side.done
		}
		for _, task := range m.List() {
			if !baseline[task.ID] {
				_, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
			}
		}
	})
	return m, s
}

// TestCoreTaskLifecyclePG walks task creation, goal seeding, listing, stats and
// the delete cascade through the real HTTP mux.
func TestCoreTaskLifecyclePG(t *testing.T) {
	m, s := newLifecycleServer(t)
	tok, err := authTestToken(s)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	call := muxCaller{t: t, h: s.Handler(), token: tok}

	var id string
	var expID int64

	t.Run("createTask", func(t *testing.T) {
		code, out := call.doRetry("POST", "/api/tasks", map[string]string{
			"description": "smoke",
			"goal":        "Probe the lab target at http://127.0.0.1:9/v1 for unauthenticated data exposure; record one record as evidence and stop.",
		})
		if code != 201 {
			t.Fatalf("create task: %d (%v)", code, out)
		}
		id, _ = out["id"].(string)
		rawExp, _ := out["exploration_id"].(float64)
		expID = int64(rawExp)
		if id == "" || expID == 0 {
			t.Fatalf("bad task payload: %v", out)
		}
	})

	t.Run("goalNodesSeeded", func(t *testing.T) {
		if expID == 0 {
			t.Fatal("no exploration from the create step")
		}
		// Goal seeding is asynchronous; poll briefly for the first node.
		var goals []*db.Node
		var listErr error
		for range 30 {
			goals, listErr = m.pg.Exploration(expID).ListByKind("goal", 10)
			if listErr != nil || len(goals) > 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if listErr != nil {
			t.Fatal(listErr)
		}
		if len(goals) < 1 {
			t.Fatalf("expected goal nodes seeded, got %d", len(goals))
		}
	})

	t.Run("taskListed", func(t *testing.T) {
		code, _ := call.doRetry("GET", "/api/tasks", nil)
		if code != 200 {
			t.Fatalf("list tasks: %d", code)
		}
	})

	// The detail header reads the top-level engine mode while some clients read
	// the active-task snapshot, so both representations must agree.
	t.Run("statsEngineMode", func(t *testing.T) {
		if id == "" {
			t.Fatal("no task id from the create step")
		}
		code, out := call.doRetry("GET", "/api/stats?task="+id, nil)
		if code != 200 {
			t.Fatalf("task stats: %d (%v)", code, out)
		}
		activeTask, ok := out["active_task"].(map[string]any)
		if !ok || activeTask["engine_mode"] != out["engine_mode"] {
			t.Fatalf("engine mode mismatch: top=%v active_task=%v", out["engine_mode"], activeTask)
		}
	})

	t.Run("deleteCascades", func(t *testing.T) {
		if id == "" || expID == 0 {
			t.Fatal("no task/exploration from the create step")
		}

		taskDir := filepath.Join(m.dir, "tasks", id)
		if err := os.MkdirAll(taskDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(taskDir, "artifact.txt"), []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
		transcriptBase := "exp" + strconv.FormatInt(expID, 10) + "-main"
		transcriptPath := filepath.Join(m.dir, "transcripts", transcriptBase+".jsonl")
		sidechainPath := filepath.Join(m.dir, "transcripts", transcriptBase)
		if err := os.MkdirAll(filepath.Join(sidechainPath, "subagents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcriptPath, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sidechainPath, "subagents", "child.jsonl"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		nid, _ := strconv.ParseInt(id, 10, 64)
		findingID, err := m.pg.AddFinding(nid, 0, "__core_task_delete__", "", db.SeverityHigh, "summary", "evidence", "tester", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.pg.EnsureLLMRecordsTable(); err != nil {
			t.Fatal(err)
		}
		if err := m.pg.InsertLLMRecord(&db.LLMRecord{TaskID: id, SessionID: "delete-test", Status: "ok", RequestBody: "secret"}); err != nil {
			t.Fatal(err)
		}

		// A non-canonical id still resolves to the canonical key used by the
		// barrier, workspace, in-memory registry and database delete.
		code, out := call.doRetry("DELETE", "/api/tasks/000"+id, map[string]bool{
			"delete_files":       true,
			"delete_findings":    true,
			"delete_llm_records": true,
		})
		if code != 200 {
			t.Fatalf("delete task: %d", code)
		}
		if deleted, _ := out["files_deleted"].(bool); !deleted {
			t.Fatalf("expected files_deleted response, got %v", out)
		}
		if deleted, _ := out["findings_deleted"].(float64); deleted != 1 {
			t.Fatalf("expected one deleted finding, got %v", out)
		}
		if deleted, _ := out["llm_records_deleted"].(float64); deleted != 1 {
			t.Fatalf("expected one deleted LLM record, got %v", out)
		}
		if _, err := os.Stat(taskDir); !os.IsNotExist(err) {
			t.Fatalf("task directory should be deleted, stat err=%v", err)
		}
		for _, path := range []string{transcriptPath, sidechainPath} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("task transcript should be deleted (%s), stat err=%v", path, err)
			}
		}
		if got, _ := m.pg.GetTask(nid); got != nil {
			t.Fatalf("task should be deleted from PG")
		}
		if finding, err := m.pg.GetFinding(findingID); err != nil || finding != nil {
			t.Fatalf("finding should be deleted, got finding=%+v err=%v", finding, err)
		}
		var llmRecords int
		if err := m.pg.QueryRow(`SELECT count(*) FROM llm_records WHERE task_id=$1`, id).Scan(&llmRecords); err != nil || llmRecords != 0 {
			t.Fatalf("task LLM records should be deleted, count=%d err=%v", llmRecords, err)
		}
		var nodes int
		m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, expID).Scan(&nodes)
		if nodes != 0 {
			t.Fatalf("exploration nodes should be cascade-deleted, got %d", nodes)
		}
	})
}
