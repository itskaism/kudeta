// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func trafficSnapshot(label string) TrafficEvidenceSnapshot {
	s := TrafficEvidenceSnapshot{
		SourceTrafficID: label,
		CapturedAt:      1700000000,
		URL:             "https://evidence.test/" + label,
		Method:          "GET",
		Status:          200,
		ContentType:     "text/plain",
		ReqHead:         "GET / HTTP/1.1\n",
		RespHead:        "HTTP/1.1 200 OK\n",
		ReqHash:         strings.Repeat("a", 64),
		RespHash:        strings.Repeat("b", 64),
		ReqLen:          3,
		RespLen:         5,
	}
	s.ID = TrafficSnapshotID(s)
	return s
}

func preparedEvidence(label, role, note string) PreparedTrafficEvidence {
	return PreparedTrafficEvidence{
		Ref:      TrafficRef{TrafficID: label, Role: role, Note: note},
		Snapshot: trafficSnapshot(label),
	}
}

func TestFindingEvidenceLockNamespace(t *testing.T) {
	for _, reserved := range []int64{7337741001, 7337741002, 7337741003} {
		if findingEvidenceLockKey == reserved {
			t.Fatalf("evidence lock collides with %d", reserved)
		}
	}
}

func TestTrafficSnapshotNormalizationAndID(t *testing.T) {
	snapshot := trafficSnapshot("normal")
	if len(snapshot.ID) != 64 || snapshot.ID != strings.ToLower(snapshot.ID) {
		t.Fatalf("id is not lowercase hex: %q", snapshot.ID)
	}
	if TrafficSnapshotID(snapshot) != snapshot.ID {
		t.Fatal("id is not stable")
	}
	differing := snapshot
	differing.URL = "https://changed.test/"
	if TrafficSnapshotID(differing) == snapshot.ID {
		t.Fatal("url does not participate in the id")
	}
	differing = snapshot
	differing.CreatedAt = time.Now()
	if TrafficSnapshotID(differing) != snapshot.ID {
		t.Fatal("created_at must be cleared")
	}
	differing = snapshot
	differing.ID = "other"
	if TrafficSnapshotID(differing) != snapshot.ID {
		t.Fatal("id must be cleared")
	}

	raw := trafficSnapshot("raw")
	raw.URL = "https://x/\xff"
	raw.ReqHead = "X:\x00"
	normalized := raw.Normalize()
	if strings.ContainsRune(normalized.URL, '\xff') || strings.ContainsRune(normalized.ReqHead, '\x00') {
		t.Fatalf("not normalized: %+v", normalized)
	}
	raw.ID = TrafficSnapshotID(raw)
	normalized = raw.Normalize()
	normalized.ID = raw.ID
	if TrafficSnapshotID(normalized) != raw.ID {
		t.Fatal("id must be computed over normalized bytes")
	}
	if normalized.ReqHash != raw.ReqHash || normalized.RespLen != raw.RespLen || !normalized.CreatedAt.Equal(raw.CreatedAt) {
		t.Fatalf("normalize touched non-text fields: %+v", normalized)
	}
}

