// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"strings"
	"testing"
)

func TestActivitySessionFilterCondIndexFriendly(t *testing.T) {
	nodeID := int64(77)
	seg0 := 0
	seg2 := 2

	if cond, args := (ActivitySessionFilter{Main: true}).cond(2); cond != " AND worker='mainagent' AND (main_seg IS NULL OR main_seg = 0)" || len(args) != 0 {
		t.Fatalf("main seg nil: cond=%q args=%v", cond, args)
	} else if strings.Contains(cond, "COALESCE") {
		t.Fatalf("main seg 0 must not use COALESCE: %q", cond)
	}
	if cond, args := (ActivitySessionFilter{Main: true, MainSeg: &seg0}).cond(2); cond != " AND worker='mainagent' AND (main_seg IS NULL OR main_seg = 0)" || len(args) != 0 {
		t.Fatalf("main seg 0: cond=%q args=%v", cond, args)
	}
	if cond, args := (ActivitySessionFilter{Main: true, MainSeg: &seg2}).cond(2); cond != " AND worker='mainagent' AND main_seg=$2" || len(args) != 1 || args[0] != 2 {
		t.Fatalf("main seg 2: cond=%q args=%v", cond, args)
	}
	if cond, args := (ActivitySessionFilter{NodeID: &nodeID}).cond(2); cond != " AND node_id=$2" || len(args) != 1 || args[0] != nodeID {
		t.Fatalf("node filter: cond=%q args=%v", cond, args)
	}
	if cond, args := (ActivitySessionFilter{Worker: "planner"}).cond(2); cond != " AND worker=$2" || len(args) != 1 || args[0] != "planner" {
		t.Fatalf("worker filter: cond=%q args=%v", cond, args)
	}
	if cond, args := (ActivitySessionFilter{}).cond(2); cond != "" || len(args) != 0 {
		t.Fatalf("empty filter: cond=%q args=%v", cond, args)
	}
}

