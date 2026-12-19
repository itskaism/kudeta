// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
	_ "modernc.org/sqlite"
)

func TestDigestHiddenMembersFailOpenOnGraphError(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// Coverage is readable, but the missing payload column breaks the graph reload.
	_, err = raw.Exec(`CREATE TABLE exploration_nodes(id, exploration_id, kind, state);
		CREATE TABLE exploration_edges(exploration_id, src_id, rel, dst_id);
		INSERT INTO exploration_nodes VALUES(1,7,'fact','confirmed'),(2,7,'digest','active');
		INSERT INTO exploration_edges VALUES(7,2,'covers',1)`)
	if err != nil {
		t.Fatal(err)
	}
	store := (&db.DB{DB: raw}).Exploration(7)
	if covered, err := store.CoveredMembers(); err != nil || covered[1] != 2 {
		t.Fatalf("fixture coverage=%v err=%v", covered, err)
	}
	if _, _, err := loadColdGraph(store); err == nil {
		t.Fatal("fixture did not trigger a graph load error")
	}
	if hiddenMembersFor(store)(1) {
		t.Fatal("covered member disappeared despite unknown freshness")
	}
}

type digestCompressionProvider struct {
	llm.Provider
	duringCompression func()
}

func (p digestCompressionProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.duringCompression()
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("summary of all three facts")}}, "end_turn", llm.Usage{}, nil
}

func TestCompactionRejectsRevivalDuringCompression(t *testing.T) {
	if os.Getenv("KUDETA_PG_DSN") == "" {
		t.Skip("requires PostgreSQL")
	}
	d := testDB(t)
	defer d.Close()
	exp, err := d.CreateExploration("compression", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, exp)
	store := d.Exploration(exp)
	var b block
	for range 3 {
		id, err := store.AddNode(db.KindFact, map[string]any{"summary": "fact"}, 0, "confirmed", "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		b.Members = append(b.Members, id)
	}
	g, nodes, versions, err := loadCompressionGraph(store)
	if err != nil {
		t.Fatal(err)
	}
	provider := digestCompressionProvider{duringCompression: func() {
		child, err := store.AddIntent(map[string]any{"summary": "new work"}, 1, nil, "test")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Link(b.Members[0], db.RelDerivedFrom, child); err != nil {
			t.Fatal(err)
		}
	}}
	NewCompactor(provider, "test").foldBlock(t.Context(), store, g, b, nodes, versions, 1)
	if active, err := store.ActiveDigests(); err != nil || len(active) != 0 {
		t.Fatalf("published a three-member summary for two cold facts: active=%v err=%v", active, err)
	}
}
