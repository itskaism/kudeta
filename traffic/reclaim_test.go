// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewIndexEnablesIncrementalVacuum(t *testing.T) {
	tr, _ := openTraffic(t)
	if !tr.incrementalVacuum {
		t.Fatal("a new index must enable incremental vacuum")
	}
	var mode int
	if err := tr.DB().QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != autoVacuumIncremental {
		t.Fatalf("auto_vacuum=%d", mode)
	}
}

func TestDeleteReclaimsIndexSpace(t *testing.T) {
	tr, _ := openTraffic(t)
	const host = "bulk.example.com"
	bulkRecord(tr, host, 30, 200*1024)
	grown := tr.indexBytes()
	if grown < 5<<20 {
		t.Fatalf("index only %d bytes", grown)
	}
	if deleted, err := tr.DeleteHostsExact([]string{host}); err != nil || deleted != 30 {
		t.Fatalf("delete=(%d,%v)", deleted, err)
	}
	tr.reaping.Wait() // reclamation is chunked and backgrounded

	if after := tr.indexBytes(); after > grown/4 {
		t.Fatalf("index still %d bytes (was %d); space not returned", after, grown)
	}
	if free := countRows(t, tr, `PRAGMA freelist_count`); free > 64 {
		t.Fatalf("%d free pages remain", free)
	}
}

func TestReclaimMergesFullTextTombstones(t *testing.T) {
	tr, _ := openTraffic(t)
	if !tr.fts {
		t.Skip("driver has no FTS5")
	}
	for round := range 4 {
		host := fmt.Sprintf("fts%d.example.com", round)
		for i := range 20 {
			tr.record(newFlow(host, "GET", fmt.Sprintf("/p/%d", i), nil,
				[]byte(strings.Repeat("secret token chinese body padding ", 200))))
		}
		if _, err := tr.DeleteHostsExact([]string{host}); err != nil {
			t.Fatal(err)
		}
		tr.reaping.Wait()
	}
	if exchanges := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); exchanges != 0 {
		t.Fatalf("%d exchanges left", exchanges)
	}
	if segments := countRows(t, tr, `SELECT COUNT(*) FROM ex_fts_data`); segments > 8 {
		t.Fatalf("%d segment rows left; tombstones were not merged", segments)
	}
}

func TestReclaimOnLegacyIndexIsHarmless(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "_index"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "_index", "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(indexSchema); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	if tr.incrementalVacuum {
		t.Fatal("legacy database reported as converted")
	}
	bulkRecord(tr, "legacy.example.com", 8, 200*1024)
	if deleted, err := tr.DeleteHostsExact([]string{"legacy.example.com"}); err != nil || deleted != 8 {
		t.Fatalf("delete=(%d,%v)", deleted, err)
	}
	tr.reaping.Wait()
	if free := countRows(t, tr, `PRAGMA freelist_count`); free == 0 {
		t.Fatal("legacy database reclaimed pages on its own")
	}
}

func TestDeleteAllPurgesAndCompacts(t *testing.T) {
	tr, dir := openTraffic(t)
	bulkRecord(tr, "a.example.com", 10, 200*1024)
	bulkRecord(tr, "b.example.com", 10, 200*1024)
	tr.record(newFlow("c.example.com", "GET", "/page", nil, []byte(strings.Repeat("secret-token ", 500))))
	tr.record(newFlow("c.example.com", "GET", "/big", nil,
		[]byte(strings.Repeat("B", maxInlineBody+1024)), withResponseType("application/sql")))
	orphan := filepath.Join(dir, "orphan.example.com")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	grown := tr.indexBytes()
	if grown < 5<<20 {
		t.Fatalf("index only %d bytes", grown)
	}

	deleted, reclaimed, err := tr.DeleteAll()
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 22 {
		t.Fatalf("deleted=%d", deleted)
	}
	tr.reaping.Wait()
	if reclaimed < grown/2 {
		t.Fatalf("reclaimed=%d of %d", reclaimed, grown)
	}
	if after := tr.indexBytes(); after > grown/8 {
		t.Fatalf("index still %d bytes (was %d)", after, grown)
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM exchanges`,
		`SELECT COUNT(*) FROM exchange_bodies`,
		`SELECT COUNT(*) FROM blob_refs`,
	} {
		if n := countRows(t, tr, query); n != 0 {
			t.Fatalf("%s = %d", query, n)
		}
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphaned directory survived: %v", err)
	}
	tr.record(newFlow("d.example.com", "GET", "/after", nil, []byte("still recording")))
	if n, err := tr.Count(); err != nil || n != 1 {
		t.Fatalf("count=%d err=%v", n, err)
	}
}

func TestDeleteAllConvertsLegacyIndex(t *testing.T) {
	dir := t.TempDir()
	old := openLegacyIndex(t, dir)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	if tr.incrementalVacuum {
		t.Fatal("legacy database reported as converted")
	}

	bulkRecord(tr, "legacy.example.com", 10, 200*1024)
	if _, _, err := tr.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	if !tr.incrementalVacuum {
		t.Fatal("purge did not convert the legacy database")
	}
	bulkRecord(tr, "again.example.com", 10, 200*1024)
	grown := tr.indexBytes()
	if _, err := tr.DeleteHostsExact([]string{"again.example.com"}); err != nil {
		t.Fatal(err)
	}
	tr.reaping.Wait()
	if after := tr.indexBytes(); after > grown/4 {
		t.Fatalf("ordinary deletion did not reclaim: %d bytes (was %d)", after, grown)
	}
}
