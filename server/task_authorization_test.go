// SPDX-License-Identifier: AGPL-3.0-or-later
// Task ownership isolation over real HTTP and PostgreSQL: operators reach only
// their own tasks and the surfaces that can be pinned to them; legacy tasks and
// global management views stay admin-only.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

const authzGoal = "Probe the explicitly authorized local lab at http://127.0.0.1:9 for unauthenticated data exposure; record one fixture record as evidence and stop."

// authTestToken signs the same kind of session login issues, so fixtures that
// minted tokens from jwtKey keep working after the file-key fallback was
// removed. A DB-less server still verifies against jwtKey (empty hash).
func authTestToken(s *Server) (string, error) {
	hash := ""
	if s != nil && s.m != nil && s.m.pg != nil {
		if op, err := s.m.pg.GetOperatorByUsername(db.LegacyOperatorUsername); err == nil {
			// Mirror authenticate's login-hash choice: the legacy cache wins,
			// then the row, so a cleared setting and a live row agree.
			hash = s.operatorLoginHash(op)
		}
	}
	return signOperatorJWT(s.signingKey(hash), db.LegacyOperatorUsername, db.RoleAdmin)
}

func authzName(t *testing.T, tag string) string {
	t.Helper()
	return fmt.Sprintf("rbac-authz-%s-%d", tag, time.Now().UnixNano())
}

