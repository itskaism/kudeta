// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"testing"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
)

func newScopeTestTask(t *testing.T) (*Server, *Task) {
	t.Helper()
	m, s := newTestServer(t)
	var expID int64
	if err := m.pg.QueryRow(`INSERT INTO explorations(goal) VALUES('scope-repin') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
	return s, &Task{ExpID: expID}
}

func pinnedSource(t *testing.T, s *Server, t2 *Task) string {
	t.Helper()
	source, _, err := s.m.pg.GetTaskScope(t2.ExpID)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

// A scope row added after the task was pinned must reach the guard, otherwise a
// mid-engagement authorization edit is silently ignored.
func TestRepinTaskScopeAddsAndRemovesARule(t *testing.T) {
	s, task := newScopeTestTask(t)
	base, err := scope.Compile("allow example.test\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetTaskScope(task.ExpID, base.Source(), base.Digest(), ""); err != nil {
		t.Fatal(err)
	}

	if err := s.repinTaskScope(task, "allow 10.20.0.0/16", false); err != nil {
		t.Fatal(err)
	}
	source := pinnedSource(t, s, task)
	policy, err := scope.Compile(source)
	if err != nil {
		t.Fatalf("pinned source no longer compiles: %v\n%s", err, source)
	}
	if verdict, _ := policy.Check("10.20.5.5", 443, "/"); verdict != scope.Allow {
		t.Fatalf("added CIDR not enforced: %v\n%s", verdict, source)
	}
	if verdict, _ := policy.Check("example.test", 443, "/"); verdict != scope.Allow {
		t.Fatalf("existing rule lost: %v\n%s", verdict, source)
	}
	// The row's digest must match its source, or the executor refuses to run.
	_, digest, err := s.m.pg.GetTaskScope(task.ExpID)
	if err != nil {
		t.Fatal(err)
	}
	if digest != policy.Digest() {
		t.Fatal("pinned digest does not match the pinned source")
	}

	if err := s.repinTaskScope(task, "allow 10.20.0.0/16", true); err != nil {
		t.Fatal(err)
	}
	after, err := scope.Compile(pinnedSource(t, s, task))
	if err != nil {
		t.Fatal(err)
	}
	if verdict, _ := after.Check("10.20.5.5", 443, "/"); verdict != scope.Deny {
		t.Fatalf("removed CIDR still enforced: %v", verdict)
	}

	if err := s.repinTaskScope(task, "allow 10.20.0.0/16", true); err != nil {
		t.Fatalf("removing an absent rule must be a no-op: %v", err)
	}
}

func TestScopeRuleForAsset(t *testing.T) {
	cases := []struct {
		row  db.TaskScope
		want string
		ok   bool
	}{
		{db.TaskScope{Kind: "cidr", Net: "10.0.0.0/8"}, "allow 10.0.0.0/8", true},
		{db.TaskScope{Kind: "ip", Value: "192.0.2.7"}, "allow 192.0.2.7", true},
		{db.TaskScope{Kind: "subdomain", Domain: "api.example.test"}, "allow api.example.test", true},
		{db.TaskScope{Kind: "root_domain", Domain: "example.test"}, "allow example.test", true},
		{db.TaskScope{Kind: "company"}, "", false},
		{db.TaskScope{Kind: "cidr"}, "", false},
	}
	for _, tc := range cases {
		got, ok := scopeRuleForAsset(tc.row)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("%+v -> %q,%v want %q,%v", tc.row, got, ok, tc.want, tc.ok)
		}
	}
}

// Orchestration tools are seeded for `auto` only, so a fresh install had no
// worker binding while spawn_agent still advertised the name.
func TestSeedWorkerWritebackBindsWorkerTools(t *testing.T) {
	m, s := newTestServer(t)
	if err := m.pg.SeedTool("record_fact", "fact", json.RawMessage(`{}`), json.RawMessage(`["mainagent"]`)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`DELETE FROM settings WHERE key=$1`, "worker_writeback_v1"); err != nil {
		t.Fatal(err)
	}
	s.seedWorkerWritebackBindings()

	row, err := m.pg.GetTool("record_fact")
	if err != nil || row == nil {
		t.Fatal(err)
	}
	found := false
	for _, key := range row.Agents {
		if key == "worker" {
			found = true
		}
	}
	if !found {
		t.Fatalf("worker still unbound: %v", row.Agents)
	}
}
