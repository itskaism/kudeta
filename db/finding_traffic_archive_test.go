// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestFindingTrafficLegacyArchiveDefaults(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	if err := d.EnsureLLMRecordsTable(); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			task, err := d.CreateTask("legacy archive evidence", "fixture", nil, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				d.Exec(`DELETE FROM task_archives WHERE task_id=$1`, task.ID)
				d.DeleteTask(task.ID)
			}()
			finding, err := d.Exploration(task.ExplorationID).RecordFinding(t.Context(), RecordFindingInput{
				TaskID: task.ID, ExplorationID: task.ExplorationID, Summary: "legacy", Severity: SeverityLow,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.SetPaused(task.ID, true); err != nil {
				t.Fatal(err)
			}
			archive, err := d.QueueTaskArchive(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.ClaimTaskArchiveJob(t.Context()); err != nil {
				t.Fatal(err)
			}
			snapshot, err := d.SnapshotTaskArchive(task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.CompleteTaskArchive(archive.ID, snapshot, "/tmp/legacy-evidence.tar.zst", "fixture", 1, 1); err != nil {
				t.Fatal(err)
			}
			snapshot.FormatVersion = version
			delete(snapshot.Tables, "finding_traffic_bindings")
			delete(snapshot.Tables, "traffic_evidence_snapshots")
			var rows []map[string]any
			if err := json.Unmarshal(snapshot.Tables["findings"], &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				delete(row, "evidence_version")
				delete(row, "report_evidence_version")
			}
			snapshot.Tables["findings"], _ = json.Marshal(rows)
			if _, err := d.QueueTaskArchiveRestore(archive.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := d.ClaimTaskArchiveJob(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := d.RestoreTaskArchive(archive.ID, snapshot, 0); err != nil {
				t.Fatal(err)
			}
			got, err := d.GetFindingTraffic(t.Context(), finding.FindingID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Version != 0 || got.ReportVersion != 0 || len(got.Bindings) != 0 {
				t.Fatalf("legacy versions: %+v", got)
			}
		})
	}
}

func TestArchiveEvidenceSnapshots(t *testing.T) {
	snapshot := &TaskArchiveSnapshot{FormatVersion: 3, Tables: map[string]json.RawMessage{
		"traffic_evidence_snapshots": json.RawMessage(`[]`),
	}}
	if got, err := ArchiveEvidenceSnapshots(snapshot); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	snap := trafficSnapshot("archived")
	raw, _ := json.Marshal([]TrafficEvidenceSnapshot{snap})
	snapshot.Tables["traffic_evidence_snapshots"] = raw
	got, err := ArchiveEvidenceSnapshots(snapshot)
	if err != nil || len(got) != 1 || got[0].ID != snap.ID {
		t.Fatalf("decode: %+v %v", got, err)
	}
	snapshot.FormatVersion = 2
	if _, err := ArchiveEvidenceSnapshots(snapshot); !errors.Is(err, ErrTaskArchiveFormatMismatch) {
		t.Fatalf("old format: %v", err)
	}
	snapshot.FormatVersion = 3
	snapshot.Tables["traffic_evidence_snapshots"] = json.RawMessage(`{}`)
	if got, err := ArchiveEvidenceSnapshots(snapshot); err != nil || len(got) != 0 {
		t.Fatalf("unparsable rows count as empty: %+v %v", got, err)
	}
	snapshot.Tables["traffic_evidence_snapshots"] = json.RawMessage(`[1]`)
	if _, err := ArchiveEvidenceSnapshots(snapshot); err == nil {
		t.Fatal("malformed element accepted")
	}
}

func TestNormalizeArchivedFindingVersions(t *testing.T) {
	raw := json.RawMessage(`[{"id":1,"evidence_version":4,"report_evidence_version":null},{"id":2}]`)
	normalized, err := normalizeArchivedFindingVersions(raw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(normalized, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0]["evidence_version"] != float64(4) || rows[0]["report_evidence_version"] != float64(0) ||
		rows[1]["evidence_version"] != float64(0) || rows[1]["report_evidence_version"] != float64(0) {
		t.Fatalf("normalized: %s", normalized)
	}
	if _, err := normalizeArchivedFindingVersions(json.RawMessage(`{`)); err == nil {
		t.Fatal("malformed json accepted")
	}
}

func TestRestoreFindingTrafficTx(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()
	task, err := d.CreateTask("restore evidence", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	findingID, err := d.AddFinding(task.ID, 0, "X", "", SeverityLow, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := trafficSnapshot("restored")
	t.Cleanup(func() { d.Exec(`DELETE FROM traffic_evidence_snapshots WHERE id=$1`, snap.ID) })
	snapshotJSON, _ := json.Marshal([]TrafficEvidenceSnapshot{snap})

	restore := func(t *testing.T, snapshot *TaskArchiveSnapshot) error {
		t.Helper()
		tx, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := restoreFindingTrafficTx(tx, snapshot); err != nil {
			return err
		}
		return tx.Commit()
	}

	t.Run("valid", func(t *testing.T) {
		var bindingID int64
		if err := d.QueryRow(`SELECT COALESCE(MAX(id),0)+1 FROM finding_traffic_bindings`).Scan(&bindingID); err != nil {
			t.Fatal(err)
		}
		snapshot := &TaskArchiveSnapshot{FormatVersion: 3, TaskID: task.ID, Tables: map[string]json.RawMessage{
			"traffic_evidence_snapshots": snapshotJSON,
			"finding_traffic_bindings":   json.RawMessage(fmt.Sprintf(`[{"id":%d,"finding_id":%d,"snapshot_id":%q,"role":"proof","note":"kept","position":0,"created_at":"2026-01-01T00:00:00Z"}]`, bindingID, findingID, snap.ID)),
		}}
		if err := restore(t, snapshot); err != nil {
			t.Fatal(err)
		}
		traffic, err := d.GetFindingTraffic(t.Context(), findingID)
		if err != nil || len(traffic.Bindings) != 1 || traffic.Bindings[0].Role != "proof" || traffic.Bindings[0].Note != "kept" {
			t.Fatalf("restored: %+v %v", traffic, err)
		}
		var unreferenced sql.NullTime
		if err := d.QueryRow(`SELECT unreferenced_at FROM traffic_evidence_snapshots WHERE id=$1`, snap.ID).Scan(&unreferenced); err != nil || unreferenced.Valid {
			t.Fatalf("unreferenced mark: %+v %v", unreferenced, err)
		}
		if _, err := d.Exec(`DELETE FROM finding_traffic_bindings WHERE finding_id=$1`, findingID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("duplicate snapshot", func(t *testing.T) {
		dup, _ := json.Marshal([]TrafficEvidenceSnapshot{snap, snap})
		err := restore(t, &TaskArchiveSnapshot{FormatVersion: 3, TaskID: task.ID, Tables: map[string]json.RawMessage{
			"traffic_evidence_snapshots": dup,
		}})
		if err == nil {
			t.Fatal("duplicate accepted")
		}
	})
	t.Run("binding needs v3", func(t *testing.T) {
		err := restore(t, &TaskArchiveSnapshot{FormatVersion: 2, TaskID: task.ID, Tables: map[string]json.RawMessage{
			"finding_traffic_bindings": json.RawMessage(`[]`),
		}})
		if err != nil {
			t.Fatalf("empty legacy bindings must pass: %v", err)
		}
		err = restore(t, &TaskArchiveSnapshot{FormatVersion: 2, TaskID: task.ID, Tables: map[string]json.RawMessage{
			"finding_traffic_bindings": json.RawMessage(fmt.Sprintf(`[{"finding_id":%d,"snapshot_id":"x","role":"proof"}]`, findingID)),
		}})
		if !errors.Is(err, ErrTaskArchiveFormatMismatch) {
			t.Fatalf("v2 binding: %v", err)
		}
	})
	t.Run("invalid rows", func(t *testing.T) {
		for name, row := range map[string]string{
			"missing finding":  `{"snapshot_id":"` + snap.ID + `","role":"proof"}`,
			"unknown snapshot": fmt.Sprintf(`{"finding_id":%d,"snapshot_id":"unknown","role":"proof"}`, findingID),
			"bad role":         fmt.Sprintf(`{"finding_id":%d,"snapshot_id":%q,"role":"primary"}`, findingID, snap.ID),
			"foreign finding":  fmt.Sprintf(`{"finding_id":%d,"snapshot_id":%q,"role":"proof"}`, 999000666, snap.ID),
		} {
			err := restore(t, &TaskArchiveSnapshot{FormatVersion: 3, TaskID: task.ID, Tables: map[string]json.RawMessage{
				"traffic_evidence_snapshots": snapshotJSON,
				"finding_traffic_bindings":   json.RawMessage("[" + row + "]"),
			}})
			if err == nil {
				t.Fatalf("%s accepted", name)
			}
		}
	})
	t.Run("tampered snapshot", func(t *testing.T) {
		tampered := snap
		tampered.URL = "https://tampered/"
		raw, _ := json.Marshal([]TrafficEvidenceSnapshot{tampered})
		err := restore(t, &TaskArchiveSnapshot{FormatVersion: 3, TaskID: task.ID, Tables: map[string]json.RawMessage{
			"traffic_evidence_snapshots": raw,
		}})
		if err == nil {
			t.Fatal("hash mismatch accepted")
		}
	})
}
