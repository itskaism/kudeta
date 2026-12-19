// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"

	_ "modernc.org/sqlite"
)

func TestDigestMemberSnapshot(t *testing.T) {
	d, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	versions := map[int64]int{1: 0, 2: 3, 9: 0}
	for _, tc := range []struct {
		name string
		rows string
		want error
	}{
		{"unchanged", "(1,0,false),(2,3,false)", nil},
		{"version changed", "(1,0,false),(2,4,false)", ErrDigestStale},
		{"missing member", "(1,0,false)", ErrDigestStale},
		{"unknown zero version", "(1,0,false),(3,0,false)", ErrDigestStale},
		{"revived member", "(1,0,true),(2,3,false)", ErrDigestStale},
		{"live relative", "(1,0,false),(2,3,false),(9,0,true)", ErrDigestStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := d.Query("VALUES " + tc.rows)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			if err := matchDigestMembers(rows, 2, versions); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDigestCheckedPublication(t *testing.T) {
	if os.Getenv("KUDETA_PG_DSN") == "" {
		t.Skip("requires PostgreSQL")
	}
	_, store := openExploration(t, "digest versions", "fixture")
	members := make([]int64, 3)
	for i := range members {
		id, err := store.AddNode(KindFact, map[string]any{"summary": "fact"}, 0, "confirmed", "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		members[i] = id
	}
	versions, err := store.ContentVersions()
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"body": "three facts"}
	assertRejected := func() {
		t.Helper()
		if id, err := store.AddDigestChecked(payload, members, versions); id != 0 || !errors.Is(err, ErrDigestStale) {
			t.Fatalf("stale publication: id=%d err=%v", id, err)
		}
		if active, err := store.ActiveDigests(); err != nil || len(active) != 0 {
			t.Fatalf("unexpected active digests: %v err=%v", active, err)
		}
		if covered, err := store.CoveredMembers(); err != nil || len(covered) != 0 {
			t.Fatalf("unexpected coverage: %v err=%v", covered, err)
		}
	}
	if err := store.SetNodeState(members[1], "dismissed"); err != nil {
		t.Fatal(err)
	}
	assertRejected()
	versions, err = store.ContentVersions()
	if err != nil {
		t.Fatal(err)
	}
	intent, err := store.AddIntent(map[string]any{"summary": "parent"}, 1, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Link(intent, RelYields, members[2]); err != nil {
		t.Fatal(err)
	}
	assertRejected()
	if err := store.SetNodeState(intent, "done"); err != nil {
		t.Fatal(err)
	}
	id, err := store.AddDigestChecked(payload, members, versions)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.DigestMembers(id); err != nil || !slices.Equal(got, members) {
		t.Fatalf("published members=%v want=%v err=%v", got, members, err)
	}
}
