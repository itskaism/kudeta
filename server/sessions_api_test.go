// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestSessionsRBACNonAdminIsolationUnit(t *testing.T) {
	now := time.Now().Unix()
	m := &Manager{
		dir: t.TempDir(),
		tasks: map[string]*Task{
			"1": {ID: "1", ExpID: 101, Name: "Alice task", CreatedBy: "alice", CreatedAt: now - 30},
			"2": {ID: "2", ExpID: 102, Name: "Bob task", CreatedBy: "bob", CreatedAt: now - 20},
			"3": {ID: "3", ExpID: 103, Name: "Legacy task", CreatedBy: "", CreatedAt: now - 10},
		},
	}
	s := &Server{
		m:        m,
		engine:   NewEngine(m),
		chatBusy: map[string]bool{},
	}

	alice := &authIdentity{Operator: db.Operator{Username: "alice"}, Role: db.RoleOperator}
	admin := &authIdentity{Operator: db.Operator{Username: "admin"}, Role: db.RoleAdmin}

	// 1. authorizeTaskRequest must allow non-admin GET /api/sessions (200, not 403).
	authReq := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	authRec := httptest.NewRecorder()
	if !s.authorizeTaskRequest(authRec, authReq, alice) {
		t.Fatalf("authorizeTaskRequest denied non-admin GET /api/sessions: status=%d body=%s",
			authRec.Code, authRec.Body.String())
	}

	// 2. listUnifiedSessions returns ONLY alice's own task for non-admin alice.
	reqAlice := withOperator(httptest.NewRequest(http.MethodGet, "/api/sessions", nil), alice)
	recAlice := httptest.NewRecorder()
	s.listUnifiedSessions(recAlice, reqAlice)
	if recAlice.Code != http.StatusOK {
		t.Fatalf("non-admin GET /api/sessions = %d body=%s", recAlice.Code, recAlice.Body.String())
	}
	var aliceResp struct {
		Sessions []UnifiedSessionItem `json:"sessions"`
	}
	if err := json.Unmarshal(recAlice.Body.Bytes(), &aliceResp); err != nil {
		t.Fatalf("decode alice sessions: %v", err)
	}
	if len(aliceResp.Sessions) != 1 || aliceResp.Sessions[0].Key != "task:1" {
		t.Fatalf("alice sessions = %+v, want only [task:1]", aliceResp.Sessions)
	}

	// 3. Admin sees all tasks (alice, bob, legacy).
	reqAdmin := withOperator(httptest.NewRequest(http.MethodGet, "/api/sessions", nil), admin)
	recAdmin := httptest.NewRecorder()
	s.listUnifiedSessions(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin GET /api/sessions = %d body=%s", recAdmin.Code, recAdmin.Body.String())
	}
	var adminResp struct {
		Sessions []UnifiedSessionItem `json:"sessions"`
	}
	if err := json.Unmarshal(recAdmin.Body.Bytes(), &adminResp); err != nil {
		t.Fatalf("decode admin sessions: %v", err)
	}
	if len(adminResp.Sessions) != 3 {
		t.Fatalf("admin sessions count = %d, want 3 (%+v)", len(adminResp.Sessions), adminResp.Sessions)
	}
}

func TestSessionsRBACNonAdminIsolationHTTP(t *testing.T) {
	rig := newRBACRig(t)
	userA := authzName(t, "sess-a")
	userB := authzName(t, "sess-b")
	_, tokA := rig.createOperator(userA, "operator")
	_, tokB := rig.createOperator(userB, "operator")

	taskA := rig.createTaskAs(tokA, "sessions rbac task A", nil)
	taskB := rig.createTaskAs(tokB, "sessions rbac task B", nil)
	adminTask := rig.createTaskAs(rig.adm, "sessions rbac admin task", nil)
	legacyTask := rig.createTaskAs(rig.adm, "sessions rbac legacy task", nil)
	if _, err := rig.s.m.pg.Exec(`UPDATE tasks SET created_by=NULL WHERE id=$1`, taskNum(t, legacyTask)); err != nil {
		t.Fatalf("clear legacy owner: %v", err)
	}
	if lt, ok := rig.s.m.Task(legacyTask); ok {
		lt.CreatedBy = ""
	}

	// Create a standalone conversation (admin-only surface).
	conv, err := rig.s.m.pg.CreateConversation("auto", "Admin-only standalone chat", nil)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	t.Cleanup(func() { _, _ = rig.s.m.pg.Exec(`DELETE FROM conversations WHERE id=$1`, conv.ID) })

	fetchHTTP := func(token string) (int, []UnifiedSessionItem) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		rig.s.Handler().ServeHTTP(rec, req)
		var out struct {
			Sessions []UnifiedSessionItem `json:"sessions"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Sessions
	}

	// Non-admin operator A gets 200 OK, sees ONLY taskA, and zero conversations or foreign tasks.
	codeA, sessA := fetchHTTP(tokA)
	if codeA != http.StatusOK {
		t.Fatalf("non-admin GET /api/sessions = %d, want 200", codeA)
	}
	keysA := map[string]bool{}
	for _, item := range sessA {
		if item.Kind == "conversation" {
			t.Fatalf("non-admin leaked standalone conversation %+v", item)
		}
		keysA[item.Key] = true
	}
	if !keysA["task:"+taskA] {
		t.Fatalf("non-admin missing own task:%s in %+v", taskA, sessA)
	}
	for _, forbidden := range []string{"task:" + taskB, "task:" + adminTask, "task:" + legacyTask, fmt.Sprintf("conversation:%d", conv.ID)} {
		if keysA[forbidden] {
			t.Fatalf("non-admin leaked forbidden session %q", forbidden)
		}
	}

	// Admin sees all tasks AND the standalone conversation.
	codeAdm, sessAdm := fetchHTTP(rig.adm)
	if codeAdm != http.StatusOK {
		t.Fatalf("admin GET /api/sessions = %d, want 200", codeAdm)
	}
	keysAdm := map[string]bool{}
	for _, item := range sessAdm {
		keysAdm[item.Key] = true
	}
	for _, want := range []string{"task:" + taskA, "task:" + taskB, "task:" + adminTask, "task:" + legacyTask, fmt.Sprintf("conversation:%d", conv.ID)} {
		if !keysAdm[want] {
			t.Fatalf("admin GET /api/sessions missing %q", want)
		}
	}
}