func TestNormalizeTrafficRefs(t *testing.T) {
	for _, tc := range []struct {
		name string
		refs []TrafficRef
	}{
		{"empty id", []TrafficRef{{TrafficID: " "}}},
		{"bad role", []TrafficRef{{TrafficID: "a", Role: "primary"}}},
	} {
		if _, err := NormalizeTrafficRefs(tc.refs); err == nil {
			t.Fatalf("%s accepted", tc.name)
		}
	}
	refs, err := NormalizeTrafficRefs([]TrafficRef{
		{TrafficID: " a ", Note: "first"},
		{TrafficID: "b"},
		{TrafficID: "a", Role: "proof", Note: "duplicate"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].TrafficID != "a" || refs[0].Role != "supporting" || refs[1].Role != "supporting" {
		t.Fatalf("normalized: %+v", refs)
	}
	if refs[0].Note != "first" {
		t.Fatalf("duplicate overwrote the first ref: %+v", refs)
	}
	for _, role := range []string{"baseline", "proof", "verification", "supporting"} {
		if !ValidTrafficRole(role) {
			t.Fatalf("role %q rejected", role)
		}
	}
	if ValidTrafficRole("other") {
		t.Fatal("unknown role accepted")
	}
}

func TestEvidenceLockCASAndArchiveState(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	task, err := d.CreateTask("evidence cas", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	id, err := d.AddFinding(task.ID, 0, "X", "", SeverityLow, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE findings SET evidence_version=3 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockFindingEvidenceTx(tx, id, nil)
	}); err != nil {
		t.Fatal(err)
	}
	stale := int64(2)
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockFindingEvidenceTx(tx, id, &stale)
	}); !errors.Is(err, ErrEvidenceConflict) {
		t.Fatalf("stale lock: %v", err)
	}
	current := int64(3)
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockFindingEvidenceTx(tx, id, &current)
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockFindingEvidenceTx(tx, 999000444, nil)
	}); !errors.Is(err, ErrFindingNotFound) {
		t.Fatalf("missing finding: %v", err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockTaskEvidenceTx(tx, 0)
	}); err != nil {
		t.Fatal(err)
	}
	var archiveID int64
	if err := d.QueryRow(`INSERT INTO task_archives(task_id,state) VALUES($1,'ready') RETURNING id`, task.ID).Scan(&archiveID); err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM task_archives WHERE id=$1`, archiveID)
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockTaskEvidenceTx(tx, task.ID)
	}); !errors.Is(err, ErrTaskArchiveState) {
		t.Fatalf("archived task allowed a write: %v", err)
	}
	if _, err := d.Exec(`UPDATE task_archives SET state='archive_failed' WHERE id=$1`, archiveID); err != nil {
		t.Fatal(err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return LockTaskEvidenceTx(tx, task.ID)
	}); err != nil {
		t.Fatalf("failed archive must allow a write: %v", err)
	}
}

func TestAddEditFindingTraffic(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	task, err := d.CreateTask("traffic edit", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	id, err := d.AddFinding(task.ID, 0, "X", "", SeverityLow, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}

	err = d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return AddFindingTrafficTx(tx, id, []PreparedTrafficEvidence{
			preparedEvidence("one", "baseline", "first"),
			preparedEvidence("two", "proof", "second"),
			preparedEvidence("one", "verification", "duplicate"),
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	traffic, err := d.GetFindingTraffic(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if traffic.Version != 1 || len(traffic.Bindings) != 2 {
		t.Fatalf("traffic: %+v", traffic)
	}
	if traffic.Bindings[0].Role != "baseline" || traffic.Bindings[0].Note != "first" || traffic.Bindings[0].Position != 0 ||
		traffic.Bindings[1].Position != 1 {
		t.Fatalf("bindings: %+v", traffic.Bindings)
	}
	if traffic.Bindings[0].Snapshot.URL == "" || traffic.Bindings[0].SnapshotID == "" {
		t.Fatalf("snapshot not joined: %+v", traffic.Bindings[0])
	}
	if _, err := d.Exec(`UPDATE traffic_evidence_snapshots SET unreferenced_at=now() WHERE id=$1`,
		traffic.Bindings[0].SnapshotID); err != nil {
		t.Fatal(err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		return AddFindingTrafficTx(tx, id, []PreparedTrafficEvidence{preparedEvidence("one", "proof", "again")})
	}); err != nil {
		t.Fatal(err)
	}
	traffic, _ = d.GetFindingTraffic(t.Context(), id)
	if traffic.Version != 1 || len(traffic.Bindings) != 2 {
		t.Fatalf("duplicate bind changed state: %+v", traffic)
	}
	var unreferenced sql.NullTime
	if err := d.QueryRow(`SELECT unreferenced_at FROM traffic_evidence_snapshots WHERE id=$1`,
		traffic.Bindings[0].SnapshotID).Scan(&unreferenced); err != nil || unreferenced.Valid {
		t.Fatalf("unreferenced mark not cleared: %+v %v", unreferenced, err)
	}
	if _, err := d.GetFindingTraffic(t.Context(), 999000555); !errors.Is(err, ErrFindingNotFound) {
		t.Fatalf("missing finding: %v", err)
	}

	version := traffic.Version
	if err := d.EditFindingTraffic(t.Context(), id, traffic.Bindings[0].ID, version-1, nil, nil, false, nil); !errors.Is(err, ErrEvidenceConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	role, note := "verification", "updated"
	if err := d.EditFindingTraffic(t.Context(), id, traffic.Bindings[0].ID, version, &role, &note, false, nil); err != nil {
		t.Fatal(err)
	}
	traffic, _ = d.GetFindingTraffic(t.Context(), id)
	if traffic.Version != 2 || traffic.Bindings[0].Role != role || traffic.Bindings[0].Note != note {
		t.Fatalf("edit: %+v", traffic)
	}
	badRole := "bogus"
	if err := d.EditFindingTraffic(t.Context(), id, traffic.Bindings[0].ID, traffic.Version, &badRole, nil, false, nil); err == nil {
		t.Fatal("bad role accepted")
	}
	if err := d.EditFindingTraffic(t.Context(), id, 999000777, traffic.Version, nil, nil, false, nil); !errors.Is(err, ErrEvidenceNotFound) {
		t.Fatalf("missing binding: %v", err)
	}

	first, second := traffic.Bindings[0].ID, traffic.Bindings[1].ID
	if err := d.EditFindingTraffic(t.Context(), id, 0, traffic.Version, nil, nil, false, []int64{first}); !errors.Is(err, ErrEvidenceConflict) {
		t.Fatalf("short order: %v", err)
	}
	if err := d.EditFindingTraffic(t.Context(), id, 0, traffic.Version, nil, nil, false, []int64{999000777, second}); !errors.Is(err, ErrEvidenceConflict) {
		t.Fatalf("unknown order id: %v", err)
	}
	if err := d.EditFindingTraffic(t.Context(), id, 0, traffic.Version, nil, nil, false, []int64{second, first}); err != nil {
		t.Fatal(err)
	}
	traffic, _ = d.GetFindingTraffic(t.Context(), id)
	if traffic.Version != 3 || traffic.Bindings[0].ID != second || traffic.Bindings[1].ID != first {
		t.Fatalf("order: %+v", traffic)
	}
	if err := d.EditFindingTraffic(t.Context(), id, first, traffic.Version, nil, nil, true, nil); err != nil {
		t.Fatal(err)
	}
	traffic, _ = d.GetFindingTraffic(t.Context(), id)
	if len(traffic.Bindings) != 1 || traffic.Version != 4 {
		t.Fatalf("delete: %+v", traffic)
	}
}

func TestRecordFindingTxValidationAndRollback(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	task, err := d.CreateTask("record finding", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)

	in := RecordFindingInput{TaskID: task.ID, ExplorationID: task.ExplorationID,
		VulnClass: "XSS", Name: "name", Severity: SeverityHigh, Summary: "s", Evidence: "e", Worker: "worker"}
	recorded, err := store.RecordFinding(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteFinding(recorded.FindingID)
	if recorded.NodeID <= 0 || recorded.FindingID <= 0 || recorded.Traffic == nil || recorded.Traffic.Version != 0 {
		t.Fatalf("recorded: %+v", recorded)
	}
	node, err := store.GetNode(recorded.NodeID)
	if err != nil || node == nil || node.Kind != KindFinding || node.Priority != 9 || node.State != "confirmed" || node.Origin != "worker" {
		t.Fatalf("node: %+v %v", node, err)
	}
	if got, err := d.FindingIDByNodeID(recorded.NodeID); err != nil || got != recorded.FindingID {
		t.Fatalf("by node: %d %v", got, err)
	}

	badExploration := in
	badExploration.ExplorationID++
	if err := store.db.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		_, err := RecordFindingTx(t.Context(), tx, badExploration, nil)
		return err
	}); err == nil || !strings.Contains(err.Error(), "exploration") {
		t.Fatalf("exploration mismatch accepted: %v", err)
	}
	badIntent := in
	badIntent.IntentID = recorded.NodeID
	if _, err := store.RecordFinding(t.Context(), badIntent); err == nil || !strings.Contains(err.Error(), "intent_id") {
		t.Fatalf("non-intent: %v", err)
	}

	before := recorded.NodeID
	broken := []PreparedTrafficEvidence{{Ref: TrafficRef{TrafficID: "x"}, Snapshot: TrafficEvidenceSnapshot{ID: "not-a-hash"}}}
	if _, err := store.RecordFinding(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if err := store.db.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		_, err := RecordFindingTx(t.Context(), tx, in, broken)
		return err
	}); err == nil {
		t.Fatal("bad snapshot accepted")
	}
	var nodes, findings int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='finding'`, task.ExplorationID).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM findings WHERE task_id=$1`, task.ID).Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if nodes != 2 || findings != 2 {
		t.Fatalf("rollback left rows: nodes=%d findings=%d before=%d", nodes, findings, before)
	}
}

func TestPopulateFindingTrafficIDs(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	task, err := d.CreateTask("populate ids", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	nodeA, err := store.AddNode(KindFinding, map[string]any{"summary": "a"}, 5, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	nodeB, err := store.AddNode(KindIntent, map[string]any{"summary": "b"}, 5, "open", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.AddFinding(task.ID, nodeA, "X", "", SeverityLow, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := store.GetNode(nodeA)
	b, _ := store.GetNode(nodeB)
	duplicate, _ := store.GetNode(nodeA)
	if err := store.PopulateFindingTrafficIDs([]*Node{a, nil, b, duplicate}); err != nil {
		t.Fatal(err)
	}
	if a.FindingID != id || a.FindingNodeID != nodeA || a.TrafficCount != 0 {
		t.Fatalf("populated: %+v", a)
	}
	if b.FindingID != 0 {
		t.Fatalf("intent populated: %+v", b)
	}
	if err := store.PopulateFindingTrafficIDs(nil); err != nil {
		t.Fatal(err)
	}
}

func TestWithEvidenceTxCommitAndRollback(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	probe := fmt.Sprintf("evidence_tx_probe_%d", time.Now().UnixNano())
	if _, err := d.Exec(`CREATE TABLE ` + probe + `(v int)`); err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DROP TABLE ` + probe)
	sentinel := errors.New("abort")
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO ` + probe + ` VALUES(1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO ` + probe + ` VALUES(2)`); err != nil {
			return err
		}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("fn error: %v", err)
	}
	var rows int
	if err := d.QueryRow(`SELECT count(*) FROM ` + probe).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("probe rows=%d err=%v", rows, err)
	}
	if err := d.WithEvidenceTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO `+probe+` VALUES($1)`, "text")
		return err
	}); err == nil {
		t.Fatal("bad insert committed")
	}
	var max int
	if err := d.QueryRow(`SELECT COALESCE(MAX(v),0) FROM ` + probe).Scan(&max); err != nil || max != 1 {
		t.Fatalf("max=%d err=%v", max, err)
	}
}
