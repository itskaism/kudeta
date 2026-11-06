// SPDX-License-Identifier: AGPL-3.0-or-later

package evidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/traffic"
)

func newFixture(t *testing.T) (*Store, db.RecordFindingInput, string) {
	t.Helper()
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN is required")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	task, err := pg.CreateTask("evidence "+t.Name(), "fixtures", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.DeleteFindingsByTask(task.ID); pg.DeleteTask(task.ID) })
	root := t.TempDir()
	tr, err := traffic.Open(filepath.Join(root, "traffic"), ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	store := New(pg, tr, filepath.Join(root, "evidence"))
	in := db.RecordFindingInput{TaskID: task.ID, ExplorationID: task.ExplorationID, Worker: "test", VulnClass: "TEST", Name: "fixture", Severity: "low", Summary: "test"}
	return store, in, root
}

// seedExchange inserts one captured exchange. With spill the body lives in the
// traffic CAS and the inline column only carries a preview.
func seedExchange(t *testing.T, s *Store, id string, body []byte, spill bool) {
	t.Helper()
	inline := body
	var blob any
	if spill {
		sum := sha256.Sum256(body)
		hash := hex.EncodeToString(sum[:])
		blob = hash
		path := filepath.Join(filepath.Dir(s.Dir), "traffic", "_blobs", "sha256", hash[:2], hash+".bin")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		inline = []byte("TRUNCATED PREVIEW")
	}
	_, err := s.Traffic.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path) VALUES(?,?,'fixture.local','POST','/test',?,200,'application/octet-stream',2,?,'')`,
		id, time.Now().Unix(), "https://fixture.local/"+id, len(body))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Traffic.DB().Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,resp_head,resp_body,resp_blob) VALUES(?,?,?,?,?,?)`,
		id, "POST /test HTTP/1.1\nHost: fixture.local\n", []byte("{}"), "HTTP 200\nContent-Type: application/octet-stream\n", inline, blob)
	if err != nil {
		t.Fatal(err)
	}
}

