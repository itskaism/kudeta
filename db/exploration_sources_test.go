// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"testing"
)

func TestInheritedActivityReadsRequireTerminalIntent(t *testing.T) {
	_, store := openExploration(t, "source boundary", "source boundary")
	intent, err := store.AddIntent(map[string]any{"summary": "source work"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	appendStep := func(kind, summary string) int64 {
		t.Helper()
		id, err := store.AppendActivity(Activity{NodeID: &intent, Worker: "worker",
			Kind: kind, Summary: summary, Detail: summary + " detail"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	textID := appendStep("text", "shared text")
	thinkingID := appendStep("thinking", "private reasoning")
	usageID := appendStep("usage", "private accounting")
	resultID := appendStep("result", "shared result")
	if err := store.SetIntentState(intent, "done"); err != nil {
		t.Fatal(err)
	}

	page, more, err := store.ActivityPageForTerminalIntent(intent, 0, 10)
	if err != nil || more || len(page) != 2 || page[0].ID != textID || page[1].ID != resultID {
		t.Fatalf("page=%+v more=%v err=%v", page, more, err)
	}
	list, cursor, err := store.ActivityListForTerminalIntent(intent, 0, 10)
	if err != nil || len(list) != 2 || cursor != resultID {
		t.Fatalf("list=%+v cursor=%d err=%v", list, cursor, err)
	}
	if trace, err := store.ActivityTraceForTerminalIntent(intent, 10); err != nil || len(trace) != 2 {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	if hits, err := store.ActivityTraceSearchForTerminalIntent(intent, "shared", 10); err != nil || len(hits) != 2 {
		t.Fatalf("hits=%+v err=%v", hits, err)
	}
	if details, err := store.ActivityByIDsForTerminalIntents([]int64{textID, thinkingID, usageID, resultID}); err != nil || len(details) != 2 {
		t.Fatalf("details=%+v err=%v", details, err)
	}

	if err := store.SetIntentState(intent, "running"); err != nil {
		t.Fatal(err)
	}
	if page, _, _ := store.ActivityPageForTerminalIntent(intent, 0, 10); len(page) != 0 {
		t.Fatalf("reopened page leaked: %+v", page)
	}
	if list, _, _ := store.ActivityListForTerminalIntent(intent, 0, 10); len(list) != 0 {
		t.Fatalf("reopened list leaked: %+v", list)
	}
	if trace, _ := store.ActivityTraceForTerminalIntent(intent, 10); len(trace) != 0 {
		t.Fatalf("reopened trace leaked: %+v", trace)
	}
	if hits, _ := store.ActivityTraceSearchForTerminalIntent(intent, "shared", 10); len(hits) != 0 {
		t.Fatalf("reopened search leaked: %+v", hits)
	}
	if details, _ := store.ActivityByIDsForTerminalIntents([]int64{textID, resultID}); len(details) != 0 {
		t.Fatalf("reopened detail leaked: %+v", details)
	}
}

func TestExplorationDirectSourceReadView(t *testing.T) {
	d := openTest(t)
	grand, err := d.CreateTask("grand source", "grand goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	source, err := d.CreateTaskWithOptions("direct source", "source goal",
		TaskCreateOptions{SourceTaskIDs: []int64{grand.ID}})
	if err != nil {
		t.Fatal(err)
	}
	current, err := d.CreateTaskWithOptions("current", "current goal",
		TaskCreateOptions{SourceTaskIDs: []int64{source.ID}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(current.ID)
		_ = d.DeleteTask(source.ID)
		_ = d.DeleteTask(grand.ID)
	})

	grandStore := d.Exploration(grand.ExplorationID)
	sourceStore := d.Exploration(source.ExplorationID)
	currentStore := d.Exploration(current.ExplorationID)

	grandFact, err := grandStore.AddNode(KindFact, map[string]any{"summary": "grand"}, 0, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	sourceFact, err := sourceStore.AddNode(KindFact, map[string]any{"summary": "source"}, 0, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	sourceFinding, err := sourceStore.AddNode(KindFinding, map[string]any{"summary": "finding"}, 0, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	sourceIntent, err := sourceStore.AddIntent(map[string]any{"summary": "source work"}, 9, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.Link(sourceIntent, RelYields, sourceFinding); err != nil {
		t.Fatal(err)
	}
	currentIntent, err := currentStore.AddIntent(map[string]any{"summary": "current work"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	currentFact, err := currentStore.AddNode(KindFact, map[string]any{"summary": "current"}, 0, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}

	sources, err := currentStore.DirectSourceStores()
	if err != nil || len(sources) != 1 || sources[0].Task.TaskID != source.ID {
		t.Fatalf("sources=%+v err=%v", sources, err)
	}
	if frontier, _ := currentStore.Frontier(20); len(frontier) != 1 || frontier[0].ID != currentIntent {
		t.Fatalf("source intent leaked into frontier: %+v", frontier)
	}
	if claim, _ := currentStore.ClaimIntent(sourceIntent, "x"); claim != nil {
		t.Fatal("source intent claimed locally")
	}
	if node, _ := currentStore.GetNodeWithSources(sourceIntent); node != nil {
		t.Fatalf("live source intent readable: %+v", node)
	}
	if nodes, _ := currentStore.ListByKindWithSources(KindIntent, 100); len(nodes) != 1 || nodes[0].ID != currentIntent {
		t.Fatalf("live source intent listed: %+v", nodes)
	}
	if lineage, _ := currentStore.FindingIntentsWithSources(); lineage[sourceFinding] != 0 {
		t.Fatalf("live source finding lineage: %+v", lineage)
	}

	facts, err := currentStore.ListByKindWithSources(KindFact, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, fact := range facts {
		switch fact.ID {
		case currentFact:
			seen["current"] = !fact.Inherited && fact.SourceTaskID == 0
		case sourceFact:
			seen["source"] = fact.Inherited && fact.SourceTaskID == source.ID
		case grandFact:
			seen["grand"] = true
		}
	}
	if !seen["current"] || !seen["source"] || seen["grand"] {
		t.Fatalf("fact view=%+v", seen)
	}
	if node, err := currentStore.GetNodeWithSources(sourceFact); err != nil || node == nil ||
		!node.Inherited || node.SourceTaskID != source.ID {
		t.Fatalf("source node=%+v err=%v", node, err)
	}
	if node, _ := currentStore.GetNodeWithSources(grandFact); node != nil {
		t.Fatalf("indirect node leaked: %+v", node)
	}
	if err := currentStore.SetNodeState(sourceFact, "dismissed"); err != nil {
		t.Fatal(err)
	}
	if node, _ := sourceStore.GetNode(sourceFact); node == nil || node.State != "confirmed" {
		t.Fatalf("source mutated: %+v", node)
	}

	if err := sourceStore.SetIntentState(sourceIntent, "done"); err != nil {
		t.Fatal(err)
	}
	if node, _ := currentStore.GetNodeWithSources(sourceIntent); node == nil || !node.Inherited {
		t.Fatalf("terminal intent unreadable: %+v", node)
	}
	if lineage, _ := currentStore.FindingIntentsWithSources(); lineage[sourceFinding] != sourceIntent {
		t.Fatalf("terminal finding lineage: %+v", lineage)
	}

	sourcePlannerStep, _ := sourceStore.AppendActivity(Activity{Worker: "planner", Kind: "text",
		Summary: "private source planner", Detail: "private source planner transcript"})
	liveIntent, _ := sourceStore.AddIntent(map[string]any{"summary": "live"}, 1, nil, "planner")
	if err := sourceStore.SetIntentState(liveIntent, "running"); err != nil {
		t.Fatal(err)
	}
	liveStep, _ := sourceStore.AppendActivity(Activity{NodeID: &liveIntent, Worker: "w", Kind: "text",
		Summary: "private live source work", Detail: "private live transcript"})
	sourceStep, _ := sourceStore.AppendActivity(Activity{NodeID: &sourceIntent, Worker: "w",
		Kind: "tool_result", Tool: "HTTP", Summary: "source-secret response",
		Detail: "source-secret full detail"})
	currentPlannerStep, _ := currentStore.AppendActivity(Activity{Worker: "planner", Kind: "text",
		Summary: "current planner", Detail: "current planner detail"})
	currentThinkingStep, _ := currentStore.AppendActivity(Activity{Worker: "planner", Kind: "thinking",
		Summary: "current thinking", Detail: "current thinking detail"})
	grandStep, _ := grandStore.AppendActivity(Activity{NodeID: &grandFact, Worker: "w",
		Kind: "tool_result", Tool: "HTTP", Summary: "grand-only response"})

	trace, err := currentStore.ActivityTraceWithSources(sourceIntent, 20)
	if err != nil || len(trace) != 1 || trace[0].ID != sourceStep ||
		!trace[0].Inherited || trace[0].SourceTaskID != source.ID {
		t.Fatalf("trace=%+v err=%v", trace, err)
	}
	hits, err := currentStore.ActivityTraceSearchAllWithSources(0, "source-secret", 20)
	if err != nil || len(hits) != 1 || hits[0].ID != sourceStep || !hits[0].Inherited {
		t.Fatalf("hits=%+v err=%v", hits, err)
	}
	if grandHits, _ := currentStore.ActivityTraceSearchAllWithSources(0, "grand-only", 20); len(grandHits) != 0 {
		t.Fatalf("indirect trace leaked: %+v", grandHits)
	}
	if liveHits, _ := currentStore.ActivityTraceSearchAllWithSources(0, "private live", 20); len(liveHits) != 0 {
		t.Fatalf("live trace leaked: %+v", liveHits)
	}
	if liveTrace, _ := currentStore.ActivityTraceWithSources(liveIntent, 20); len(liveTrace) != 0 {
		t.Fatalf("live intent trace leaked: %+v", liveTrace)
	}
	details, err := currentStore.ActivityByIDsWithSources([]int64{
		sourcePlannerStep, liveStep, sourceStep, currentPlannerStep, grandStep,
	})
	if err != nil || len(details) != 2 || details[0].ID != sourceStep || !details[0].Inherited ||
		details[1].ID != currentPlannerStep || details[1].Inherited {
		t.Fatalf("details=%+v err=%v", details, err)
	}
	if detail, _ := currentStore.ActivityDetailWithSources(sourcePlannerStep); detail != "" {
		t.Fatalf("source planner transcript leaked: %q", detail)
	}
	if detail, _ := currentStore.ActivityDetailWithSources(liveStep); detail != "" {
		t.Fatalf("live source transcript leaked: %q", detail)
	}
	if detail, _ := currentStore.ActivityDetailWithSources(currentPlannerStep); detail != "current planner detail" {
		t.Fatalf("local detail=%q", detail)
	}
	if detail, _ := currentStore.ActivityDetailWithSources(currentThinkingStep); detail != "current thinking detail" {
		t.Fatalf("local thinking detail=%q", detail)
	}
}

func TestTaskAssetContextUsesDirectSourceScopeAndAnchors(t *testing.T) {
	d := openTest(t)
	grand, err := d.CreateTask("grand assets", "grand", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	source, err := d.CreateTaskWithOptions("source assets", "source",
		TaskCreateOptions{SourceTaskIDs: []int64{grand.ID}})
	if err != nil {
		t.Fatal(err)
	}
	current, err := d.CreateTaskWithOptions("current assets", "current",
		TaskCreateOptions{SourceTaskIDs: []int64{source.ID}})
	if err != nil {
		t.Fatal(err)
	}
	assets := d.Assets()
	testedDomain := fmt.Sprintf("context-tested-%d.invalid", source.ID)
	untestedDomain := fmt.Sprintf("context-untested-%d.invalid", source.ID)
	anchoredDomain := fmt.Sprintf("context-anchored-%d.invalid", source.ID)
	grandDomain := fmt.Sprintf("context-grand-%d.invalid", grand.ID)
	tested, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: testedDomain, TaskID: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	untested, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: untestedDomain, TaskID: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	anchored, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: anchoredDomain, TaskID: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	grandAsset, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: grandDomain, TaskID: grand.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(current.ID)
		_ = d.DeleteTask(source.ID)
		_ = d.DeleteTask(grand.ID)
		_, _ = assets.DeleteByIDs([]int64{tested, untested, anchored, grandAsset})
	})
	for _, domain := range []string{testedDomain, untestedDomain} {
		if _, err := assets.AddAgentScope(source.ID, "root_domain", domain, "test", "agent"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := assets.AddAgentScope(grand.ID, "root_domain", grandDomain, "test", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exploration(source.ExplorationID).AddNode(KindFact, map[string]any{"summary": "tested"},
		0, "confirmed", "w", []int64{tested}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exploration(source.ExplorationID).AddNode(KindFact, map[string]any{"summary": "anchored"},
		0, "confirmed", "w", []int64{anchored}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exploration(grand.ExplorationID).AddNode(KindFact, map[string]any{"summary": "grand"},
		0, "confirmed", "w", []int64{grandAsset}); err != nil {
		t.Fatal(err)
	}

	scopes, err := assets.ListTaskScopeWithSources(current.ID)
	if err != nil || len(scopes) != 2 || scopes[0].TaskID != source.ID || scopes[1].TaskID != source.ID {
		t.Fatalf("scopes=%+v err=%v", scopes, err)
	}
	coverage, err := assets.TaskCoverageWithSources(current.ID)
	if err != nil || coverage.Denominator != 3 || coverage.Tested != 2 {
		t.Fatalf("coverage=%+v err=%v", coverage, err)
	}
	untestedAssets, total, err := assets.ListUntestedAssetsWithSources(current.ID, "", 10, 0)
	if err != nil || total != 1 || len(untestedAssets) != 1 || untestedAssets[0].ID != untested {
		t.Fatalf("untested total=%d assets=%+v err=%v", total, untestedAssets, err)
	}
	hosts, err := assets.HostsByTaskWithSources(current.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, host := range hosts {
		seen[host] = true
	}
	if !seen[testedDomain] || !seen[untestedDomain] || !seen[anchoredDomain] || seen[grandDomain] {
		t.Fatalf("hosts=%v", hosts)
	}
	refs, err := d.Exploration(current.ExplorationID).AssetRefsWithSources(anchored)
	if err != nil || len(refs) != 1 || !refs[0].Inherited ||
		refs[0].SourceTaskID != source.ID || refs[0].Kind != KindFact {
		t.Fatalf("refs=%+v err=%v", refs, err)
	}
	if grandRefs, _ := d.Exploration(current.ExplorationID).AssetRefsWithSources(grandAsset); len(grandRefs) != 0 {
		t.Fatalf("indirect refs leaked: %+v", grandRefs)
	}
	graph, err := assets.BuildCoverageGraph(current.ID, current.ExplorationID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, node := range graph.Nodes {
		if node.AssetID == anchored {
			found = node.Tested && node.InScope
		}
	}
	if !found {
		t.Fatalf("anchored-only asset missing from graph: %+v", graph.Nodes)
	}
}
