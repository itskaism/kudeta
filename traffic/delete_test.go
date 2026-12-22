// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDeleteHost checks the substring contract: matching rows and trees go, the
// rest stays, and a miss is a no-op.
func TestDeleteHost(t *testing.T) {
	tr, dir := openTraffic(t)
	for i, host := range []string{"a.example.com", "b.example.com"} {
		writeLegacyExchange(t, tr, dir, "1-000"+string(rune('1'+i)), host, "body")
	}

	deleted, err := tr.DeleteHost("a.example")
	if err != nil || deleted != 1 {
		t.Fatalf("DeleteHost(a.example)=(%d,%v)", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.example.com")); !os.IsNotExist(err) {
		t.Fatalf("a.example.com tree survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.example.com")); err != nil {
		t.Fatalf("b.example.com tree removed: %v", err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 1 {
		t.Fatalf("rows=%d", rows)
	}
	if deleted, err := tr.DeleteHost("nope.example"); err != nil || deleted != 0 {
		t.Fatalf("missing host=(%d,%v)", deleted, err)
	}
	if deleted, err := tr.DeleteHost("example.com"); err != nil || deleted != 1 {
		t.Fatalf("full sweep=(%d,%v)", deleted, err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 0 {
		t.Fatalf("rows after sweep=%d", rows)
	}
}

func TestHosts(t *testing.T) {
	tr, _ := openTraffic(t)
	for i, row := range []struct {
		host string
		ts   int64
	}{{"old.example.com", 1}, {"new.example.com", 3}, {"old.example.com", 2}} {
		id := "1-000" + string(rune('1'+i))
		if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,'GET','/','http://x/',200,'text/html',0,0,'')`, id, row.ts, row.host); err != nil {
			t.Fatal(err)
		}
	}
	hosts, err := tr.Hosts()
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 || hosts[0].Host != "new.example.com" || hosts[0].Count != 1 ||
		hosts[1].Host != "old.example.com" || hosts[1].Count != 2 {
		t.Fatalf("hosts=%+v", hosts)
	}
}

func TestDeleteHostsExact(t *testing.T) {
	tr, dir := openTraffic(t)
	seed := func(id, host string) {
		t.Helper()
		exchangeDir := filepath.Join(dir, sanitize(host), "GET", id)
		if err := os.MkdirAll(exchangeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		insertRow(t, tr, id, host, host+"/GET/"+id, "text/html")
	}
	seed("1-0001", "api.example.com")
	seed("1-0002", "api.example.com.cn")
	seed("1-0003", "shop.example.com")

	deleted, err := tr.DeleteHostsExact([]string{"api.example.com", "api.example.com", "shop.example.com"})
	if err != nil || deleted != 2 {
		t.Fatalf("DeleteHostsExact=(%d,%v)", deleted, err)
	}
	for _, host := range []string{"api.example.com", "shop.example.com"} {
		if _, err := os.Stat(filepath.Join(dir, host)); !os.IsNotExist(err) {
			t.Fatalf("%s tree survived: %v", host, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "api.example.com.cn")); err != nil {
		t.Fatalf("substring host removed: %v", err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 1 {
		t.Fatalf("rows=%d", rows)
	}
}

func TestDeleteHostsExactReportsStageFailure(t *testing.T) {
	tr, dir := openTraffic(t)
	insertRow(t, tr, "1-0001", "api.example.com", "", "text/html")
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.dir = blocked

	deleted, err := tr.DeleteHostsExact([]string{"api.example.com"})
	if err == nil || deleted != 0 {
		t.Fatalf("DeleteHostsExact=(%d,%v), want (0,error)", deleted, err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 1 {
		t.Fatalf("rolled-back rows=%d", rows)
	}
}

func TestDeleteRollsBackWholeBatch(t *testing.T) {
	tr, dir := openTraffic(t)
	for i, host := range []string{"a.example.com", "b.example.com"} {
		id := "1-000" + string(rune('1'+i))
		if err := os.MkdirAll(filepath.Join(dir, host, "GET", id), 0o755); err != nil {
			t.Fatal(err)
		}
		insertRow(t, tr, id, host, host+"/GET/"+id, "text/html")
	}
	if _, err := tr.DB().Exec(`CREATE TRIGGER fail_second_host BEFORE DELETE ON exchanges
WHEN OLD.host='b.example.com' BEGIN SELECT RAISE(ABORT, 'forced'); END`); err != nil {
		t.Fatal(err)
	}

	if deleted, err := tr.DeleteHostsExact([]string{"a.example.com", "b.example.com"}); err == nil || deleted != 0 {
		t.Fatalf("DeleteHostsExact=(%d,%v)", deleted, err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 2 {
		t.Fatalf("rolled-back rows=%d", rows)
	}
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if _, err := os.Stat(filepath.Join(dir, host)); err != nil {
			t.Fatalf("%s tree changed: %v", host, err)
		}
	}
}

func TestStageRollbackRestoresIndexAndTree(t *testing.T) {
	tr, dir := openTraffic(t)
	const host, id = "rollback.example.com", "1-0001"
	tree := filepath.Join(dir, host, "GET", id)
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(tree, "request.http")
	if err := os.WriteFile(marker, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	insertRow(t, tr, id, host, host+"/GET/"+id, "text/html")

	stage, err := tr.StageDeleteHostsExact([]string{host})
	if err != nil {
		t.Fatal(err)
	}
	if stage.Deleted() != 1 {
		t.Fatalf("staged=%d", stage.Deleted())
	}
	if _, err := os.Stat(filepath.Join(dir, host)); !os.IsNotExist(err) {
		t.Fatalf("tree not staged: %v", err)
	}
	if err := stage.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "original" {
		t.Fatalf("restored content=%q err=%v", got, err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 1 {
		t.Fatalf("restored rows=%d", rows)
	}
	// Both terminal operations are idempotent.
	if err := stage.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := stage.Commit(); err != nil {
		t.Fatal(err)
	}
	if deleted := (*HostDeleteStage)(nil).Deleted(); deleted != 0 {
		t.Fatalf("nil Deleted=%d", deleted)
	}
	if err := (*HostDeleteStage)(nil).Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestStageRollbackReportsRestoreFailure(t *testing.T) {
	tr, dir := openTraffic(t)
	const host = "conflict.example.com"
	hostDir := filepath.Join(dir, host)
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stage, err := tr.StageDeleteHostsExact([]string{host})
	if err != nil {
		t.Fatal(err)
	}
	// An out-of-band destination blocks the restore.
	if err := os.WriteFile(hostDir, []byte("conflict"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stage.Rollback(); err == nil || !strings.Contains(err.Error(), "restore") {
		t.Fatalf("rollback err=%v", err)
	}
	if _, err := os.Stat(stage.stageDir); err != nil {
		t.Fatalf("stage removed after failed restore: %v", err)
	}
}

// TestStageHoldsWriteLock proves a stage blocks recording until it resolves.
func TestStageHoldsWriteLock(t *testing.T) {
	tr, _ := openTraffic(t)
	const host = "lock.example.com"
	insertRow(t, tr, "1-0001", host, "", "text/html")
	stage, err := tr.StageDeleteHostsExact([]string{host})
	if err != nil {
		t.Fatal(err)
	}

	recorded := make(chan struct{})
	go func() {
		tr.record(newFlow("other.example.com", "GET", "/", nil, nil))
		close(recorded)
	}()
	select {
	case <-recorded:
		t.Fatal("record completed while the stage held the lock")
	case <-time.After(50 * time.Millisecond):
	}
	if err := stage.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recorded:
	case <-time.After(5 * time.Second):
		t.Fatal("record never resumed after rollback")
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); rows != 2 {
		t.Fatalf("rows=%d", rows)
	}
}

func TestDeleteHostGCBlobs(t *testing.T) {
	tr, dir := openTraffic(t)
	shared, unique := strings.Repeat("c", 64), strings.Repeat("a", 64)
	for _, hash := range []string{unique, shared} {
		path := filepath.Join(dir, "_blobs", "sha256", hash[:2], hash[:2], hash+".bin")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(id, host, hash string) {
		t.Helper()
		exchangeDir := filepath.Join(dir, sanitize(host), "GET", id)
		if err := os.MkdirAll(exchangeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		pointer := "no blob"
		if hash != "" {
			pointer = "@blob sha256:" + hash + " (len=1)"
		}
		if err := os.WriteFile(filepath.Join(exchangeDir, "request.http"), []byte("GET / HTTP/1.1\n\n"+pointer), 0o644); err != nil {
			t.Fatal(err)
		}
		insertRow(t, tr, id, host, sanitize(host)+"/GET/"+id, "text/html")
	}
	seed("1-0001", "a.example.com", unique)
	seed("1-0002", "c.example.com", shared)
	seed("1-0003", "d.example.com", shared)

	if deleted, err := tr.DeleteHost("a.example"); err != nil || deleted != 1 {
		t.Fatalf("delete a=(%d,%v)", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "_blobs", "sha256", unique[:2], unique[:2], unique+".bin")); !os.IsNotExist(err) {
		t.Fatalf("orphan blob survived: %v", err)
	}
	sharedPath := filepath.Join(dir, "_blobs", "sha256", shared[:2], shared[:2], shared+".bin")
	if _, err := os.Stat(sharedPath); err != nil {
		t.Fatalf("shared blob removed: %v", err)
	}
	if deleted, err := tr.DeleteHost("c.example"); err != nil || deleted != 1 {
		t.Fatalf("delete c=(%d,%v)", deleted, err)
	}
	if _, err := os.Stat(sharedPath); err != nil {
		t.Fatalf("shared blob removed after one sharer: %v", err)
	}
	if deleted, err := tr.DeleteHost("d.example"); err != nil || deleted != 1 {
		t.Fatalf("delete d=(%d,%v)", deleted, err)
	}
	if _, err := os.Stat(sharedPath); !os.IsNotExist(err) {
		t.Fatalf("shared blob survived last reference: %v", err)
	}
}

func TestRecoverHostDeleteStageRollsBackWithoutCommit(t *testing.T) {
	tr, dir := openTraffic(t)
	const host = "recover-rollback.example.com"
	insertRow(t, tr, "1-0001", host, "", "text/plain")
	legacy := filepath.Join(dir, sanitize(host))
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "request.http"), []byte("request"), 0o600); err != nil {
		t.Fatal(err)
	}
	stage, err := tr.StageDeleteHostsExactForArchive([]string{host}, 17, 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	stage.done = true
	stage.traffic.wmu.Unlock()

	if err := tr.RecoverHostDeleteStages(func(archiveID, taskID int64) (bool, error) {
		if archiveID != 17 || taskID != 42 {
			t.Fatalf("archive=%d task=%d", archiveID, taskID)
		}
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(legacy, "request.http")); err != nil {
		t.Fatalf("tree not restored: %v", err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges WHERE host=?`, host); rows != 1 {
		t.Fatalf("rows=%d", rows)
	}
	if _, err := os.Stat(stage.stageDir); !os.IsNotExist(err) {
		t.Fatalf("stage survived recovery: %v", err)
	}
}

func TestRecoverHostDeleteStageCompletesCommitted(t *testing.T) {
	tr, dir := openTraffic(t)
	const host = "recover-commit.example.com"
	insertRow(t, tr, "1-0001", host, "", "text/plain")
	legacy := filepath.Join(dir, sanitize(host))
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	stage, err := tr.StageDeleteHostsExactForArchive([]string{host}, 18, 43)
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	stage.done = true
	stage.traffic.wmu.Unlock()

	if err := tr.RecoverHostDeleteStages(func(archiveID, taskID int64) (bool, error) {
		return archiveID == 18 && taskID == 43, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("committed tree survived: %v", err)
	}
	if rows := countRows(t, tr, `SELECT COUNT(*) FROM exchanges WHERE host=?`, host); rows != 0 {
		t.Fatalf("rows=%d", rows)
	}
}

// TestRecoverPlainStageUsesRowState covers a non-archive stage: the presence of
// the host's rows decides rollback versus completion.
func TestRecoverPlainStageUsesRowState(t *testing.T) {
	tr, _ := openTraffic(t)
	const host = "plain-stage.example.com"
	stage, err := tr.StageDeleteHostsExact([]string{host})
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	stage.done = true
	stage.traffic.wmu.Unlock()
	if err := tr.RecoverHostDeleteStages(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stage.stageDir); !os.IsNotExist(err) {
		t.Fatalf("stage survived recovery: %v", err)
	}
}

func TestRecoverMissingJournalIsLeftAlone(t *testing.T) {
	tr, dir := openTraffic(t)
	orphan := filepath.Join(dir, "_delete_staging", "hosts-old")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := tr.RecoverHostDeleteStages(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("unjournaled stage removed: %v", err)
	}
}

func TestRecoverReportsBadJournal(t *testing.T) {
	tr, dir := openTraffic(t)
	bad := filepath.Join(dir, "_delete_staging", "hosts-bad")
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, hostDeleteStageJournalName), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	unsupported := filepath.Join(dir, "_delete_staging", "hosts-v2")
	if err := os.MkdirAll(unsupported, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unsupported, hostDeleteStageJournalName), []byte(`{"version":2,"moves":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := tr.RecoverHostDeleteStages(nil)
	if err == nil || !strings.Contains(err.Error(), "journal") {
		t.Fatalf("err=%v", err)
	}
}

func TestPathWithin(t *testing.T) {
	root := t.TempDir()
	if !pathWithin(root, filepath.Join(root, "a", "b")) {
		t.Fatal("child must be within")
	}
	if pathWithin(root, filepath.Join(root, "..", "elsewhere")) {
		t.Fatal("sibling must not be within")
	}
}

func TestRecoverOnMissingDirectory(t *testing.T) {
	tr := &Traffic{dir: t.TempDir()}
	if err := tr.RecoverHostDeleteStages(nil); err != nil {
		t.Fatal(err)
	}
	if err := (*Traffic)(nil).RecoverHostDeleteStages(nil); err != nil {
		t.Fatal(err)
	}
}

func TestStageForArchiveValidatesIDs(t *testing.T) {
	tr, _ := openTraffic(t)
	for _, ids := range [][2]int64{{0, 1}, {1, 0}, {-1, 5}} {
		if _, err := tr.StageDeleteHostsExactForArchive(nil, ids[0], ids[1]); err == nil {
			t.Fatalf("ids %v accepted", ids)
		}
	}
}

func TestRecoverRejectsOutOfBoundsJournal(t *testing.T) {
	tr, dir := openTraffic(t)
	stage := filepath.Join(dir, "_delete_staging", "hosts-escape")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := `{"version":1,"moves":[{"source":"/etc/passwd","staged":"` + stage + `/0-passwd"}]}`
	if err := os.WriteFile(filepath.Join(stage, hostDeleteStageJournalName), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tr.RecoverHostDeleteStages(nil); err == nil || !strings.Contains(err.Error(), "out-of-bounds") {
		t.Fatalf("err=%v", err)
	}
}

func TestDeleteRemovesExchangeMeta(t *testing.T) {
	tr, _ := openTraffic(t)
	recordHost := func(host string, taskID int64) {
		t.Helper()
		if _, err := tr.RecordObserved(ObservedExchange{
			Method:       "GET",
			URL:          "https://" + host + "/probe",
			Status:       200,
			ResponseBody: []byte("ok"),
			CapturedAt:   time.Now(),
		}, ExchangeSource{TaskID: taskID, RetestID: taskID}); err != nil {
			t.Fatalf("RecordObserved(%s): %v", host, err)
		}
	}

	recordHost("a.example.com", 1)
	recordHost("b.example.com", 2)
	recordHost("c.example.com", 3)

	if got := countRows(t, tr, `SELECT COUNT(*) FROM exchange_meta`); got != 3 {
		t.Fatalf("initial exchange_meta rows=%d, want 3", got)
	}

	if deleted, err := tr.DeleteHost("a.example.com"); err != nil || deleted != 1 {
		t.Fatalf("DeleteHost=(%d,%v), want (1,nil)", deleted, err)
	}
	if got := countRows(t, tr, `SELECT COUNT(*) FROM exchange_meta`); got != 2 {
		t.Fatalf("after DeleteHost exchange_meta rows=%d, want 2", got)
	}
	if orphans := countRows(t, tr, `SELECT COUNT(*) FROM exchange_meta WHERE exchange_id NOT IN (SELECT id FROM exchanges)`); orphans != 0 {
		t.Fatalf("after DeleteHost orphan exchange_meta rows=%d", orphans)
	}

	if deleted, err := tr.DeleteHostsExact([]string{"b.example.com"}); err != nil || deleted != 1 {
		t.Fatalf("DeleteHostsExact=(%d,%v), want (1,nil)", deleted, err)
	}
	if got := countRows(t, tr, `SELECT COUNT(*) FROM exchange_meta`); got != 1 {
		t.Fatalf("after DeleteHostsExact exchange_meta rows=%d, want 1", got)
	}
	if orphans := countRows(t, tr, `SELECT COUNT(*) FROM exchange_meta WHERE exchange_id NOT IN (SELECT id FROM exchanges)`); orphans != 0 {
		t.Fatalf("after DeleteHostsExact orphan exchange_meta rows=%d", orphans)
	}

	if deleted, _, err := tr.DeleteAll(); err != nil || deleted != 1 {
		t.Fatalf("DeleteAll=(%d,%v), want (1,nil)", deleted, err)
	}
	if got := countRows(t, tr, `SELECT COUNT(*) FROM exchange_meta`); got != 0 {
		t.Fatalf("after DeleteAll exchange_meta rows=%d, want 0", got)
	}
}
