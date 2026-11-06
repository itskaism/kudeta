// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func openTaskDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestTaskCreateRunAndDeleteLifecycle(t *testing.T) {
	d := openTaskDB(t)
	task, err := d.CreateTask("lifecycle description", "lifecycle goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	store := d.Exploration(task.ExplorationID)
	if _, err := store.AddIntent(map[string]any{"summary": "work"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	origin, err := store.OriginFactID()
	if err != nil || origin == 0 {
		t.Fatalf("origin fact id=%d err=%v", origin, err)
	}
	if task.Status != "created" || task.Paused || task.Queued {
		t.Fatalf("unexpected fresh task state: %+v", task)
	}

	if err := d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	paused, err := d.GetTask(task.ID)
	if err != nil || paused == nil || !paused.Paused {
		t.Fatalf("pause not persisted: %+v err=%v", paused, err)
	}

	if err := d.SetQueued(task.ID, true); err != nil {
		t.Fatal(err)
	}
	queued, _ := d.GetTask(task.ID)
	if queued == nil || !queued.Queued {
		t.Fatalf("queue flag not persisted: %+v", queued)
	}
	if err := d.SetQueued(task.ID, false); err != nil {
		t.Fatal(err)
	}
	if unqueued, _ := d.GetTask(task.ID); unqueued == nil || unqueued.Queued {
		t.Fatalf("queue flag not cleared: %+v", unqueued)
	}

	list, err := d.ListTasks()
	if err != nil {
		t.Fatal(err)
	}
	present := false
	for _, candidate := range list {
		present = present || candidate.ID == task.ID
	}
	if !present {
		t.Fatal("created task missing from list")
	}

	if err := d.DeleteTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if gone, _ := d.GetTask(task.ID); gone != nil {
		t.Fatalf("deleted task still readable: %+v", gone)
	}
	var nodes, explorations int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, task.ExplorationID).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM explorations WHERE id=$1`, task.ExplorationID).Scan(&explorations); err != nil {
		t.Fatal(err)
	}
	if nodes != 0 || explorations != 0 {
		t.Fatalf("cascade left nodes=%d explorations=%d", nodes, explorations)
	}
}

func TestDeleteTaskCascadeAssetOwnership(t *testing.T) {
	d := openTaskDB(t)
	owner, err := d.CreateTask("asset owner", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.CreateTask("other owner", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	assets := d.Assets()
	exclusiveDomain := fmt.Sprintf("exclusive-%d.example.test", owner.ID)
	sharedDomain := fmt.Sprintf("shared-%d.example.test", owner.ID)
	anchorOnlyDomain := fmt.Sprintf("anchor-only-%d.example.test", owner.ID)
	otherDomain := fmt.Sprintf("other-anchor-%d.example.test", owner.ID)

	exclusiveID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: exclusiveDomain, TaskID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	sharedID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: sharedDomain, TaskID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: sharedDomain, TaskID: other.ID}); err != nil {
		t.Fatal(err)
	}
	anchorOnlyID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: anchorOnlyDomain})
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: otherDomain, TaskID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	ownerOrigin, err := d.Exploration(owner.ExplorationID).OriginFactID()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Exploration(owner.ExplorationID).Anchor(ownerOrigin, anchorOnlyID); err != nil {
		t.Fatal(err)
	}
	otherOrigin, err := d.Exploration(other.ExplorationID).OriginFactID()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Exploration(other.ExplorationID).Anchor(otherOrigin, otherID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(owner.ID)
		_ = d.DeleteTask(other.ID)
		_, _ = assets.DeleteByIDs([]int64{exclusiveID, sharedID, anchorOnlyID, otherID})
	})

	hosts, err := assets.HostsForTaskDeletion(owner.ID, owner.ExplorationID)
	if err != nil {
		t.Fatal(err)
	}
	hostSet := map[string]bool{}
	for _, host := range hosts {
		hostSet[host] = true
	}
	if !hostSet[exclusiveDomain] || !hostSet[anchorOnlyDomain] {
		t.Fatalf("exclusive hosts missing: %v", hosts)
	}
	if hostSet[sharedDomain] || hostSet[otherDomain] {
		t.Fatalf("shared/other-anchored host offered for deletion: %v", hosts)
	}

	findingID, err := d.AddFinding(owner.ID, ownerOrigin, "__cascade__", "", SeverityHigh,
		"summary", "evidence", "tester", []int64{exclusiveID})
	if err != nil {
		t.Fatal(err)
	}
	result, err := d.DeleteTaskCascade(owner.ID, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.AssetsDeleted < 2 {
		t.Fatalf("exclusive assets not deleted: %+v", result)
	}
	if result.AssetsDetached < 2 {
		t.Fatalf("foreign/other ownership not detached: %+v", result)
	}
	if result.FindingsDeleted != 1 {
		t.Fatalf("finding not deleted: %+v", result)
	}
	if finding, err := d.GetFinding(findingID); err != nil || finding != nil {
		t.Fatalf("finding survived: %+v %v", finding, err)
	}
	remaining, err := assets.GetByIDs([]int64{sharedID, otherID})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 {
		t.Fatalf("shared rows missing: %+v", remaining)
	}
	for _, asset := range remaining {
		if asset.ID == sharedID {
			if len(asset.TaskIDs) != 1 || asset.TaskIDs[0] != other.ID {
				t.Fatalf("shared asset ownership=%v", asset.TaskIDs)
			}
		} else if len(asset.TaskIDs) != 0 {
			t.Fatalf("other-anchored asset ownership=%v", asset.TaskIDs)
		}
	}
}

func TestTaskSourceRelationsAndFailoverChain(t *testing.T) {
	d := openTaskDB(t)
	stamp := time.Now().UnixNano()
	profiles := make([]int64, 3)
	for index := range profiles {
		id, err := d.SaveProfile(&LLMProfile{
			Name: fmt.Sprintf("chain-%d-%d", stamp, index), Format: "openai",
			Model: fmt.Sprintf("model-%d", index), APIKey: "key",
		})
		if err != nil {
			t.Fatal(err)
		}
		profiles[index] = id
	}
	sourceA, err := d.CreateTask("source A", "goal A", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	sourceB, err := d.CreateTask("source B", "goal B", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	child, err := d.CreateTaskWithOptions("child", "goal", TaskCreateOptions{
		SourceTaskIDs: []int64{sourceA.ID, sourceB.ID}, LLMProfileIDs: profiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(child.ID)
		_ = d.DeleteTask(sourceA.ID)
		_ = d.DeleteTask(sourceB.ID)
		for _, id := range profiles {
			_ = d.DeleteProfile(id)
		}
	})

	loaded, err := d.GetTask(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(loaded.SourceTaskIDs) != fmt.Sprint([]int64{sourceA.ID, sourceB.ID}) {
		t.Fatalf("sources=%v", loaded.SourceTaskIDs)
	}
	if fmt.Sprint(loaded.LLMProfileIDs) != fmt.Sprint(profiles) ||
		loaded.ActiveLLMProfileID == nil || *loaded.ActiveLLMProfileID != profiles[0] {
		t.Fatalf("initial chain=%+v", loaded)
	}
	firstRevision := loaded.LLMChainRevision

	if err := d.ReplaceTaskLLMProfiles(child.ID, profiles, profiles[0]); err != nil {
		t.Fatal(err)
	}
	stale, err := d.MarkTaskLLMProfileQuotaExhaustedAtRevision(child.ID, profiles[0], firstRevision, "old generation")
	if err != nil {
		t.Fatal(err)
	}
	if !stale.Stale || stale.Advanced || stale.ChainExhausted {
		t.Fatalf("stale transition=%+v", stale)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.LLMChainRevision <= firstRevision {
		t.Fatalf("revision did not advance: %d", loaded.LLMChainRevision)
	}
	revisionAfterReplace := loaded.LLMChainRevision

	step, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[0], "no quota")
	if err != nil {
		t.Fatal(err)
	}
	if !step.Advanced || step.ChainExhausted || step.NextProfileID == nil || *step.NextProfileID != profiles[1] {
		t.Fatalf("first transition=%+v", step)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.LLMChainRevision != revisionAfterReplace+1 {
		t.Fatalf("advance did not bump revision: %d", loaded.LLMChainRevision)
	}
	late, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[0], "late")
	if err != nil || late.Advanced || late.NextProfileID == nil || *late.NextProfileID != profiles[1] {
		t.Fatalf("late transition=%+v err=%v", late, err)
	}
	if _, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[1], "quota"); err != nil {
		t.Fatal(err)
	}
	last, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[2], "balance")
	if err != nil {
		t.Fatal(err)
	}
	if !last.Advanced || !last.ChainExhausted || last.NextProfileID != nil {
		t.Fatalf("last transition=%+v", last)
	}
	again, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[2], "late last")
	if err != nil || again.Advanced || !again.ChainExhausted {
		t.Fatalf("repeated exhaustion=%+v err=%v", again, err)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.ActiveLLMProfileID != nil || loaded.LLMFailoverState != "chain_exhausted" {
		t.Fatalf("exhaustion not persisted: %+v", loaded)
	}

	// Concurrent final failures: exactly one wins the cursor clear.
	if err := d.ReplaceTaskLLMProfiles(child.ID, []int64{profiles[2]}, profiles[2]); err != nil {
		t.Fatal(err)
	}
	transitions := make(chan TaskLLMTransition, 2)
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			transition, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[2], "race")
			if err != nil {
				errs <- err
				return
			}
			transitions <- transition
		}()
	}
	wait.Wait()
	close(errs)
	close(transitions)
	for err := range errs {
		t.Fatal(err)
	}
	advanced := 0
	for transition := range transitions {
		if transition.Advanced {
			advanced++
		}
		if !transition.ChainExhausted {
			t.Fatalf("losing transition=%+v", transition)
		}
	}
	if advanced != 1 {
		t.Fatalf("cursor advanced %d times", advanced)
	}

	// A manual middle start consumes only later entries.
	if err := d.ReplaceTaskLLMProfiles(child.ID, []int64{profiles[2], profiles[0], profiles[1]}, profiles[0]); err != nil {
		t.Fatal(err)
	}
	if middle, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[0], "middle"); err != nil ||
		middle.NextProfileID == nil || *middle.NextProfileID != profiles[1] {
		t.Fatalf("middle transition=%+v err=%v", middle, err)
	}
	if tail, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[1], "tail"); err != nil || !tail.ChainExhausted {
		t.Fatalf("tail transition=%+v err=%v", tail, err)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.ActiveLLMProfileID != nil || loaded.LLMFailoverState != "chain_exhausted" {
		t.Fatalf("hydration revived an earlier entry: %+v", loaded)
	}

	// Removing an in-flight profile makes its failure stale, not destructive.
	if err := d.ReplaceTaskLLMProfiles(child.ID, []int64{profiles[2], profiles[1]}, profiles[2]); err != nil {
		t.Fatal(err)
	}
	removed, err := d.MarkTaskLLMProfileQuotaExhausted(child.ID, profiles[0], "removed")
	if err != nil || removed.Advanced || removed.ChainExhausted || removed.NextProfileID != nil {
		t.Fatalf("removed profile transition=%+v err=%v", removed, err)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.ActiveLLMProfileID == nil || *loaded.ActiveLLMProfileID != profiles[2] {
		t.Fatalf("removed profile changed cursor: %+v", loaded)
	}

	// Deleting the active profile selects its next ready entry; deleting the
	// final entry falls back to the default state.
	if err := d.ReplaceTaskLLMProfiles(child.ID, []int64{profiles[2], profiles[0], profiles[1]}, profiles[0]); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.LLMFailoverState != "ready" || loaded.LLMFailoverReason != "" {
		t.Fatalf("reset state=%+v", loaded)
	}
	if err := d.DeleteProfile(profiles[0]); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.ActiveLLMProfileID == nil || *loaded.ActiveLLMProfileID != profiles[1] {
		t.Fatalf("successor not selected: %+v", loaded)
	}
	if err := d.DeleteProfile(profiles[1]); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetTask(child.ID)
	if loaded.ActiveLLMProfileID != nil || len(loaded.LLMProfileIDs) != 0 || loaded.LLMFailoverState != "default" {
		t.Fatalf("chain tail fallback=%+v", loaded)
	}

	if err := d.DeleteTask(sourceA.ID); err != nil {
		t.Fatal(err)
	}
	loaded, _ = d.GetTask(child.ID)
	if fmt.Sprint(loaded.SourceTaskIDs) != fmt.Sprint([]int64{sourceB.ID}) {
		t.Fatalf("source delete cascade=%v", loaded.SourceTaskIDs)
	}
}

func TestCreateTaskRejectsDuplicateSourcesAndAllowsTerminalChainEdit(t *testing.T) {
	d := openTaskDB(t)
	source, err := d.CreateTask("source", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(source.ID) })
	if _, err := d.CreateTaskWithOptions("duplicate", "goal", TaskCreateOptions{
		SourceTaskIDs: []int64{source.ID, source.ID},
	}); err == nil {
		t.Fatal("duplicate sources accepted")
	}

	profileID, err := d.SaveProfile(&LLMProfile{
		Name: fmt.Sprintf("terminal-%d", time.Now().UnixNano()), Format: "openai",
		Model: "terminal", APIKey: "key",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteProfile(profileID) })
	task, err := d.CreateTask("terminal", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if err := d.SetStatus(task.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceTaskLLMProfiles(task.ID, []int64{profileID}, profileID); err != nil {
		t.Fatalf("terminal chain edit: %v", err)
	}
	loaded, _ := d.GetTask(task.ID)
	if fmt.Sprint(loaded.LLMProfileIDs) != fmt.Sprint([]int64{profileID}) ||
		loaded.ActiveLLMProfileID == nil || *loaded.ActiveLLMProfileID != profileID {
		t.Fatalf("terminal chain=%+v", loaded)
	}
	if err := d.ReplaceTaskLLMProfiles(task.ID, nil, 0); err != nil {
		t.Fatalf("terminal chain clear: %v", err)
	}
}

func TestCreateTaskCompanySnapshot(t *testing.T) {
	d := openTaskDB(t)
	stamp := time.Now().UnixNano()
	companyA, _, err := d.Companies().UpsertCompany(fmt.Sprintf("Company A %d", stamp), "")
	if err != nil {
		t.Fatal(err)
	}
	companyB, _, err := d.Companies().UpsertCompany(fmt.Sprintf("Company B %d", stamp), "")
	if err != nil {
		t.Fatal(err)
	}
	empty, _, err := d.Companies().UpsertCompany(fmt.Sprintf("Empty %d", stamp), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM companies WHERE id IN ($1,$2,$3)`, companyA, companyB, empty)
	})
	previous, err := d.CreateTask("previous owner", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(previous.ID) })
	assetA := fmt.Sprintf("asset-a-%d.example.test", stamp)
	assetB := fmt.Sprintf("asset-b-%d.example.test", stamp)
	var assetAID, assetBID int64
	if err := d.QueryRow(`INSERT INTO assets(type, domain, root_domain, company_id, company_source, task_ids)
VALUES ('root_domain',$1,$1,$2,'explicit',ARRAY[$3]::bigint[]) RETURNING id`,
		assetA, companyA, previous.ID).Scan(&assetAID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO assets(type, domain, root_domain, company_id, company_source)
VALUES ('root_domain',$1,$1,$2,'explicit') RETURNING id`, assetB, companyB).Scan(&assetBID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Assets().DeleteByIDs([]int64{assetAID, assetBID}) })

	created, err := d.CreateTaskWithOptions("company task", "scope", TaskCreateOptions{
		CompanyIDs: []int64{companyA, companyB},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(created.ID) })
	loaded, err := d.GetTask(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(loaded.CompanyIDs) != fmt.Sprint([]int64{companyA, companyB}) {
		t.Fatalf("company ids=%v", loaded.CompanyIDs)
	}
	scoped, err := d.Assets().QueryByTask(created.ID, "root_domain", 10, 0)
	if err != nil || len(scoped) != 2 {
		t.Fatalf("scoped assets=%+v err=%v", scoped, err)
	}
	for _, asset := range scoped {
		want := "associated with company at task creation: " + fmt.Sprintf("Company A %d", stamp)
		if asset.ID == assetBID {
			want = "associated with company at task creation: " + fmt.Sprintf("Company B %d", stamp)
		}
		if asset.TaskSource != taskCompanyAssetSource || asset.TaskSourceSummary != want {
			t.Fatalf("asset %d provenance=%q/%q", asset.ID, asset.TaskSource, asset.TaskSourceSummary)
		}
	}
	var previousOwns bool
	if err := d.QueryRow(`SELECT $1=ANY(task_ids) FROM assets WHERE id=$2`, previous.ID, assetAID).
		Scan(&previousOwns); err != nil {
		t.Fatal(err)
	}
	if !previousOwns {
		t.Fatal("company snapshot dropped an existing task association")
	}
	var previousSource string
	if err := d.QueryRow(`SELECT source FROM task_asset_links WHERE task_id=$1 AND asset_id=$2`,
		previous.ID, assetAID).Scan(&previousSource); err != nil {
		t.Fatal(err)
	}
	if previousSource == taskCompanyAssetSource {
		t.Fatalf("provenance overwritten: %q", previousSource)
	}

	emptyTask, err := d.CreateTaskWithOptions("empty scope", "none", TaskCreateOptions{CompanyIDs: []int64{empty}})
	if err != nil {
		t.Fatal(err)
	}
	if scoped, err := d.Assets().QueryByTask(emptyTask.ID, "", 10, 0); err != nil || len(scoped) != 0 {
		t.Fatalf("empty company assets=%+v err=%v", scoped, err)
	}
	if err := d.DeleteTask(emptyTask.ID); err != nil {
		t.Fatal(err)
	}

	deduped, err := d.CreateTaskWithOptions("dedupe scope", "goal", TaskCreateOptions{
		CompanyIDs: []int64{companyA, companyA, companyB, companyA},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(deduped.CompanyIDs) != fmt.Sprint([]int64{companyA, companyB}) {
		t.Fatalf("company ids not normalized: %v", deduped.CompanyIDs)
	}
	if err := d.DeleteTask(deduped.ID); err != nil {
		t.Fatal(err)
	}

	description := fmt.Sprintf("missing-company-%d", stamp)
	if _, err := d.CreateTaskWithOptions(description, "rollback", TaskCreateOptions{
		CompanyIDs: []int64{companyA, 1 << 62},
	}); !errors.Is(err, ErrTaskCompanyNotFound) {
		t.Fatalf("missing company error=%v", err)
	}
	var leaked int
	if err := d.QueryRow(`SELECT count(*) FROM explorations WHERE description=$1`, description).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("failed create leaked %d explorations", leaked)
	}
}

func TestListTasksUsesDescendingID(t *testing.T) {
	d := openTaskDB(t)
	stamp := time.Now().UnixNano()
	var ids []int64
	for index := range 3 {
		task, err := d.CreateTask(fmt.Sprintf("order-%d-%d", stamp, index), "goal", nil, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
		ids = append(ids, task.ID)
	}
	list, err := d.ListTasks()
	if err != nil {
		t.Fatal(err)
	}
	mine := map[int64]bool{ids[0]: true, ids[1]: true, ids[2]: true}
	var seen []int64
	for _, task := range list {
		if mine[task.ID] {
			seen = append(seen, task.ID)
		}
	}
	if len(seen) != 3 || seen[0] != ids[2] || seen[1] != ids[1] || seen[2] != ids[0] {
		t.Fatalf("order=%v, want %v", seen, []int64{ids[2], ids[1], ids[0]})
	}
}
