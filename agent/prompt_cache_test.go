// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
	_ "modernc.org/sqlite"
)

func TestPromptCacheStaticPrefix(t *testing.T) {
	for _, names := range [][]string{nil, {"mcp__fixture__read"}} {
		system, boundary := deferredSystem("session", DeferredInfo{GlobalNames: names, FindingGuidance: " guidance"})
		if boundary <= 0 || boundary != len(system) || system[0] != "session guidance" {
			t.Fatalf("static prefix=%v boundary=%d for names=%v", system, boundary, names)
		}
		if len(names) != 0 && !strings.Contains(system[boundary-1], names[0]) {
			t.Fatalf("global tool not in cached prefix: %v", system)
		}
	}
}

func TestPromptCachePrepareAcrossTurns(t *testing.T) {
	if os.Getenv("KUDETA_PG_DSN") == "" {
		t.Skip("requires PostgreSQL")
	}
	store := testDB(t)
	defer store.Close()
	conversation, err := store.CreateConversation("worker", "prompt cache", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Exec(`DELETE FROM conversations WHERE id=$1`, conversation.ID)
	previous := OpenRunStore
	OpenRunStore = func(context.Context, RunInfo) (*db.DB, error) { return store, nil }
	defer func() { OpenRunStore = previous }()
	info := RunInfo{SessionID: fmt.Sprintf("conv-%d", conversation.ID), AgentKey: "worker", RunID: "cache-test"}
	p := runStateProvider{run: &runLifecycle{info: info, startedAt: time.Now(), checkpointAllowed: true}}
	for _, names := range [][]string{nil, {"mcp__fixture__read"}} {
		system, boundary := deferredSystem("session", DeferredInfo{GlobalNames: names})
		base := llm.CompletionRequest{System: system, DynamicBoundary: boundary}
		prefix := slices.Clone(system)
		for turn := range 2 {
			p.run.eventSequence = uint64(turn)
			got, err := p.prepare(t.Context(), base)
			if err != nil {
				t.Fatal(err)
			}
			if got.DynamicBoundary != len(prefix) || len(got.System) != len(prefix)+1 || !slices.Equal(got.System[:got.DynamicBoundary], prefix) {
				t.Fatalf("turn %d: boundary=%d system=%v", turn, got.DynamicBoundary, got.System)
			}
			if !strings.Contains(got.System[got.DynamicBoundary], fmt.Sprintf(`"checkpoint_needed":%t`, turn == 1)) {
				t.Fatalf("turn %d: runtime suffix did not reflect the new checkpoint state", turn)
			}
		}
	}
}

func TestExecutionJobsProcessObservationWindow(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	store := &db.DB{DB: raw}
	run := &runLifecycle{info: RunInfo{TaskID: 1, AgentKey: "worker"}}
	key := run.info.WorkspaceKey()
	if _, err := store.Exec(`CREATE TABLE execution_jobs(workspace_key, state, created_at, record)`); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		state := "done"
		if i == 0 {
			state = "running"
		}
		record := fmt.Sprintf(`{"id":"job-%d","status":"%s"}`, i, state)
		if _, err := store.Exec(`INSERT INTO execution_jobs VALUES(?,?,?,?)`, key, state, i, record); err != nil {
			t.Fatal(err)
		}
	}
	if all, err := store.ListExecutionJobs(t.Context(), key); err != nil || len(all) != 12 {
		t.Fatalf("job list size=%d err=%v", len(all), err)
	}
	// Neither another workspace nor a record beyond the SQL limit may be decoded.
	if _, err := store.Exec(`INSERT INTO execution_jobs VALUES('other','running',20,'invalid'),(?,'done',1,'invalid')`, key); err != nil {
		t.Fatal(err)
	}
	got, err := run.processObservations(t.Context(), store)
	if err != nil || len(got) != 10 || got[0].ID != "job-0" || got[1].ID != "job-11" || got[9].ID != "job-3" {
		t.Fatalf("wrong process window: %v err=%v", got, err)
	}
}
