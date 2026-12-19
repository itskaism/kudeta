// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeArchiveRows struct {
	rows  [][]byte
	index int
}

func (f *fakeArchiveRows) Next() bool {
	if f.index >= len(f.rows) {
		return false
	}
	f.index++
	return true
}

func (f *fakeArchiveRows) Scan(dest ...any) error {
	if len(dest) != 1 || f.index == 0 {
		return errors.New("unexpected archive row scan")
	}
	target, ok := dest[0].(*[]byte)
	if !ok {
		return fmt.Errorf("archive row destination %T", dest[0])
	}
	*target = append((*target)[:0], f.rows[f.index-1]...)
	return nil
}

func (f *fakeArchiveRows) Err() error { return nil }

func TestEncodeArchiveRowsPreservesOrderAndPayload(t *testing.T) {
	payload := strings.Repeat("payload ", 32*1024)
	rows := [][]byte{}
	first, _ := json.Marshal(map[string]any{"id": 1, "body": payload})
	second, _ := json.Marshal(map[string]any{"id": 2, "body": "quote: \"x\"\nnewline"})
	rows = append(rows, first, second)

	raw, count, err := encodeArchiveRows(&fakeArchiveRows{rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("count=%d", count)
	}
	var decoded []struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 2 || decoded[0].Body != payload || decoded[1].Body != "quote: \"x\"\nnewline" {
		t.Fatal("rows were reordered or truncated")
	}
}

func TestWriteArchiveRowsEmitsJSONSequence(t *testing.T) {
	rows := [][]byte{
		json.RawMessage(`{"id":1}`),
		json.RawMessage(`{"id":2,"body":"two\nlines"}`),
	}
	var output bytes.Buffer
	count, err := writeArchiveRows(&fakeArchiveRows{rows: rows}, &output)
	if err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	decoder := json.NewDecoder(&output)
	for want := int64(1); want <= 2; want++ {
		var row struct {
			ID int64 `json:"id"`
		}
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if row.ID != want {
			t.Fatalf("row id=%d want %d", row.ID, want)
		}
	}
}

func TestTaskArchiveFormatWindow(t *testing.T) {
	for _, version := range []int{TaskArchiveLegacyFormatVersion, 2, TaskArchiveFormatVersion} {
		if !IsTaskArchiveFormatSupported(version) {
			t.Fatalf("version %d rejected", version)
		}
	}
	for _, version := range []int{0, TaskArchiveFormatVersion + 1} {
		if IsTaskArchiveFormatSupported(version) {
			t.Fatalf("version %d accepted", version)
		}
	}
	for _, snapshot := range []*TaskArchiveSnapshot{
		{FormatVersion: 1, StreamedTables: map[string]string{"llm_records": TaskArchiveLLMRecordsPath}},
		{FormatVersion: TaskArchiveFormatVersion, StreamedTables: map[string]string{"other": "x.ndjson"}},
	} {
		if _, err := (&DB{}).RestoreTaskArchive(1, snapshot, 0); !errors.Is(err, ErrTaskArchiveFormatMismatch) {
			t.Fatalf("snapshot %+v error=%v", snapshot, err)
		}
	}
}

func TestTaskArchiveRoundTrip(t *testing.T) {
	d := openTaskDB(t)
	if err := d.EnsureLLMRecordsTable(); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	task, err := d.CreateTaskWithOptions("archive roundtrip", "restore graph", TaskCreateOptions{Name: "cold"})
	if err != nil {
		t.Fatal(err)
	}
	var companyID, profileID int64
	if err := d.QueryRow(`INSERT INTO companies(name,nkey) VALUES($1,$1) RETURNING id`,
		fmt.Sprintf("archive-company-%d", task.ID)).Scan(&companyID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO llm_profiles(name,format,model) VALUES($1,'openai','m') RETURNING id`,
		fmt.Sprintf("archive-profile-%d", task.ID)).Scan(&profileID); err != nil {
		t.Fatal(err)
	}
	exhaustedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	chainCreated := exhaustedAt.Add(-time.Hour)
	if _, err := d.Exec(`UPDATE tasks SET company_id=$2,llm_profile_id=$3,active_llm_profile_id=$3 WHERE id=$1`,
		task.ID, companyID, profileID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO task_llm_profiles(task_id,profile_id,position,status,last_error,exhausted_at,created_at,updated_at)
VALUES($1,$2,0,'quota_exhausted','balance',$3,$4,$3)`, task.ID, profileID, exhaustedAt, chainCreated); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1 OR exploration_id=$2`, fmt.Sprint(task.ID), task.ExplorationID)
		_, _ = d.Exec(`DELETE FROM skill_usage WHERE task_id=$1 OR exploration_id=$2`, task.ID, task.ExplorationID)
		_, _ = d.Exec(`DELETE FROM tool_usage WHERE task_id=$1 OR exploration_id=$2`, task.ID, task.ExplorationID)
		_, _ = d.Exec(`DELETE FROM task_archives WHERE task_id=$1`, task.ID)
		_ = d.DeleteTask(task.ID)
		_, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profileID)
		_, _ = d.Exec(`DELETE FROM companies WHERE id=$1`, companyID)
	})
	if err := d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	assetID, err := d.Assets().UpsertRootDomain(UpsertRootDomainReq{
		Domain: fmt.Sprintf("archive-%d.example", task.ID), TaskID: task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFact, map[string]any{"summary": "archived", "asset_ids": []int64{assetID}},
		1, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Anchor(nodeID, assetID); err != nil {
		t.Fatal(err)
	}
	profileName := fmt.Sprintf("profile-%d", task.ID)
	skillName := fmt.Sprintf("skill-%d", task.ID)
	toolName := fmt.Sprintf("tool-%d", task.ID)
	vulnclass := fmt.Sprintf("vuln-%d", task.ID)
	if err := d.InsertLLMUsage(&LLMUsage{TaskID: fmt.Sprint(task.ID), ExplorationID: task.ExplorationID,
		Worker: "worker", Model: "test", ProfileName: profileName, InputTokens: 11, OutputTokens: 7}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertSkillUsage(&SkillUsage{Skill: skillName, AgentKey: "worker",
		TaskID: task.ID, ExplorationID: task.ExplorationID, Found: true}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertToolUsage(&ToolUsage{ToolKey: toolName, AgentKey: "worker",
		TaskID: task.ID, ExplorationID: task.ExplorationID}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertLLMRecord(&LLMRecord{TaskID: fmt.Sprint(task.ID), Model: "m", SessionID: "session",
		Status: "ok", RawRequest: strings.Repeat("request", 1024), RawResponse: strings.Repeat("response", 1024)}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddFinding(task.ID, nodeID, vulnclass, "finding", SeverityCritical,
		"summary", "evidence", "worker", []int64{assetID}); err != nil {
		t.Fatal(err)
	}
	jobID := fmt.Sprintf("archive-process-%d", task.ID)
	questionID := fmt.Sprintf("archive-question-%d", task.ID)
	workspaceKey := fmt.Sprintf("task:%d:role:worker:intent:0", task.ID)
	if _, err := d.Exec(`INSERT INTO operator_questions(id,task_id,run_id,agent_key,tool_use_id,request,expires_at) VALUES($1,$2,'archive-run','worker','archive-question-call','{"question":"Continue the investigation?"}',now()+interval '5 minutes')`, questionID, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateExecutionJob(t.Context(), &ExecutionJob{ID: jobID, TaskID: task.ID, RunID: "archive-run", AgentKey: "worker", ToolUseID: "archive-process-call", WorkingDir: "/owned-fixture", WorkspaceKey: workspaceKey, Kind: "command", Command: "sleep 60", Status: "running", StartedAt: time.Now(), OutputPath: "cmd-output/jobs/archive.log"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimRunCheckpoint(t.Context(), workspaceKey, "archive-run", time.Now(), task.ID, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	notes, err := json.Marshal(map[string]any{"summary": "Investigation is waiting.", "evidence": []string{jobID}, "decisions": []string{"Do not retry without review."}, "remaining": []string{"Inspect the retained process output."}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveRunCheckpoint(t.Context(), workspaceKey, "archive-run", 0, notes, 0, 0); err != nil {
		t.Fatal(err)
	}

	archive, err := d.QueueTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := d.ClaimTaskArchiveJob(t.Context())
	if err != nil || claimed == nil || claimed.ID != archive.ID || claimed.State != Archiving {
		t.Fatalf("claim=%+v err=%v", claimed, err)
	}
	var records bytes.Buffer
	snapshot, err := d.SnapshotTaskArchiveWithLLMRecords(task.ID, &records)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.StreamedTables["llm_records"] != TaskArchiveLLMRecordsPath || snapshot.DataCounts["llm_records"] != 1 {
		t.Fatalf("stream metadata=%v counts=%v", snapshot.StreamedTables, snapshot.DataCounts)
	}
	if rawRowCount(snapshot.Tables["llm_records"]) != 0 {
		t.Fatal("streamed records also kept in memory")
	}
	if snapshot.DataCounts["assets"] != 1 || snapshot.DataCounts["exploration_nodes"] < 2 {
		t.Fatalf("counts=%+v", snapshot.DataCounts)
	}
	if err := d.CompleteTaskArchive(archive.ID, snapshot, "/tmp/archive.tar.zst", "sha", 100, 50); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"operator_questions", "execution_jobs", "run_checkpoints"} {
		var count int
		if err := d.QueryRow(`SELECT count(*) FROM `+table+` WHERE task_id=$1`, task.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("archive left live %s state", table)
		}
	}
	if live, err := d.GetTask(task.ID); err != nil || live != nil {
		t.Fatalf("archived task visible: %+v %v", live, err)
	}
	var nodes, assets, usage int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, task.ExplorationID).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE id=$1`, assetID).Scan(&assets); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM llm_usage WHERE task_id=$1`, fmt.Sprint(task.ID)).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if nodes != 0 || assets != 0 || usage != 0 {
		t.Fatalf("compaction left nodes=%d assets=%d usage=%d", nodes, assets, usage)
	}
	ready, err := d.GetTaskArchive(archive.ID)
	if err != nil || ready == nil || ready.State != ArchiveReady {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	var stats map[string]any
	if err := json.Unmarshal(ready.AggregateStats, &stats); err != nil {
		t.Fatal(err)
	}
	if _, ok := stats["tokens"]; !ok {
		t.Fatalf("token aggregate missing: %#v", stats)
	}
	checkArchiveAggregates(t, d, profileName, skillName, toolName, vulnclass)

	if _, err := d.Exec(`DELETE FROM companies WHERE id=$1`, companyID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueueTaskArchiveRestore(archive.ID); err != nil {
		t.Fatal(err)
	}
	if claimed, err = d.ClaimTaskArchiveJob(t.Context()); err != nil || claimed == nil || claimed.State != Restoring {
		t.Fatalf("restore claim=%+v err=%v", claimed, err)
	}
	warnings, err := d.RestoreTaskArchiveWithLLMRecords(archive.ID, snapshot,
		int64((10 * time.Minute).Seconds()), bytes.NewReader(records.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	warned := false
	for _, warning := range warnings {
		warned = warned || strings.Contains(warning, fmt.Sprintf("task company %d has been deleted", companyID))
	}
	if !warned {
		t.Fatalf("missing company warning: %v", warnings)
	}
	live, err := d.GetTask(task.ID)
	if err != nil || live == nil || live.Name != "cold" || !live.Paused {
		t.Fatalf("restored task=%+v err=%v", live, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, task.ExplorationID).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE id=$1 AND $2=ANY(task_ids)`, assetID, task.ID).Scan(&assets); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM llm_usage WHERE task_id=$1`, fmt.Sprint(task.ID)).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if nodes < 2 || assets != 1 || usage != 1 {
		t.Fatalf("restore incomplete nodes=%d assets=%d usage=%d", nodes, assets, usage)
	}
	var questionState string
	if err := d.QueryRow(`SELECT state FROM operator_questions WHERE id=$1`, questionID).Scan(&questionState); err != nil {
		t.Fatal(err)
	}
	if questionState != "interrupted" {
		t.Fatal("restore made an orphaned operator request answerable")
	}
	job, err := d.GetExecutionJob(t.Context(), jobID, workspaceKey)
	if err != nil || job == nil || job.Status != "interrupted" || job.TerminationReason != "archive_restore" {
		t.Fatalf("restore claimed an old process was live: %+v, %v", job, err)
	}
	checkpoint, err := d.ClaimRunCheckpoint(t.Context(), workspaceKey, "restored-run", time.Now(), task.ID, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var restoredNotes struct{ Evidence, Decisions, Remaining []string }
	if err := json.Unmarshal(checkpoint.Notes, &restoredNotes); err != nil {
		t.Fatal(err)
	}
	if checkpoint.SourceRunID != "archive-run" || len(restoredNotes.Evidence) != 1 || restoredNotes.Evidence[0] != jobID || len(restoredNotes.Decisions) != 1 || restoredNotes.Decisions[0] != "Do not retry without review." || len(restoredNotes.Remaining) != 1 || restoredNotes.Remaining[0] != "Inspect the retained process output." {
		t.Fatal("archive lost handoff provenance, evidence, decisions, or unfinished work")
	}
	var rawRequest, rawResponse string
	if err := d.QueryRow(`SELECT COALESCE(raw_request,''), COALESCE(raw_response,'') FROM llm_records WHERE task_id=$1`,
		fmt.Sprint(task.ID)).Scan(&rawRequest, &rawResponse); err != nil {
		t.Fatal(err)
	}
	if rawRequest != strings.Repeat("request", 1024) || rawResponse != strings.Repeat("response", 1024) {
		t.Fatal("streamed record bodies truncated")
	}
	var restoredCompany *int64
	var restoredStatus, restoredError string
	var restoredExhausted, restoredCreated time.Time
	if err := d.QueryRow(`SELECT company_id FROM tasks WHERE id=$1`, task.ID).Scan(&restoredCompany); err != nil {
		t.Fatal(err)
	}
	if restoredCompany != nil {
		t.Fatalf("deleted company restored as %v", *restoredCompany)
	}
	if err := d.QueryRow(`SELECT status, COALESCE(last_error,''), exhausted_at, created_at