// doList is do for handlers that answer with a bare JSON array.
func (r *rbacRig) doList(method, path, token string) (int, []any) {
	r.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(rec, req)
	out := []any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (r *rbacRig) createTaskAs(token, description string, extra map[string]any) string {
	r.t.Helper()
	body := map[string]any{
		"description": description, "goal": authzGoal, "seed_first_intent": false,
	}
	for k, v := range extra {
		body[k] = v
	}
	code, out := r.do("POST", "/api/tasks", token, body)
	if code != http.StatusCreated {
		r.t.Fatalf("create task %q = %d %v", description, code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		r.t.Fatalf("create task %q returned no id: %v", description, out)
	}
	return id
}

func taskNum(t *testing.T, id string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("task id %q: %v", id, err)
	}
	return n
}

// streamStatus serves an SSE route and cancels it once the headers are out.
func (r *rbacRig) streamStatus(path, token string) int {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		r.s.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	time.Sleep(75 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		r.t.Fatal("SSE handler did not return after cancel")
	}
	return rec.Code
}

// authzFixture builds an admin task, one task per operator and a legacy task.
func authzFixture(t *testing.T) (*rbacRig, string, string, string, string, string) {
	t.Helper()
	rig := newRBACRig(t)
	userA := authzName(t, "a")
	userB := authzName(t, "b")
	_, tokA := rig.createOperator(userA, "operator")
	_, tokB := rig.createOperator(userB, "operator")
	taskA := rig.createTaskAs(tokA, "authz task A", nil)
	taskB := rig.createTaskAs(tokB, "authz task B", nil)
	adminOwned := rig.createTaskAs(rig.adm, "authz admin task", nil)
	legacy := rig.createTaskAs(rig.adm, "authz legacy task", nil)
	if _, err := rig.s.m.pg.Exec(`UPDATE tasks SET created_by=NULL WHERE id=$1`, taskNum(t, legacy)); err != nil {
		t.Fatalf("clear legacy owner: %v", err)
	}
	if task, ok := rig.s.m.Task(legacy); ok {
		task.CreatedBy = "" // the live handle is the one the gate reads
	}
	t.Cleanup(func() {
		rig.cancel()
		rig.s.archiveWG.Wait()
		for _, id := range []string{taskA, taskB, adminOwned, legacy} {
			rig.s.engine.StopTask(id)
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})
	return rig, userA, tokA, userB, tokB, legacy
}

func TestTaskListAndDetailOwnership(t *testing.T) {
	rig, userA, tokA, userB, tokB, legacy := authzFixture(t)
	taskA := rig.createTaskAs(tokA, "authz list own", nil)
	taskB := rig.createTaskAs(tokB, "authz list foreign", nil)
	t.Cleanup(func() {
		for _, id := range []string{taskA, taskB} {
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})

	// The operator's list contains only its tasks, and the global active id is
	// hidden when it points at someone else's task.
	code, body := rig.do("GET", "/api/tasks", tokA, nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d %v", code, body)
	}
	tasks, _ := body["tasks"].([]any)
	seen := map[string]bool{}
	for _, raw := range tasks {
		item, _ := raw.(map[string]any)
		id, _ := item["id"].(string)
		seen[id] = true
		if owner, _ := item["created_by"].(string); owner != userA {
			t.Fatalf("list leaked task %s owned by %q", id, owner)
		}
	}
	if !seen[taskA] {
		t.Fatalf("list missing own task %s: %v", taskA, body)
	}
	if seen[taskB] || seen[legacy] {
		t.Fatalf("list leaked foreign/legacy tasks: %v", body)
	}
	if active, _ := body["active"].(string); active == taskB {
		t.Fatalf("active leaked foreign task %s", active)
	}

	// The admin list still contains everything.
	code, body = rig.do("GET", "/api/tasks", rig.adm, nil)
	if code != http.StatusOK {
		t.Fatalf("admin list = %d %v", code, body)
	}
	tasks, _ = body["tasks"].([]any)
	adminSeen := map[string]bool{}
	for _, raw := range tasks {
		item, _ := raw.(map[string]any)
		id, _ := item["id"].(string)
		adminSeen[id] = true
	}
	for _, id := range []string{taskA, taskB, legacy} {
		if !adminSeen[id] {
			t.Fatalf("admin list missing %s", id)
		}
	}

	// Detail: own 200, foreign 403 with its owner, legacy 403, unknown 404.
	if code, body := rig.do("GET", "/api/tasks/"+taskA, tokA, nil); code != http.StatusOK {
		t.Fatalf("own detail = %d %v", code, body)
	}
	code, body = rig.do("GET", "/api/tasks/"+taskB, tokA, nil)
	if code != http.StatusForbidden {
		t.Fatalf("foreign detail = %d %v", code, body)
	}
	if owner, _ := body["owner"].(string); owner != userB {
		t.Fatalf("forbidden owner = %v, want %q", body["owner"], userB)
	}
	code, body = rig.do("GET", "/api/tasks/"+legacy, tokA, nil)
	if code != http.StatusForbidden {
		t.Fatalf("legacy detail = %d %v", code, body)
	}
	if msg, _ := body["error"].(string); msg != trMsg(authErrLegacyTaskAdminOnly) {
		t.Fatalf("legacy error = %v", body["error"])
	}
	if code, _ := rig.do("GET", "/api/tasks/999999999", tokA, nil); code != http.StatusNotFound {
		t.Fatalf("unknown detail = %d", code)
	}

	// Metadata mutation follows the same rule.
	code, body = rig.do("PATCH", "/api/tasks/"+taskB, tokA, map[string]any{"name": "hijacked"})
	if code != http.StatusForbidden {
		t.Fatalf("foreign patch = %d %v", code, body)
	}
	if code, body := rig.do("PATCH", "/api/tasks/"+taskA, tokA, map[string]any{"name": "mine"}); code != http.StatusOK {
		t.Fatalf("own patch = %d %v", code, body)
	}
	if code, body := rig.do("PATCH", "/api/tasks/"+taskA, tokA, map[string]any{"name": "mine2", "created_by": userB}); code != http.StatusOK {
		t.Fatalf("patch created_by = %d %v", code, body)
	}
	var patchedOwner string
	if err := rig.s.m.pg.QueryRow(`SELECT COALESCE(created_by,'') FROM tasks WHERE id=$1`, taskNum(t, taskA)).Scan(&patchedOwner); err != nil {
		t.Fatal(err)
	}
	if patchedOwner != userA {
		t.Fatalf("patched created_by = %q", patchedOwner)
	}

	// A payload created_by cannot overwrite the authenticated author.
	code, body = rig.do("POST", "/api/tasks", tokA, map[string]any{
		"description": "authz spoof", "goal": authzGoal, "seed_first_intent": false,
		"created_by": userB,
	})
	if code != http.StatusCreated {
		t.Fatalf("spoof create = %d %v", code, body)
	}
	spoofID, _ := body["id"].(string)
	defer func() { _, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, spoofID)) }()
	var owner string
	if err := rig.s.m.pg.QueryRow(`SELECT COALESCE(created_by,'') FROM tasks WHERE id=$1`, spoofID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != userA {
		t.Fatalf("spoofed created_by = %q", owner)
	}
}

func TestTaskCredentialsOwnership(t *testing.T) {
	rig, _, tokA, _, tokB, legacy := authzFixture(t)
	taskA := rig.createTaskAs(tokA, "authz credentials A", nil)
	taskB := rig.createTaskAs(tokB, "authz credentials B", nil)
	t.Cleanup(func() {
		for _, id := range []string{taskA, taskB} {
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})

	code, body := rig.do("POST", "/api/tasks/"+taskA+"/credentials", tokA, map[string]any{
		"domain": "vpn.example", "username": "admin", "password": "plaintext-secret",
	})
	if code != http.StatusCreated {
		t.Fatalf("add credential = %d %v", code, body)
	}
	if got, _ := body["password"].(string); got != "plaintext-secret" {
		t.Fatalf("credential password = %q", got)
	}
	code, list := rig.doList("GET", "/api/tasks/"+taskA+"/credentials", tokA)
	if code != http.StatusOK {
		t.Fatalf("own credentials = %d %v", code, list)
	}
	if len(list) != 1 {
		t.Fatalf("own credentials = %v", list)
	}
	if item, _ := list[0].(map[string]any); item["password"] != "plaintext-secret" {
		t.Fatalf("plaintext credential missing: %v", list)
	}

	for _, path := range []string{"/credentials", ""} {
		code, _ := rig.do("GET", "/api/tasks/"+taskB+path, tokA, nil)
		if code != http.StatusForbidden {
			t.Fatalf("foreign GET %s = %d", path, code)
		}
	}
	if code, body := rig.do("GET", "/api/tasks/"+legacy+"/credentials", tokA, nil); code != http.StatusForbidden {
		t.Fatalf("legacy credentials = %d %v", code, body)
	}
	// Admins still read any task's plaintext credentials.
	if code, body := rig.do("GET", "/api/tasks/"+taskB+"/credentials", rig.adm, nil); code != http.StatusOK {
		t.Fatalf("admin foreign credentials = %d %v", code, body)
	}
}

func TestTaskQueryAndGlobalSurfaces(t *testing.T) {
	rig, _, tokA, _, tokB, legacy := authzFixture(t)
	taskA := rig.createTaskAs(tokA, "authz query A", nil)
	taskB := rig.createTaskAs(tokB, "authz query B", nil)
	t.Cleanup(func() {
		for _, id := range []string{taskA, taskB} {
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})

	for _, path := range []string{"/api/stats?task=" + taskA, "/api/report?task=" + taskA,
		"/api/audit?task=" + taskA, "/api/exploration/findings?task=" + taskA} {
		if code, body := rig.do("GET", path, tokA, nil); code != http.StatusOK {
			t.Fatalf("own %s = %d %v", path, code, body)
		}
	}
	for _, path := range []string{"/api/stats?task=" + taskB, "/api/report?task=" + taskB,
		"/api/audit?task=" + taskB, "/api/exploration/findings?task=" + taskB,
		"/api/exploration/findings?task_id=" + taskB, "/api/assets?task_id=" + taskB} {
		if code, body := rig.do("GET", path, tokA, nil); code != http.StatusForbidden {
			t.Fatalf("foreign %s = %d %v", path, code, body)
		}
	}
	if code, _ := rig.do("GET", "/api/stats?task="+legacy, tokA, nil); code != http.StatusForbidden {
		t.Fatalf("legacy stats = %d", code)
	}

	// Unscoped reads are pinned to the caller's implicit task.
	code, body := rig.do("POST", "/api/assets", tokA, map[string]any{
		"assets": []map[string]any{{"type": "root_domain", "domain": "authz-a.example"}},
	})
	if code != http.StatusOK {
		t.Fatalf("own asset insert = %d %v", code, body)
	}
	code, body = rig.do("POST", "/api/assets", rig.adm, map[string]any{
		"task_id": taskNum(t, taskB),
		"assets":  []map[string]any{{"type": "root_domain", "domain": "authz-b.example"}},
	})
	if code != http.StatusOK {
		t.Fatalf("admin asset insert = %d %v", code, body)
	}
	code, body = rig.do("GET", "/api/assets", tokA, nil)
	if code != http.StatusOK {
		t.Fatalf("asset list = %d %v", code, body)
	}
	domains := map[string]bool{}
	for _, raw := range body["assets"].([]any) {
		item, _ := raw.(map[string]any)
		domain, _ := item["domain"].(string)
		domains[domain] = true
	}
	if !domains["authz-a.example"] || domains["authz-b.example"] {
		t.Fatalf("asset list not scoped: %v", body)
	}

	// Findings list is scoped and the export checks selected ids.
	storeA, ok := rig.s.m.Task(taskA)
	if !ok {
		t.Fatal("task A not live")
	}
	if _, err := storeA.Store.AddNode(db.KindFinding, map[string]any{"summary": "authz finding A"}, 5, "confirmed", "worker", nil); err != nil {
		t.Fatal(err)
	}
	storeB, _ := rig.s.m.Task(taskB)
	if _, err := storeB.Store.AddNode(db.KindFinding, map[string]any{"summary": "authz finding B"}, 5, "confirmed", "worker", nil); err != nil {
		t.Fatal(err)
	}
	findingA, err := rig.s.m.pg.AddFinding(taskNum(t, taskA), 0, "idor", "authz finding A", "high", "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	findingB, err := rig.s.m.pg.AddFinding(taskNum(t, taskB), 0, "xss", "authz finding B", "high", "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = rig.s.m.pg.Exec(`DELETE FROM findings WHERE id IN ($1,$2)`, findingA, findingB)
	})
	code, list := rig.doList("GET", "/api/exploration/findings", tokA)
	if code != http.StatusOK {
		t.Fatalf("findings list = %d %v", code, list)
	}
	found := map[string]bool{}
	for _, raw := range list {
		item, _ := raw.(map[string]any)
		summary, _ := item["summary"].(string)
		found[summary] = true
	}
	if !found["authz finding A"] || found["authz finding B"] {
		t.Fatalf("findings list not scoped: %v", list)
	}
	if code, body := rig.do("GET", "/api/exploration/findings/export?scope=selected&ids="+strconv.FormatInt(findingA, 10)+"&format=csv", tokA, nil); code != http.StatusOK {
		t.Fatalf("own export = %d %v", code, body)
	}
	if code, _ := rig.do("GET", "/api/exploration/findings/export?scope=selected&ids="+strconv.FormatInt(findingB, 10)+"&format=csv", tokA, nil); code != http.StatusForbidden {
		t.Fatalf("foreign export = %d", code)
	}

	// Global surfaces stay admin-only for operators.
	for _, path := range []string{"/api/traffic", "/api/conversations", "/api/logs", "/api/workspace/list", "/api/skill-gaps", "/api/chat/mentions"} {
		if code, out := rig.do("GET", path, tokA, nil); code != http.StatusForbidden {
			t.Fatalf("operator GET %s = %d (%v), want 403", path, code, out)
		}
		if code, _ := rig.do("GET", path, rig.adm, nil); code != http.StatusOK {
			t.Fatalf("admin GET %s = %d", path, code)
		}
	}
}

func TestTaskBatchAndActiveOwnership(t *testing.T) {
	rig, _, tokA, _, tokB, _ := authzFixture(t)
	taskA := rig.createTaskAs(tokA, "authz batch A", nil)
	taskB := rig.createTaskAs(tokB, "authz batch B", nil)
	t.Cleanup(func() {
		for _, id := range []string{taskA, taskB} {
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})

	code, body := rig.do("POST", "/api/tasks/control/batch", tokA, map[string]any{
		"task_ids": []string{taskA}, "action": "pause",
	})
	if code != http.StatusOK {
		t.Fatalf("own batch = %d %v", code, body)
	}
	code, body = rig.do("POST", "/api/tasks/control/batch", tokA, map[string]any{
		"task_ids": []string{taskA, taskB}, "action": "pause",
	})
	if code != http.StatusForbidden {
		t.Fatalf("mixed batch = %d %v", code, body)
	}
	if code, body := rig.do("POST", "/api/tasks/control/batch", rig.adm, map[string]any{
		"task_ids": []string{taskA, taskB}, "action": "resume",
	}); code != http.StatusOK {
		t.Fatalf("admin mixed batch = %d %v", code, body)
	}

	if code, _ := rig.do("POST", "/api/active", tokA, map[string]any{"id": taskB}); code != http.StatusForbidden {
		t.Fatalf("foreign active = %d", code)
	}
	if code, body := rig.do("POST", "/api/active", tokA, map[string]any{"id": taskA}); code != http.StatusOK {
		t.Fatalf("own active = %d %v", code, body)
	}
}

func TestTaskSourceLinkOwnership(t *testing.T) {
	rig, _, tokA, _, tokB, _ := authzFixture(t)
	ownSource := rig.createTaskAs(tokA, "authz source A", nil)
	foreignSource := rig.createTaskAs(tokB, "authz source B", nil)
	t.Cleanup(func() {
		for _, id := range []string{ownSource, foreignSource} {
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})

	code, body := rig.do("POST", "/api/tasks", tokA, map[string]any{
		"description": "authz inherited", "goal": authzGoal, "seed_first_intent": false,
		"source_task_ids": []string{foreignSource},
	})
	if code != http.StatusForbidden {
		t.Fatalf("foreign source = %d %v", code, body)
	}
	code, body = rig.do("POST", "/api/tasks", tokA, map[string]any{
		"description": "authz inherited ok", "goal": authzGoal, "seed_first_intent": false,
		"source_task_ids": []string{ownSource},
	})
	if code != http.StatusCreated {
		t.Fatalf("own source = %d %v", code, body)
	}
	if id, _ := body["id"].(string); id != "" {
		t.Cleanup(func() { _, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id)) })
	}
	code, body = rig.do("POST", "/api/tasks", rig.adm, map[string]any{
		"description": "authz admin inherited", "goal": authzGoal, "seed_first_intent": false,
		"source_task_ids": []string{foreignSource},
	})
	if code != http.StatusCreated {
		t.Fatalf("admin source = %d %v", code, body)
	}
	if id, _ := body["id"].(string); id != "" {
		t.Cleanup(func() { _, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id)) })
	}
}

func TestTaskOwnershipSSEAndArchives(t *testing.T) {
	rig, _, tokA, _, tokB, legacy := authzFixture(t)
	taskA := rig.createTaskAs(tokA, "authz sse A", nil)
	taskB := rig.createTaskAs(tokB, "authz sse B", nil)
	t.Cleanup(func() {
		rig.cancel()
		rig.s.archiveWG.Wait()
		for _, id := range []string{taskA, taskB} {
			rig.s.engine.StopTask(id)
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})

	if code := rig.streamStatus("/api/exploration/activity/stream?task="+taskB, tokA); code != http.StatusForbidden {
		t.Fatalf("foreign SSE = %d", code)
	}
	if code := rig.streamStatus("/api/exploration/activity/stream?task="+taskA, tokA); code != http.StatusOK {
		t.Fatalf("own SSE = %d", code)
	}

	// Archive the A task and check list, detail and batch isolation.
	if _, err := rig.s.m.pg.Exec(`UPDATE tasks SET status='done' WHERE id=$1`, taskNum(t, taskA)); err != nil {
		t.Fatal(err)
	}
	code, body := rig.do("POST", "/api/tasks/"+taskA+"/archive", tokA, nil)
	if code != http.StatusAccepted {
		t.Fatalf("archive = %d %v", code, body)
	}
	archiveID, _ := body["id"].(float64)
	if archiveID == 0 {
		t.Fatalf("archive id missing: %v", body)
	}
	archivePath := "/api/task-archives/" + strconv.FormatInt(int64(archiveID), 10)

	code, body = rig.do("GET", "/api/task-archives", tokA, nil)
	if code != http.StatusOK {
		t.Fatalf("archive list = %d %v", code, body)
	}
	ids := map[float64]bool{}
	for _, raw := range body["items"].([]any) {
		item, _ := raw.(map[string]any)
		id, _ := item["id"].(float64)
		ids[id] = true
	}
	if !ids[archiveID] {
		t.Fatalf("own archive missing from list: %v", body)
	}
	code, body = rig.do("GET", "/api/task-archives", tokB, nil)
	for _, raw := range body["items"].([]any) {
		item, _ := raw.(map[string]any)
		if id, _ := item["id"].(float64); id == archiveID {
			t.Fatalf("archive list leaked %v", archiveID)
		}
	}
	if code, _ := rig.do("GET", archivePath, tokB, nil); code != http.StatusForbidden {
		t.Fatalf("foreign archive = %d", code)
	}
	if code, _ := rig.do("GET", archivePath, rig.adm, nil); code != http.StatusOK {
		t.Fatalf("admin archive = %d", code)
	}
	if code, _ := rig.do("POST", "/api/task-archives/restore/batch", tokB, map[string]any{
		"archive_ids": []int64{int64(archiveID)},
	}); code != http.StatusForbidden {
		t.Fatalf("foreign archive batch = %d", code)
	}
	if code, _ := rig.do("POST", "/api/task-archives/restore/batch", tokA, map[string]any{
		"archive_ids": []int64{int64(archiveID)},
	}); code != http.StatusAccepted {
		t.Fatalf("own archive batch = %d", code)
	}
	_ = legacy
}

func TestDisabledOperatorLosesTaskAccess(t *testing.T) {
	rig, _, tokA, _, _, _ := authzFixture(t)
	taskA := rig.createTaskAs(tokA, "authz disabled A", nil)
	t.Cleanup(func() { _, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, taskA)) })

	var id int64
	if err := rig.s.m.pg.QueryRow(`SELECT id FROM operators WHERE username LIKE 'rbac-authz-a-%' ORDER BY id DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if code, _ := rig.do("PATCH", "/api/operators/"+itoa(id), rig.adm, map[string]any{"disabled": true}); code != http.StatusOK {
		t.Fatalf("disable = %d", code)
	}
	if code, _ := rig.do("GET", "/api/tasks/"+taskA, tokA, nil); code != http.StatusUnauthorized {
		t.Fatalf("disabled detail = %d", code)
	}
}

func TestAuthorizeTaskRequestClassification(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{}}}
	id := &authIdentity{Operator: db.Operator{Username: "op"}, Role: db.RoleOperator}
	r := httptest.NewRequest(http.MethodGet, "/api/traffic", nil)
	if s.authorizeTaskRequest(httptest.NewRecorder(), r, id) {
		t.Fatal("/api/traffic must fall through to admin-only")
	}
	r = httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	if s.authorizeTaskRequest(httptest.NewRecorder(), r, id) {
		t.Fatal("/api/logs must fall through to admin-only")
	}
}
