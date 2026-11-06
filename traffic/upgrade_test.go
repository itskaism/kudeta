// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// openLegacyIndex builds the index the way the pre-reclamation Open did: plain
// path DSN, pragmas through the pool, auto_vacuum left at 0.
func openLegacyIndex(t *testing.T, dir string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "_index"), 0o755); err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "_index", "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000"} {
		if _, err := old.Exec(pragma); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.Exec(indexSchema); err != nil {
		t.Fatal(err)
	}
	return old
}

// TestUpgradeFromOldInstall guards the upgrade path: the file: DSN must address
// the same database, all history must stay visible and searchable, the old
// auto_vacuum mode must be detected, and deletion must converge.
func TestUpgradeFromOldInstall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "_index", "index.sqlite")
	old := openLegacyIndex(t, dir)
	if _, err := old.Exec(ftsSchema); err != nil {
		t.Fatal(err)
	}
	for i, row := range [][]any{
		{"1700000000-0001", "old.example.com", ""},
		{"1700000000-0002", "old.example.com", ""},
		{"1700000000-0003", "legacy.example.com", "legacy.example.com/GET/x"},
	} {
		if _, err := old.Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,'GET','/x','http://x/x',200,'text/html',0,9,?)`, row[0], 1700000000+i, row[1], row[2]); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,resp_head,resp_body)
VALUES(?,'GET /x','','HTTP 200','legacy body text')`, row[0]); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(`INSERT INTO ex_fts(rowid,content) VALUES(?,?)`, i+1, "legacy body text secret-token"); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot open the old database: %v", err)
	}
	defer tr.Close()

	// 1. Same file, no silently created empty database.
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Fatalf("index file abnormal: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "_index")); len(entries) > 3 {
		t.Fatalf("unexpected files under _index")
	}
	// 2. History visible.
	if n, err := tr.Count(); err != nil || n != 3 {
		t.Fatalf("Count=(%d,%v)", n, err)
	}
	// 3. Historical full-text rows still searchable.
	if tr.fts {
		if rows, err := tr.query("old.example.com", "", "secret-token", 0, 10); err != nil || len(rows) != 2 {
			t.Fatalf("historical search rows=%d err=%v", len(rows), err)
		}
	}
	// 4. Historical bodies readable.
	if _, response, err := tr.Get("1700000000-0001"); err != nil || response == "" {
		t.Fatalf("historical body err=%v", err)
	}
	// 5. The old file must not be mistaken for incremental-vacuum capable.
	if tr.incrementalVacuum {
		t.Fatal("old database misdetected")
	}
	// 6. Deletion works and converges.
	if deleted, err := tr.DeleteHostsExact([]string{"old.example.com"}); err != nil || deleted != 2 {
		t.Fatalf("delete=(%d,%v)", deleted, err)
	}
	tr.reaping.Wait()
	if n, err := tr.Count(); err != nil || n != 1 {
		t.Fatalf("after delete Count=(%d,%v)", n, err)
	}
	// 7. The legacy path row keeps its path.
	var legacyPath string
	if err := tr.DB().QueryRow(`SELECT path FROM exchanges`).Scan(&legacyPath); err != nil || legacyPath == "" {
		t.Fatalf("legacy path=%q err=%v", legacyPath, err)
	}
}

// TestDowngradeToOldBinary keeps a rolled-back install readable.
func TestDowngradeToOldBinary(t *testing.T) {
	dir := t.TempDir()
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if !tr.incrementalVacuum {
		t.Fatal("new database should enable incremental vacuum")
	}
	bulkRecord(tr, "keep.example.com", 5, 100*1024)
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}

	old := openLegacyIndex(t, dir)
	defer old.Close()
	if n := countOn(t, old, `SELECT COUNT(*) FROM exchanges`); n != 5 {
		t.Fatalf("old version read %d rows", n)
	}
	if _, err := old.Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES('x',1,'new.example.com','GET','/x','http://x/x',200,'',0,0,'')`); err != nil {
		t.Fatalf("old version write: %v", err)
	}
	if _, err := old.Exec(`DELETE FROM exchanges WHERE host='keep.example.com'`); err != nil {
		t.Fatalf("old version delete: %v", err)
	}
}

func countOn(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