FROM task_llm_profiles WHERE task_id=$1 AND profile_id=$2`, task.ID, profileID).
		Scan(&restoredStatus, &restoredError, &restoredExhausted, &restoredCreated); err != nil {
		t.Fatal(err)
	}
	if restoredStatus != "quota_exhausted" || restoredError != "balance" ||
		!restoredExhausted.Equal(exhaustedAt) || !restoredCreated.Equal(chainCreated) {
		t.Fatalf("chain state=%s/%q/%v/%v", restoredStatus, restoredError, restoredExhausted, restoredCreated)
	}
	checkArchiveAggregates(t, d, profileName, skillName, toolName, vulnclass)
	if err := d.CompleteTaskArchiveRestore(archive.ID); err != nil {
		t.Fatal(err)
	}
	if item, err := d.GetTaskArchive(archive.ID); err != nil || item != nil {
		t.Fatalf("archive metadata not consumed: %+v %v", item, err)
	}
}

func checkArchiveAggregates(t *testing.T, d *DB, profileName, skillName, toolName, vulnclass string) {
	t.Helper()
	profiles, err := d.UsageByProfile()
	if err != nil {
		t.Fatal(err)
	}
	profileFound := false
	for _, profile := range profiles {
		if profile.ProfileName != profileName {
			continue
		}
		profileFound = true
		if profile.Calls != 1 || profile.Tasks != 1 || profile.InputTokens != 11 || profile.OutputTokens != 7 {
			t.Fatalf("profile aggregate=%+v", profile)
		}
	}
	if !profileFound {
		t.Fatalf("profile aggregate %q missing", profileName)
	}
	skills, err := d.SkillStats()
	if err != nil {
		t.Fatal(err)
	}
	skillFound := false
	for _, skill := range skills {
		if skill.Skill == skillName {
			skillFound = skill.Calls == 1 && skill.Tasks == 1
		}
	}
	if !skillFound {
		t.Fatalf("skill aggregate %q missing", skillName)
	}
	tools, err := d.ToolUsageCounts()
	if err != nil {
		t.Fatal(err)
	}
	if tools[toolName] != 1 {
		t.Fatalf("tool aggregate %q=%d", toolName, tools[toolName])
	}
	findings, err := d.FindingStats()
	if err != nil {
		t.Fatal(err)
	}
	classFound := false
	for _, item := range findings.VulnClasses {
		classFound = classFound || item == vulnclass
	}
	if !classFound {
		t.Fatalf("finding class %q missing", vulnclass)
	}
}

func TestTaskArchiveBlockersSkipQueuedDependents(t *testing.T) {
	d := openTaskDB(t)
	source, err := d.CreateTask("blocker source", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	dependent, err := d.CreateTaskWithOptions("blocker dependent", "goal", TaskCreateOptions{
		SourceTaskIDs: []int64{source.ID},
	})
	if err != nil {
		_ = d.DeleteTask(source.ID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM task_archives WHERE task_id IN ($1,$2)`, source.ID, dependent.ID)
		_ = d.DeleteTask(dependent.ID)
		_ = d.DeleteTask(source.ID)
	})

	blockers, err := d.TaskArchiveBlockers()
	if err != nil {
		t.Fatal(err)
	}
	if blockers[source.ID] != dependent.ID {
		t.Fatalf("blocker=%d want %d", blockers[source.ID], dependent.ID)
	}
	if err := d.SetPaused(dependent.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueueTaskArchive(dependent.ID); err != nil {
		t.Fatal(err)
	}
	blockers, err = d.TaskArchiveBlockers()
	if err != nil {
		t.Fatal(err)
	}
	if blockers[source.ID] != 0 {
		t.Fatalf("queued dependent still blocks: %d", blockers[source.ID])
	}
}

func TestRecoverInterruptedArchiveNeedsManualRetry(t *testing.T) {
	d := openTaskDB(t)
	task, err := d.CreateTask("interrupted archive", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM task_archives WHERE task_id=$1`, task.ID)
		_ = d.DeleteTask(task.ID)
	})
	if err := d.SetPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	queued, err := d.QueueTaskArchive(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE task_archives SET state=$2, phase='snapshot_database', progress=10 WHERE id=$1`,
		queued.ID, Archiving); err != nil {
		t.Fatal(err)
	}
	if err := d.RecoverTaskArchiveJobs(); err != nil {
		t.Fatal(err)
	}
	recovered, err := d.GetTaskArchive(queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if recovered == nil || recovered.State != ArchiveFailed || recovered.Phase != "interrupted" || recovered.Error == "" {
		t.Fatalf("recovered=%+v", recovered)
	}
}
