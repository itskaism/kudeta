// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pgdb "github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/traffic"
)

func TestSeedLinksTargetAssetToTask(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	task, err := manager.CreateTask("seed ownership", "link the seed", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{DeleteAssets: true}) })

	host := fmt.Sprintf("seed-%s.example.test", task.ID)
	server := &Server{m: manager}
	server.seed(task, "https://"+host)
	assets, err := manager.Assets().QueryByTask(mustTaskID(t, task.ID), "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, asset := range assets {
		if asset.Domain == host || asset.URL == "https://"+host {
			return
		}
	}
	t.Fatalf("seed target was not linked to task %s: %+v", task.ID, assets)
}

func TestDeleteTaskFilesRemovesOnlyExactOwnedPaths(t *testing.T) {
	dataDir := t.TempDir()
	removed := []fixture{
		{path: filepath.Join("tasks", "77"), dir: true},
		{path: filepath.Join("transcripts", "exp12-main.jsonl")},
		{path: filepath.Join("transcripts", "exp12-planner.jsonl")},
		{path: filepath.Join("transcripts", "exp12-worker-i9.jsonl")},
		{path: filepath.Join("transcripts", "exp12-main"), dir: true},
		{path: filepath.Join("transcripts", "exp12-worker-i9"), dir: true},
	}
	kept := []fixture{
		{path: filepath.Join("tasks", "78"), dir: true},
		{path: filepath.Join("transcripts", "exp123-main.jsonl")},
		{path: filepath.Join("transcripts", "exp123-main"), dir: true},
		{path: filepath.Join("transcripts", "exp1-main.jsonl")},
		{path: filepath.Join("transcripts", "exp12main.jsonl")},
		{path: filepath.Join("transcripts", "exp12-main.jsonl.bak")},
		{path: filepath.Join("transcripts", "exp12-main.txt")},
		{path: filepath.Join("transcripts", "conv-12.jsonl")},
		{path: filepath.Join("transcripts", "unrelated-session"), dir: true},
	}
	for _, item := range append(removed, kept...) {
		writeFixture(t, dataDir, item)
	}

	deleted, err := deleteTaskFiles(dataDir, "77", 12)
	if err != nil {
		t.Fatalf("delete task files: %v", err)
	}
	if !deleted {
		t.Fatal("deletion was not reported")
	}
	for _, item := range removed {
		requireMissing(t, filepath.Join(dataDir, item.path))
	}
	for _, item := range kept {
		requirePresent(t, filepath.Join(dataDir, item.path))
	}
}

func TestDeleteTaskFilesReportsTranscriptOnly(t *testing.T) {
	dataDir := t.TempDir()
	transcript := filepath.Join("transcripts", "exp44-main.jsonl")
	writeFixture(t, dataDir, fixture{path: transcript})

	deleted, err := deleteTaskFiles(dataDir, "no-such-task", 44)
	if err != nil {
		t.Fatalf("delete transcript: %v", err)
	}
	if !deleted {
		t.Fatal("transcript deletion was not reported")
	}
	requireMissing(t, filepath.Join(dataDir, transcript))
}

func TestDeleteTaskFilesWithoutTargetsIsIdempotent(t *testing.T) {
	deleted, err := deleteTaskFiles(t.TempDir(), "77", 12)
	if err != nil {
		t.Fatalf("delete missing files: %v", err)
	}
	if deleted {
		t.Fatal("missing targets reported as deleted")
	}
}

func TestStageTaskFilesRollbackRestoresEverything(t *testing.T) {
	dataDir := t.TempDir()
	paths := []string{
		filepath.Join("tasks", "77", "notes.txt"),
		filepath.Join("transcripts", "exp12-main.jsonl"),
		filepath.Join("transcripts", "exp12-worker-i9", "sidechain.jsonl"),
	}
	for _, path := range paths {
		writeFixture(t, dataDir, fixture{path: path})
	}

	stage, err := stageTaskFiles(dataDir, "77", 12)
	if err != nil {
		t.Fatal(err)
	}
	if !stage.deleted {
		t.Fatal("files were not staged")
	}
	for _, path := range paths {
		requireMissing(t, filepath.Join(dataDir, path))
	}
	if err := stage.rollback(); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		requirePresent(t, filepath.Join(dataDir, path))
	}
}

