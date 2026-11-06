// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/itskaism/kudeta/db"
)

func TestOverviewTextBudgetIsFairAndUTF8Safe(t *testing.T) {
	if got := relatedOverviewBudgetForSources(1); got != relatedOverviewMaxTextPerSource {
		t.Fatalf("single-source budget=%d, want %d", got, relatedOverviewMaxTextPerSource)
	}
	perSource := relatedOverviewBudgetForSources(db.MaxTaskSourceCount)
	if perSource*db.MaxTaskSourceCount > relatedOverviewTotalTextRunes {
		t.Fatalf("aggregate budget exceeded: per_source=%d", perSource)
	}
	budget := overviewTextBudget{remaining: 5}
	got := budget.take(strings.Repeat("α", 10), 20)
	if !utf8.ValidString(got) {
		t.Fatalf("truncation produced invalid UTF-8: %q", got)
	}
	if utf8.RuneCountInString(got) != 5 || !budget.truncated || budget.remaining != 0 {
		t.Fatalf("unexpected truncation: got=%q budget=%+v", got, budget)
	}
	if tail := budget.take("more", 20); tail != "" {
		t.Fatalf("exhausted budget returned %q", tail)
	}
}

func TestColdDigestsOrderByFreshestMemberAndSplitOverflow(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("digest order", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)

	olderMember, _ := store.AddNode(db.KindFact, map[string]any{"summary": "older"}, 0, "confirmed", "test", nil)
	newerMember, _ := store.AddNode(db.KindFact, map[string]any{"summary": "newer"}, 0, "confirmed", "test", nil)
	olderDigest, err := store.AddDigest(map[string]any{"body": "older digest"}, []int64{olderMember})
	if err != nil {
		t.Fatal(err)
	}
	newerDigest, err := store.AddDigest(map[string]any{"body": "newer digest"}, []int64{newerMember})
	if err != nil {
		t.Fatal(err)
	}

	shown, more := coldDigestsRecent(store, 1)
	if len(shown) != 1 || shown[0]["id"] != newerDigest {
		t.Fatalf("shown=%v, want only the freshest digest", shown)
	}
	if len(more) != 1 || more[0] != olderDigest {
		t.Fatalf("overflow=%v, want the older digest id", more)
	}
}

func TestHiddenMembersFoldColdButNotRevivedNodes(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("digest revival", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)

	member, _ := store.AddNode(db.KindFact, map[string]any{"summary": "cover me"}, 0, "confirmed", "test", nil)
	if _, err := store.AddDigest(map[string]any{"body": "folded"}, []int64{member}); err != nil {
		t.Fatal(err)
	}
	hidden := hiddenMembersFor(store)
	if !hidden(member) {
		t.Fatal("covered cold member should be hidden")
	}
	intent, err := store.AddIntent(map[string]any{"summary": "live downstream"}, 5, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Link(member, db.RelDerivedFrom, intent); err != nil {
		t.Fatal(err)
	}
	// The predicate snapshots the hot set; the overview rebuilds it each round.
	if hiddenMembersFor(store)(member) {
		t.Fatal("revived member should render again")
	}
}
