// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
)

// scopeRig builds a server with a real DB-backed task on a fresh exploration.
func scopeRig(t *testing.T) (*Server, *db.DB, int64) {
	t.Helper()
	pg, err := db.Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	expID, err := pg.CreateExploration("scope test", "goal")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{m: &Manager{pg: pg, tasks: map[string]*Task{"t1": {ID: "t1", ExpID: expID}}}, engine: &Engine{}}
	return s, pg, expID
}

func testDSN(t *testing.T) string {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database: %v", err)
	}
	return dsn
}

func doScope(t *testing.T, s *Server, method, body string) (*httptest.ResponseRecorder, taskScopePutDTO) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/tasks/t1/authorized-scope", strings.NewReader(body))
	req.SetPathValue("id", "t1")
	rec := httptest.NewRecorder()
	if method == "PUT" {
		s.putTaskScope(rec, req)
	} else {
		s.getTaskScope(rec, req)
	}
	var dto taskScopePutDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &dto)
	return rec, dto
}

func TestTaskScope_FirstSavedRevisionAndStaleEditor(t *testing.T) {
	s, pg, expID := scopeRig(t)
	// A browser first reads the unsaved revision and sends it back unchanged.
	rec, initial := doScope(t, s, "GET", "")
	if rec.Code != 200 {
		t.Fatalf("initial read: %d", rec.Code)
	}
	body, _ := json.Marshal(map[string]string{"source": "allow *.acme.com\ndeny admin.acme.com", "digest": initial.Digest})
	rec, saved := doScope(t, s, "PUT", string(body))
	if rec.Code != 200 || saved.Open {
		t.Fatalf("first browser save: %d %s", rec.Code, rec.Body.String())
	}
	check := func(host string, want scope.Verdict) {
		t.Helper()
		source, _, err := pg.GetTaskScope(expID)
		if err != nil {
			t.Fatal(err)
		}
		policy, err := scope.Compile(source)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := policy.Check(host, 443, "/"); got != want {
			t.Fatalf("%s verdict=%v want=%v", host, got, want)
		}
	}
	check("app.acme.com", scope.Allow)
	check("admin.acme.com", scope.Deny)
	rec, _ = doScope(t, s, "PUT", `{"source":"allow other.test","digest":"stale"}`)
	if rec.Code != 409 {
		t.Fatalf("stale write: %d", rec.Code)
	}
	check("app.acme.com", scope.Allow)
	check("other.test", scope.Deny)
	body, _ = json.Marshal(map[string]string{"source": "allow other.test", "digest": saved.Digest})
	rec, _ = doScope(t, s, "PUT", string(body))
	if rec.Code != 200 {
		t.Fatalf("current revision write: %d %s", rec.Code, rec.Body.String())
	}
	check("other.test", scope.Allow)
	check("app.acme.com", scope.Deny)
}

