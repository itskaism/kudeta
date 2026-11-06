// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestInheritedDTOsKeepProvenance(t *testing.T) {
	created := time.Date(2026, time.August, 19, 12, 0, 0, 0, time.UTC)
	node := &db.Node{
		ID:           41,
		Kind:         db.KindFinding,
		Payload:      json.RawMessage(`{"vulnclass":"xss","severity":"high"}`),
		State:        "confirmed",
		CreatedAt:    created,
		SourceTaskID: 7,
		Inherited:    true,
	}

	nodeDTO := taskNodeDTO(node)
	if !nodeDTO.Inherited || nodeDTO.SourceTaskID != "7" {
		t.Fatalf("node provenance lost: %+v", nodeDTO)
	}

	findings := findingDTOsForOwner("7", "source task", []*db.Node{node}, nil, nil)
	if len(findings) != 1 || !findings[0].Inherited ||
		findings[0].SourceTaskID != "7" || findings[0].TaskID != "7" {
		t.Fatalf("finding provenance lost: %+v", findings)
	}

	intentID := int64(44)
	activity := activityDTO(db.Activity{
		ID: 45, NodeID: &intentID, CreatedAt: created, SourceTaskID: 7, Inherited: true,
	})
	if !activity.Inherited || activity.SourceTaskID != "7" || activity.IntentID != "44" {
		t.Fatalf("activity provenance lost: %+v", activity)
	}

	ref := coverageAssetRefDTO(db.AssetRef{
		ID: 46, Kind: db.KindFact, State: "confirmed", Summary: "fact", SourceTaskID: 7, Inherited: true,
	})
	if !ref.Inherited || ref.SourceTaskID != "7" {
		t.Fatalf("asset-ref provenance lost: %+v", ref)
	}
}

func TestInheritedIntentResultStates(t *testing.T) {
	for _, state := range []string{"done", "blocked", "exhausted", "stopped"} {
		if !inheritedIntentResult(state) {
			t.Errorf("%q should count as inherited history", state)
		}
	}
	for _, state := range []string{"open", "running", ""} {
		if inheritedIntentResult(state) {
			t.Errorf("%q must stay out of inherited history", state)
		}
	}
}

func TestInheritedGraphSnapshotHidesLiveIntents(t *testing.T) {
	nodes := []*db.Node{
		{ID: 1, Kind: db.KindFact, State: "confirmed"},
		{ID: 2, Kind: db.KindIntent, State: "running"},
		{ID: 3, Kind: db.KindIntent, State: "done"},
		{ID: 4, Kind: db.KindFinding, State: "confirmed"},
	}
	edges := []db.Edge{
		{From: 1, Rel: db.RelDerivedFrom, To: 2},
		{From: 1, Rel: db.RelDerivedFrom, To: 3},
		{From: 3, Rel: db.RelYields, To: 4},
	}

	gotNodes, gotEdges := inheritedGraphSnapshot(nodes, edges, 77)
	if len(gotNodes) != 3 {
		t.Fatalf("nodes=%+v, want fact, terminal intent and finding", gotNodes)
	}
	for _, node := range gotNodes {
		if node.ID == 2 {
			t.Fatal("running intent leaked")
		}
		if !node.Inherited || node.SourceTaskID != 77 {
			t.Fatalf("missing provenance stamp: %+v", node)
		}
	}
	if len(gotEdges) != 2 {
		t.Fatalf("edges=%+v, want edges not touching id 2", gotEdges)
	}
	for _, edge := range gotEdges {
		if edge.From == 2 || edge.To == 2 {
			t.Fatalf("edge to hidden intent leaked: %+v", edge)
		}
	}
}

func TestFindingProvenanceInTask(t *testing.T) {
	task := &Task{ID: "10", SourceTaskIDs: []int64{7, 8}}

	local := int64(10)
	if source, inherited, allowed := findingProvenanceInTask(task, &local); !allowed || inherited || source != "" {
		t.Fatalf("local: source=%q inherited=%v allowed=%v", source, inherited, allowed)
	}
	sourceID := int64(7)
	if source, inherited, allowed := findingProvenanceInTask(task, &sourceID); !allowed || !inherited || source != "7" {
		t.Fatalf("source: source=%q inherited=%v allowed=%v", source, inherited, allowed)
	}
	unrelated := int64(6)
	if _, _, allowed := findingProvenanceInTask(task, &unrelated); allowed {
		t.Fatal("unrelated finding readable")
	}
	if _, _, allowed := findingProvenanceInTask(task, nil); allowed {
		t.Fatal("detached finding readable")
	}
	if _, _, allowed := findingProvenanceInTask(nil, &local); allowed {
		t.Fatal("nil context readable")
	}
}