func readBinding(t *testing.T, s *Store, findingID, bindingID int64) []byte {
	t.Helper()
	var got []byte
	err := s.WithBinding(context.Background(), findingID, bindingID, func(b db.FindingTrafficBinding) error {
		f, _, err := s.OpenBody(b.Snapshot, "response")
		if err != nil {
			return err
		}
		defer f.Close()
		got, err = io.ReadAll(f)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRecordBindsRolesAndSurvivesTrafficDeletion(t *testing.T) {
	s, in, _ := newFixture(t)
	ctx := context.Background()
	body := bytes.Repeat([]byte{0, 1, 2, 255, 'a', 'b'}, 180000)
	for i := range 3 {
		seedExchange(t, s, fmt.Sprint(i), body, i == 2)
	}
	r, err := s.Record(ctx, in, []db.TrafficRef{
		{TrafficID: "0", Role: "baseline", Note: "normal"},
		{TrafficID: "1", Role: "proof", Note: "proof"},
		{TrafficID: "2", Role: "verification", Note: "binary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Traffic.Bindings) != 3 || r.Traffic.Version != 1 {
		t.Fatalf("record=%+v", r)
	}
	again, err := s.Bind(ctx, r.FindingID, []db.TrafficRef{{TrafficID: "1", Note: "overwrite attempt"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Bindings) != 3 || again.Version != 1 || again.Bindings[1].Note != "proof" {
		t.Fatalf("duplicate bind changed state: %+v", again)
	}
	other, err := s.Record(ctx, in, []db.TrafficRef{{TrafficID: "2"}})
	if err != nil {
		t.Fatal(err)
	}
	if other.Traffic.Bindings[0].SnapshotID != r.Traffic.Bindings[2].SnapshotID {
		t.Fatal("identical body did not share a snapshot")
	}
	if _, err := s.Traffic.DeleteHost("fixture.local"); err != nil {
		t.Fatal(err)
	}
	for _, b := range r.Traffic.Bindings {
		if got := readBinding(t, s, r.FindingID, b.ID); !bytes.Equal(got, body) {
			t.Fatalf("binding %d body differs: %d bytes", b.ID, len(got))
		}
	}
}

func TestBindingLookupFailure(t *testing.T) {
	s, in, _ := newFixture(t)
	ctx := context.Background()
	r, err := s.Record(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Binding(ctx, r.FindingID, 12345); !errors.Is(err, db.ErrEvidenceNotFound) {
		t.Fatalf("missing binding: %v", err)
	}
}

func TestCopySnapshotsVerifiesExistingTarget(t *testing.T) {
	s, in, _ := newFixture(t)
	ctx := context.Background()
	seedExchange(t, s, "copy", []byte("copied body"), false)
	r, err := s.Record(ctx, in, []db.TrafficRef{{TrafficID: "copy"}})
	if err != nil {
		t.Fatal(err)
	}
	snap := r.Traffic.Bindings[0].Snapshot
	dest := t.TempDir()
	for range 2 {
		if err := s.CopySnapshots(ctx, []db.TrafficEvidenceSnapshot{snap}, dest); err != nil {
			t.Fatal(err)
		}
	}
	f, _, err := s.OpenBody(snap, "response")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte("copied body")) {
		t.Fatalf("source body changed: %q", got)
	}
}

func TestReportVersionCompareAndSwap(t *testing.T) {
	s, in, _ := newFixture(t)
	ctx := context.Background()
	seedExchange(t, s, "cas", []byte("body"), false)
	r, err := s.Record(ctx, in, []db.TrafficRef{{TrafficID: "cas"}})
	if err != nil {
		t.Fatal(err)
	}
	v := r.Traffic.Version
	if _, err = s.DB.SetFindingReportVersionByNodeID(ctx, r.NodeID, "report", &v); err != nil {
		t.Fatal(err)
	}
	note := "updated"
	if err = s.DB.EditFindingTraffic(ctx, r.FindingID, r.Traffic.Bindings[0].ID, v, nil, &note, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.SetFindingReportVersionByNodeID(ctx, r.NodeID, "stale report", &v); !errors.Is(err, db.ErrEvidenceConflict) {
		t.Fatalf("stale report version accepted: %v", err)
	}
	f, err := s.DB.GetFinding(r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	if f.Report != "report" || f.EvidenceVersion == f.ReportEvidenceVersion || f.TrafficCount != 1 {
		t.Fatalf("finding state: %+v", f)
	}
	if err = s.DB.EditFindingTraffic(ctx, r.FindingID, r.Traffic.Bindings[0].ID, v, nil, nil, true, nil); !errors.Is(err, db.ErrEvidenceConflict) {
		t.Fatalf("stale delete accepted: %v", err)
	}
	if _, err = s.DB.SetFindingReportByNodeID(r.NodeID, "legacy report"); err != nil {
		t.Fatal(err)
	}
	f, err = s.DB.GetFinding(r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	if f.ReportEvidenceVersion != -1 {
		t.Fatal("legacy report claimed a current evidence version")
	}
}

func TestRecordFailuresAreAtomic(t *testing.T) {
	s, in, root := newFixture(t)
	ctx := context.Background()
	seedExchange(t, s, "valid", []byte("OK"), false)
	countRows := func() (findings, nodes int) {
		s.DB.QueryRow(`SELECT count(*) FROM findings WHERE task_id=$1`, in.TaskID).Scan(&findings)
		s.DB.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='finding'`, in.ExplorationID).Scan(&nodes)
		return
	}
	cases := []struct {
		name   string
		mutate func(t *testing.T, local *Store, refs *[]db.TrafficRef, input *db.RecordFindingInput)
	}{
		{"absent_traffic", func(t *testing.T, _ *Store, refs *[]db.TrafficRef, _ *db.RecordFindingInput) {
			*refs = []db.TrafficRef{{TrafficID: "valid"}, {TrafficID: "absent"}}
		}},
		{"truncated_body", func(t *testing.T, local *Store, refs *[]db.TrafficRef, _ *db.RecordFindingInput) {
			seedExchange(t, local, "broken", []byte("more than preview"), false)
			if _, err := local.Traffic.DB().Exec(`UPDATE exchange_bodies SET resp_body=? WHERE id='broken'`, []byte("x")); err != nil {
				t.Fatal(err)
			}
			*refs = []db.TrafficRef{{TrafficID: "valid"}, {TrafficID: "broken"}}
		}},
		{"unwritable_store", func(t *testing.T, local *Store, refs *[]db.TrafficRef, _ *db.RecordFindingInput) {
			local.Dir = filepath.Join(root, "plain-file")
			if err := os.WriteFile(local.Dir, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			*refs = []db.TrafficRef{{TrafficID: "valid"}}
		}},
		{"sql_failure", func(t *testing.T, _ *Store, refs *[]db.TrafficRef, input *db.RecordFindingInput) {
			input.AssetIDs = []int64{9223372036854775807}
			*refs = []db.TrafficRef{{TrafficID: "valid"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := in
			refs := []db.TrafficRef(nil)
			local := *s
			tc.mutate(t, &local, &refs, &input)
			if _, err := local.Record(ctx, input, refs); err == nil {
				t.Fatal("expected failure")
			}
			if findings, nodes := countRows(); findings != 0 || nodes != 0 {
				t.Fatalf("partial record: findings=%d nodes=%d", findings, nodes)
			}
		})
	}
}

func TestLegacyTrafficAndEmptyRefs(t *testing.T) {
	s, in, root := newFixture(t)
	ctx := context.Background()
	legacy := filepath.Join(root, "traffic", "legacy")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "request.http"), []byte("GET / HTTP/1.1\nHost: old.local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "response.http"), []byte("HTTP 200\n\nlegacy body"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Traffic.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path) VALUES('old',1,'old.local','GET','/','http://old.local/',200,'text/plain',0,11,'legacy')`)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Record(ctx, in, []db.TrafficRef{{TrafficID: "old"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := readBinding(t, s, r.FindingID, r.Traffic.Bindings[0].ID); !bytes.Contains(got, []byte("legacy body")) {
		t.Fatalf("legacy body=%q", got)
	}
	if _, err := s.Record(ctx, in, nil); err != nil {
		t.Fatal("reference-free finding:", err)
	}
}

func TestConcurrentBindsCollapse(t *testing.T) {
	s, in, _ := newFixture(t)
	ctx := context.Background()
	seedExchange(t, s, "race", bytes.Repeat([]byte("large"), 90000), true)
	r, err := s.Record(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Bind(ctx, r.FindingID, []db.TrafficRef{{TrafficID: "race"}})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.DB.GetFindingTraffic(ctx, r.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Bindings) != 1 || list.Version != 1 {
		t.Fatalf("duplicate bindings after race: %+v", list)
	}
	wg.Add(2)
	go func() { defer wg.Done(); s.Bind(ctx, r.FindingID, []db.TrafficRef{{TrafficID: "race"}}) }()
	go func() { defer wg.Done(); s.Traffic.DeleteHost("fixture.local") }()
	wg.Wait()
	if got := readBinding(t, s, r.FindingID, list.Bindings[0].ID); len(got) == 0 {
		t.Fatal("bound body unreadable after host deletion race")
	}
}

func TestGCGraceRestoreAndTamper(t *testing.T) {
	s, in, _ := newFixture(t)
	ctx := context.Background()
	seedExchange(t, s, "gc", []byte("unique unreferenced gc body"), false)
	r, err := s.Record(ctx, in, []db.TrafficRef{{TrafficID: "gc"}})
	if err != nil {
		t.Fatal(err)
	}
	snap := r.Traffic.Bindings[0].Snapshot
	archive := t.TempDir()
	if err = s.CopySnapshots(ctx, []db.TrafficEvidenceSnapshot{snap}, archive); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.DeleteFinding(r.FindingID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err = s.Collect(ctx, now); err != nil {
		t.Fatal(err)
	}
	bodyPath, err := hashPath(s.Dir, snap.RespHash)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Collect(ctx, now.Add(23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(bodyPath); err != nil {
		t.Fatal("grace period ignored:", err)
	}
	if err = s.Collect(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(bodyPath); !os.IsNotExist(err) {
		t.Fatal("orphan survived:", err)
	}

	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.WithInstalledSnapshots(ctx, []db.TrafficEvidenceSnapshot{snap}, archive, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = s.Collect(short, now.Add(72*time.Hour))
	cancel()
	close(release)
	if err == nil {
		t.Fatal("GC entered while restore held the lock")
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(bodyPath); err != nil {
		t.Fatal("restored body vanished:", err)
	}

	tampered := snap
	tampered.URL = "http://tampered.local/"
	if err = s.InstallSnapshots(ctx, []db.TrafficEvidenceSnapshot{tampered}, archive); err == nil {
		t.Fatal("tampered snapshot id accepted")
	}
}

func TestHashPath(t *testing.T) {
	good := strings.Repeat("ab", 32)
	got, err := hashPath("/x", good)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("/x", "blobs", "ab", good+".bin"); got != want {
		t.Fatalf("path=%q want %q", got, want)
	}
	for _, bad := range []string{"", "abc", strings.ToUpper(good), strings.Repeat("z", 64)} {
		if _, err := hashPath("/x", bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestVerifyFileRejectsMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body")
	body := []byte("payload")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	if err := verifyFile(path, hash, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	if err := verifyFile(path, hash, int64(len(body))+1); err == nil {
		t.Fatal("accepted wrong length")
	}
	if err := verifyFile(path, strings.Repeat("0", 64), int64(len(body))); err == nil {
		t.Fatal("accepted wrong hash")
	}
	if err := verifyFile(path+".missing", hash, int64(len(body))); err == nil {
		t.Fatal("accepted missing file")
	}
}

func TestOpenBodySideValidation(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if _, _, err := s.OpenBody(db.TrafficEvidenceSnapshot{}, "body"); err == nil {
		t.Fatal("accepted unknown side")
	}
	body := []byte("abc")
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	path, err := hashPath(s.Dir, hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	snap := db.TrafficEvidenceSnapshot{ReqHash: hash, ReqLen: int64(len(body))}
	f, length, err := s.OpenBody(snap, "request")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if length != int64(len(body)) {
		t.Fatalf("length=%d", length)
	}
}
