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

func doScope(t *testing.T, s *Server, method, body string) (*httptest.ResponseRecorder, taskScopeDTO) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/tasks/t1/authorized-scope", strings.NewReader(body))
	req.SetPathValue("id", "t1")
	rec := httptest.NewRecorder()
	if method == "PUT" {
		s.putTaskScope(rec, req)
	} else {
		s.getTaskScope(rec, req)
	}
	var dto taskScopeDTO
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