// TestActivityPageSessions exercises the reverse activity pager: every session
// selector, the exclusive before cursor, ascending page order, overlap-free
// reconstruction, hasMore and the task-wide snapshot cursor.
func TestActivityPageSessions(t *testing.T) {
	d := openTest(t)
	expID, err := d.CreateExploration("test", "paged activity")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
	es := d.Exploration(expID)

	intentA, err := es.AddIntent(map[string]any{"summary": "intent A"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intentB, err := es.AddIntent(map[string]any{"summary": "intent B"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	appendN := func(n int, a Activity) {
		t.Helper()
		for range n {
			if _, err := es.AppendActivity(a); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Interleave the sessions so session ids are scattered: a contiguous range
	// scan would pass the counts but fail the filter semantics.
	for range 25 {
		appendN(1, Activity{Worker: "mainagent", Kind: "text", Summary: "m"})
		appendN(1, Activity{Worker: "planner", Kind: "text", Summary: "p"})
		appendN(1, Activity{NodeID: &intentA, Worker: "work#1", Kind: "text", Summary: "a"})
	}
	appendN(5, Activity{NodeID: &intentA, Worker: "work#1", Kind: "text", Summary: "a2"})
	appendN(5, Activity{NodeID: &intentB, Worker: "work#2", Kind: "text", Summary: "b"})
	seg := 1
	appendN(1, Activity{Worker: "mainagent", Kind: "text", Summary: "m2", MainSeg: &seg})

	snap, err := es.ActivityMaxID()
	if err != nil {
		t.Fatal(err)
	}
	if snap <= 0 {
		t.Fatalf("snapshot cursor=%d", snap)
	}

	// collect pages backward and returns the session in ascending id order.
	collect := func(filter ActivitySessionFilter, pageSize int) []Activity {
		t.Helper()
		var all []Activity
		seen := map[int64]bool{}
		before := int64(0)
		for {
			page, hasMore, err := es.ActivityPage(filter, before, pageSize)
			if err != nil {
				t.Fatal(err)
			}
			if hasMore && len(page) != pageSize {
				t.Fatalf("hasMore page has %d rows, want %d", len(page), pageSize)
			}
			for i, item := range page {
				if i > 0 && page[i-1].ID >= item.ID {
					t.Fatalf("page not ascending: %d >= %d", page[i-1].ID, item.ID)
				}
				if seen[item.ID] {
					t.Fatalf("duplicate activity %d across pages", item.ID)
				}
				seen[item.ID] = true
			}
			all = append(page, all...)
			if !hasMore {
				return all
			}
			if len(page) == 0 {
				t.Fatal("hasMore with an empty page")
			}
			before = page[0].ID
		}
	}

	var maxA int64
	cases := []struct {
		name     string
		filter   ActivitySessionFilter
		pageSize int
		want     int
	}{
		{"main segment 0", ActivitySessionFilter{Main: true}, 7, 25},
		{"main explicit segment", ActivitySessionFilter{Main: true, MainSeg: &seg}, 3, 1},
		{"planner", ActivitySessionFilter{Worker: "planner"}, 6, 25},
		{"worker on intent A", ActivitySessionFilter{NodeID: &intentA}, 8, 30},
		{"worker on intent B", ActivitySessionFilter{NodeID: &intentB}, 4, 5},
		{"whole task", ActivitySessionFilter{}, 9, 86},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			all := collect(tc.filter, tc.pageSize)
			if len(all) != tc.want {
				t.Fatalf("rows=%d, want %d", len(all), tc.want)
			}
			for i, item := range all {
				if i > 0 && all[i-1].ID >= item.ID {
					t.Fatalf("session not ascending at %d", i)
				}
				switch {
				case tc.filter.NodeID != nil:
					if item.NodeID == nil || *item.NodeID != *tc.filter.NodeID {
						t.Fatalf("activity %d has node %v", item.ID, item.NodeID)
					}
				case tc.filter.Main:
					if item.Worker != "mainagent" {
						t.Fatalf("activity %d has worker %q", item.ID, item.Worker)
					}
					if tc.filter.MainSeg == nil {
						if item.MainSeg != nil && *item.MainSeg != 0 {
							t.Fatalf("activity %d is segment %d", item.ID, *item.MainSeg)
						}
					} else if item.MainSeg == nil || *item.MainSeg != *tc.filter.MainSeg {
						t.Fatalf("activity %d has segment %v", item.ID, item.MainSeg)
					}
				case tc.filter.Worker != "":
					if item.Worker != tc.filter.Worker {
						t.Fatalf("activity %d has worker %q", item.ID, item.Worker)
					}
				}
			}
			if tc.filter.NodeID != nil && *tc.filter.NodeID == intentA {
				maxA = all[len(all)-1].ID
			}
		})
	}

	// The first page is the newest one and must include the session's newest row.
	latest, hasMore, err := es.ActivityPage(ActivitySessionFilter{NodeID: &intentA}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !hasMore || len(latest) != 10 {
		t.Fatalf("latest page len=%d hasMore=%v", len(latest), hasMore)
	}
	if latest[len(latest)-1].ID != maxA {
		t.Fatalf("latest page ends at %d, want newest %d", latest[len(latest)-1].ID, maxA)
	}
	if snap < maxA {
		t.Fatalf("snapshot %d below session max %d", snap, maxA)
	}
}

// TestListByKindPage covers the reverse intent pager used by the session list:
// default size, exclusive cursor, descending pages and a terminating hasMore.
func TestListByKindPage(t *testing.T) {
	d := openTest(t)
	expID, err := d.CreateExploration("test", "intent paging")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
	es := d.Exploration(expID)

	const total = 25
	for range total {
		if _, err := es.AddIntent(map[string]any{"summary": "i"}, 1, nil, "planner"); err != nil {
			t.Fatal(err)
		}
	}

	all, hasMore, err := es.ListByKindPage(KindIntent, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != total || hasMore {
		t.Fatalf("default page len=%d hasMore=%v, want %d/false", len(all), hasMore, total)
	}

	seen := map[int64]bool{}
	before := int64(0)
	pages := 0
	for {
		page, hasMore, err := es.ListByKindPage(KindIntent, before, 10)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if hasMore && len(page) != 10 {
			t.Fatalf("hasMore page has %d rows", len(page))
		}
		for i, node := range page {
			if i > 0 && page[i-1].ID <= node.ID {
				t.Fatalf("page not newest-first: %d <= %d", page[i-1].ID, node.ID)
			}
			if node.Kind != KindIntent {
				t.Fatalf("node %d kind=%q", node.ID, node.Kind)
			}
			if seen[node.ID] {
				t.Fatalf("duplicate intent %d across pages", node.ID)
			}
			seen[node.ID] = true
		}
		if !hasMore {
			break
		}
		before = page[len(page)-1].ID
	}
	if len(seen) != total {
		t.Fatalf("paged intents=%d, want %d", len(seen), total)
	}
	if pages != 3 {
		t.Fatalf("pages=%d, want 3 for %d rows at size 10", pages, total)
	}
}