func TestTaskScope_RejectsMalformedRule(t *testing.T) {
	s, _, _ := scopeRig(t)
	rec, _ := doScope(t, s, "PUT", `{"source":"permit acme.com"}`)
	if rec.Code != 400 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestTaskScope_ConcurrentCASHasOneWinner(t *testing.T) {
	for _, initialized := range []bool{false, true} {
		name := "initial-write"
		if initialized {
			name = "edit-existing"
		}
		t.Run(name, func(t *testing.T) {
			_, pg, expID := scopeRig(t)
			pg.SetMaxOpenConns(8)
			want := ""
			if initialized {
				policy, _ := scope.Compile("allow original.test")
				if err := pg.SetTaskScope(expID, policy.Source(), policy.Digest(), ""); err != nil {
					t.Fatal(err)
				}
				want = policy.Digest()
			}
			lock, err := pg.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			if _, err := lock.Exec(`LOCK TABLE task_scopes IN SHARE MODE`); err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				source, digest string
				err            error
			}
			results := make(chan outcome, 2)
			start := make(chan struct{})
			for _, source := range []string{"allow first.test", "allow second.test"} {
				policy, err := scope.Compile(source)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					<-start
					results <- outcome{policy.Source(), policy.Digest(), pg.SetTaskScope(expID, policy.Source(), policy.Digest(), want)}
				}()
			}
			close(start)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for {
				var blocked int
				err := pg.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname=current_database() AND state='active'
					AND wait_event_type='Lock' AND query LIKE '%task_scopes%'`).Scan(&blocked)
				if err != nil {
					t.Fatal(err)
				}
				if blocked == 2 {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("both writers did not reach the database write barrier")
				case <-time.After(10 * time.Millisecond):
				}
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
			wins, stale := 0, 0
			var winner outcome
			for range 2 {
				select {
				case result := <-results:
					if result.err == nil {
						wins++
						winner = result
					} else if errors.Is(result.err, db.ErrScopeDigestStale) {
						stale++
					} else {
						t.Fatal(result.err)
					}
				case <-ctx.Done():
					t.Fatal("scope writers did not settle")
				}
			}
			if wins != 1 || stale != 1 {
				t.Fatalf("concurrent revisions: successes=%d stale=%d", wins, stale)
			}
			source, digest, err := pg.GetTaskScope(expID)
			if err != nil {
				t.Fatal(err)
			}
			if source != winner.source || digest != winner.digest {
				t.Fatal("stored scope is not the single winning revision")
			}
		})
	}
}

func TestTaskScope_AutoResumeOnFirstPinAndExplicitFlag(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx = ctx

	task, err := m.CreateTask("scope auto resume", "verify auto resume", nil, 0, 300)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		s.engine.StopTask(task.ID)
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
	})

	// Pause the task before any scope is pinned (mirrors agent-spawned subtask).
	if err := m.SetTaskPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	s.engine.Pause(task.ID, nil)

	// 1. Saving a valid non-empty scope on an empty-scope paused task auto-resumes it.
	req := httptest.NewRequest("PUT", "/api/tasks/"+task.ID+"/authorized-scope",
		strings.NewReader(`{"source":"allow app.example.com"}`))
	req.SetPathValue("id", task.ID)
	rec := httptest.NewRecorder()
	s.putTaskScope(rec, req)
	if rec.Code != 200 {
		t.Fatalf("first PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	var dto taskScopePutDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if !dto.Resumed || dto.Open {
		t.Fatalf("expected resumed=true open=false, got %+v", dto)
	}
	if task.lifecycleSnapshot().Paused {
		t.Fatal("expected task to be unpaused after first scope pin")
	}

	// 2. Subsequent PUT on an already-running task with auto_resume=true succeeds without error and reports resumed=false.
	body2, _ := json.Marshal(map[string]any{
		"source":      "allow api.example.com",
		"digest":      dto.Digest,
		"auto_resume": true,
	})
	req2 := httptest.NewRequest("PUT", "/api/tasks/"+task.ID+"/authorized-scope", strings.NewReader(string(body2)))
	req2.SetPathValue("id", task.ID)
	rec2 := httptest.NewRecorder()
	s.putTaskScope(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("second PUT status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var dto2 taskScopePutDTO
	if err := json.Unmarshal(rec2.Body.Bytes(), &dto2); err != nil {
		t.Fatal(err)
	}
	if dto2.Resumed {
		t.Fatalf("expected resumed=false when already running, got %+v", dto2)
	}

	// 3. Pause again (now with existing scope); PUT without auto_resume stays paused, PUT with auto_resume=true resumes.
	if err := m.SetTaskPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	s.engine.Pause(task.ID, nil)

	body3, _ := json.Marshal(map[string]any{"source": "allow web.example.com", "digest": dto2.Digest})
	req3 := httptest.NewRequest("PUT", "/api/tasks/"+task.ID+"/authorized-scope", strings.NewReader(string(body3)))
	req3.SetPathValue("id", task.ID)
	rec3 := httptest.NewRecorder()
	s.putTaskScope(rec3, req3)
	if rec3.Code != 200 {
		t.Fatalf("third PUT status=%d body=%s", rec3.Code, rec3.Body.String())
	}
	var dto3 taskScopePutDTO
	_ = json.Unmarshal(rec3.Body.Bytes(), &dto3)
	if dto3.Resumed || !task.lifecycleSnapshot().Paused {
		t.Fatalf("expected task to remain paused when scope already existed and auto_resume=false: %+v", dto3)
	}

	body4, _ := json.Marshal(map[string]any{"source": "allow web2.example.com", "digest": dto3.Digest, "auto_resume": true})
	req4 := httptest.NewRequest("PUT", "/api/tasks/"+task.ID+"/authorized-scope", strings.NewReader(string(body4)))
	req4.SetPathValue("id", task.ID)
	rec4 := httptest.NewRecorder()
	s.putTaskScope(rec4, req4)
	if rec4.Code != 200 {
		t.Fatalf("fourth PUT status=%d body=%s", rec4.Code, rec4.Body.String())
	}
	var dto4 taskScopePutDTO
	_ = json.Unmarshal(rec4.Body.Bytes(), &dto4)
	if !dto4.Resumed || task.lifecycleSnapshot().Paused {
		t.Fatalf("expected explicit auto_resume=true to resume paused task: %+v", dto4)
	}
}

func TestTaskScope_ExtractCandidatesAndFormatPendingReply(t *testing.T) {
	got := extractScopeCandidates("Assess https://app.acme.test:8443/login and 10.20.30.0/24 plus api.acme.test, ignore main.go and user@mail.acme.test and gw.llm.test", "gw.llm.test")
	want := []string{"app.acme.test", "10.20.30.0/24", "api.acme.test"}
	if len(got) != len(want) {
		t.Fatalf("candidates=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidates[%d]=%q, want %q", i, got[i], want[i])
		}
	}

	reply1 := formatScopePendingSpawnReply("42", []string{"app.acme.test"})
	if !strings.Contains(reply1, "paused awaiting operator authorized_scope") || !strings.Contains(reply1, "suggested rule: allow app.acme.test") {
		t.Fatalf("unexpected single reply: %q", reply1)
	}
	reply0 := formatScopePendingSpawnReply("42", nil)
	if !strings.Contains(reply0, "paused awaiting operator authorized_scope") {
		t.Fatalf("unexpected empty reply: %q", reply0)
	}
}