func TestFailedRollbackKeepsStageAndReportsBothErrors(t *testing.T) {
	dataDir := t.TempDir()
	workspace := filepath.Join(dataDir, "tasks", "77")
	writeFixture(t, dataDir, fixture{path: filepath.Join("tasks", "77"), dir: true})

	stage, err := stageTaskFiles(dataDir, "77", 12)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the destination so restore collides.
	if err := os.WriteFile(workspace, []byte("collision"), 0o644); err != nil {
		t.Fatal(err)
	}

	cause := errors.New("forced delete failure")
	err = rollbackTaskDelete(cause, nil, stage)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "destination already exists") {
		t.Fatalf("rollback error = %v, want the cause and the restore failure", err)
	}
	if _, statErr := os.Stat(stage.stageDir); statErr != nil {
		t.Fatalf("stage directory was removed after a failed restore: %v", statErr)
	}
}

func TestManagerDeleteRestoresFilesAndTrafficOnDatabaseFailure(t *testing.T) {
	dataDir := t.TempDir()
	manager, err := NewManager(dataDir, "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	t.Cleanup(func() { _ = manager.Close() })

	task, err := manager.CreateTask("delete rollback", "restore files and traffic", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID := mustTaskID(t, task.ID)
	trigger := fmt.Sprintf("test_fail_task_delete_%d", taskID)
	function := trigger + "_fn"
	t.Cleanup(func() {
		_, _ = manager.pg.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON tasks`, trigger))
		_, _ = manager.pg.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, function))
		_, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{DeleteAssets: true, DeleteTraffic: true, DeleteFiles: true})
	})

	host := fmt.Sprintf("delete-rollback-%d.example.test", taskID)
	if _, err := manager.Assets().UpsertHTTPService(pgdb.UpsertHTTPServiceReq{URL: "https://" + host, TaskID: taskID}); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dataDir, fixture{path: filepath.Join("tasks", task.ID), dir: true})
	transcript := filepath.Join(dataDir, "transcripts", fmt.Sprintf("exp%d-main.jsonl", task.ExpID))
	writeFixture(t, dataDir, fixture{path: filepath.Join("transcripts", filepath.Base(transcript))})

	recorder, err := traffic.Open(filepath.Join(dataDir, "traffic"), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	manager.traffic = recorder
	trafficDir := filepath.Join(dataDir, "traffic", host, "GET", "1-0001")
	if err := os.MkdirAll(trafficDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(trafficDir, "request.http")
	if err := os.WriteFile(marker, []byte("original traffic"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := recorder.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`, "1-0001", 1, host, "GET", "/", "https://"+host+"/", 200, "text/plain", 0, 0, host+"/GET/1-0001"); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.pg.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN RAISE EXCEPTION 'forced task delete failure'; END $body$`, function)); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.pg.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE DELETE ON tasks
FOR EACH ROW WHEN (OLD.id = %d) EXECUTE FUNCTION %s()`, trigger, taskID, function)); err != nil {
		t.Fatal(err)
	}

	_, err = manager.DeleteTask(task.ID, DeleteTaskOptions{DeleteTraffic: true, DeleteFiles: true})
	if err == nil || !strings.Contains(err.Error(), "forced task delete failure") {
		t.Fatalf("delete error = %v, want the injected failure", err)
	}
	if stored, err := manager.pg.GetTask(taskID); err != nil || stored == nil {
		t.Fatalf("task row lost after failed delete: task=%+v err=%v", stored, err)
	}
	requirePresent(t, filepath.Join(dataDir, "tasks", task.ID))
	requirePresent(t, transcript)
	if content, err := os.ReadFile(marker); err != nil || string(content) != "original traffic" {
		t.Fatalf("traffic file was not restored: content=%q err=%v", content, err)
	}
	var rows int
	if err := recorder.DB().QueryRow(`SELECT COUNT(*) FROM exchanges WHERE host=?`, host).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("traffic index was not restored: rows=%d err=%v", rows, err)
	}
}

type fixture struct {
	path string
	dir  bool
}

func writeFixture(t *testing.T, root string, item fixture) {
	t.Helper()
	path := filepath.Join(root, item.path)
	if item.dir {
		if err := os.MkdirAll(filepath.Join(path, "subagents"), 0o755); err != nil {
			t.Fatalf("create directory %s: %v", path, err)
		}
		if err := os.WriteFile(filepath.Join(path, "subagents", "agent-test.jsonl"), []byte("test"), 0o644); err != nil {
			t.Fatalf("create sidechain %s: %v", path, err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte("test"), 0o644); err != nil {
		t.Fatalf("create file %s: %v", path, err)
	}
}

func requireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should be gone, stat err=%v", path, err)
	}
}

func requirePresent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("%s should remain: %v", path, err)
	}
}
