// SPDX-License-Identifier: AGPL-3.0-or-later
// Operator bootstrap, the role matrix, API tokens, attribution and disabled
// accounts over real HTTP and PostgreSQL.

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
	"golang.org/x/crypto/bcrypt"
)

const rbacAdminPassword = "rbac-admin-pass-123"

// rbacRig is a full server with a clean password state and a logged-in admin.
type rbacRig struct {
	t      *testing.T
	s      *Server
	adm    string
	cancel context.CancelFunc
}

func newRBACRig(t *testing.T) *rbacRig {
	t.Helper()
	pinKorean(t)
	if _, _, err := db.DSN(); err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	clean := func() {
		_, _ = m.pg.Exec(`DELETE FROM operators WHERE username='KUDETA' OR username LIKE 'rbac-%'`)
		_, _ = m.pg.Exec(`DELETE FROM settings WHERE key=$1`, authPassKey)
	}
	clean()
	t.Cleanup(clean)
	t.Setenv(adminPasswordEnv, rbacAdminPassword)
	t.Setenv(setupTokenEnv, "")
	baseline := map[string]bool{}
	for _, task := range m.List() {
		baseline[task.ID] = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	t.Cleanup(func() {
		cancel()
		for _, task := range m.List() {
			s.engine.StopTask(task.ID)
		}
		s.archiveWG.Wait()
		if s.side != nil {
			<-s.side.done
		}
		for _, task := range m.List() {
			if !baseline[task.ID] {
				_, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
			}
		}
	})
	rig := &rbacRig{t: t, s: s, cancel: cancel}
	code, body := rig.do("POST", "/api/auth/login", "", map[string]any{
		"username": "KUDETA", "password": rbacAdminPassword,
	})
	if code != http.StatusOK {
		t.Fatalf("admin login = %d %v", code, body)
	}
	rig.adm, _ = body["token"].(string)
	return rig
}

func (r *rbacRig) do(method, path, token string, body map[string]any) (int, map[string]any) {
	r.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// createOperator makes an account and logs in, returning its id and token.
func (r *rbacRig) createOperator(username, role string) (int64, string) {
	r.t.Helper()
	password := "rbac-" + username + "-pass"
	code, body := r.do("POST", "/api/operators", r.adm, map[string]any{
		"username": username, "password": password, "role": role,
	})
	if code != http.StatusCreated {
		r.t.Fatalf("create %s = %d %v", username, code, body)
	}
	id, _ := body["id"].(float64)
	code, body = r.do("POST", "/api/auth/login", "", map[string]any{"username": username, "password": password})
	if code != http.StatusOK {
		r.t.Fatalf("login %s = %d %v", username, code, body)
	}
	token, _ := body["token"].(string)
	return int64(id), token
}

func TestOperatorBootstrapKeepsLegacyLogin(t *testing.T) {
	rig := newRBACRig(t)
	op, err := rig.s.m.pg.GetOperatorByUsername("KUDETA")
	if err != nil {
		t.Fatalf("bootstrap row: %v", err)
	}
	if op.Role != db.RoleAdmin || op.Disabled {
		t.Fatalf("bootstrap operator = %+v", op)
	}
	hash, _, err := rig.s.m.pg.GetSetting(authPassKey)
	if err != nil || hash == "" {
		t.Fatalf("legacy password setting missing: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(op.PasswordHash), []byte(rbacAdminPassword)) != nil {
		t.Fatal("bootstrap hash does not match the env password")
	}
	code, _ := rig.do("GET", "/api/tasks", rig.adm, nil)
	if code != http.StatusOK {
		t.Fatalf("legacy admin token = %d", code)
	}
}

func TestRoleMatrix(t *testing.T) {
	rig := newRBACRig(t)
	id, opTok := rig.createOperator("rbac-matrix", "operator")

	// Task-derived surfaces need an assigned task, so an operator without one
	// gets the scope refusal; /api/traffic is global and admin-only.
	for _, path := range []string{"/api/tasks"} {
		if code, body := rig.do("GET", path, opTok, nil); code != http.StatusOK {
			t.Fatalf("operator GET %s = %d %v", path, code, body)
		}
	}
	for _, path := range []string{"/api/assets", "/api/exploration/findings", "/api/traffic"} {
		if code, body := rig.do("GET", path, opTok, nil); code != http.StatusForbidden {
			t.Fatalf("operator GET %s = %d %v", path, code, body)
		}
	}
	for _, path := range []string{"/api/settings", "/api/llm", "/api/mcp", "/api/notify/channels", "/api/operators", "/api/update/check", "/api/traffic"} {
		if code, body := rig.do("GET", path, opTok, nil); code != http.StatusForbidden {
			t.Fatalf("operator GET %s = %d %v", path, code, body)
		}
	}
	if code, _ := rig.do("GET", "/api/operators", rig.adm, nil); code != http.StatusOK {
		t.Fatalf("admin GET /api/operators = %d", code)
	}
	if code, _ := rig.do("DELETE", "/api/operators/999999", opTok, nil); code != http.StatusForbidden {
		t.Fatalf("operator DELETE operator = %d", code)
	}
	if code, _ := rig.do("DELETE", "/api/operators/999999", rig.adm, nil); code != http.StatusNotFound {
		t.Fatalf("admin DELETE missing operator = %d", code)
	}
	if code, _ := rig.do("GET", "/api/auth/tokens", opTok, nil); code != http.StatusOK {
		t.Fatalf("operator own tokens = %d", code)
	}
	_ = id
}

func TestAPITokenAuthAndRevocation(t *testing.T) {
	rig := newRBACRig(t)
	_, opTok := rig.createOperator("rbac-token", "operator")
	code, body := rig.do("POST", "/api/auth/tokens", opTok, map[string]any{"name": "cli"})
	if code != http.StatusCreated {
		t.Fatalf("create token = %d %v", code, body)
	}
	raw, _ := body["token"].(string)
	if !strings.HasPrefix(raw, db.APITokenPrefix) {
		t.Fatalf("token = %q", raw)
	}
	code, _ = rig.do("GET", "/api/tasks", raw, nil)
	if code != http.StatusOK {
		t.Fatalf("API token task list = %d", code)
	}
	code, _ = rig.do("GET", "/api/settings", raw, nil)
	if code != http.StatusForbidden {
		t.Fatalf("operator token on admin route = %d", code)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var used bool
		if err := rig.s.m.pg.QueryRow(`SELECT last_used IS NOT NULL FROM api_tokens WHERE hash=$1`, db.HashAPIToken(raw)).Scan(&used); err != nil {
			t.Fatal(err)
		}
		if used {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("last_used was not eventually stamped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var tokenID int64
	if err := rig.s.m.pg.QueryRow(`SELECT id FROM api_tokens WHERE hash=$1`, db.HashAPIToken(raw)).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	if code, _ := rig.do("DELETE", "/api/auth/tokens/"+itoa(tokenID), raw, nil); code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	if code, _ := rig.do("GET", "/api/tasks", raw, nil); code != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d", code)
	}
}

func TestTaskAttribution(t *testing.T) {
	rig := newRBACRig(t)
	_, opTok := rig.createOperator("rbac-author", "operator")
	code, body := rig.do("POST", "/api/tasks", opTok, map[string]any{
		"description":       "attribution task",
		"goal":              authzGoal,
		"seed_first_intent": false,
	})
	if code != http.StatusCreated {
		t.Fatalf("create task = %d %v", code, body)
	}
	taskID, _ := body["id"].(string)
	var createdBy string
	var expID int64
	if err := rig.s.m.pg.QueryRow(`SELECT COALESCE(created_by,''), exploration_id FROM tasks WHERE id=$1`,
		taskID).Scan(&createdBy, &expID); err != nil {
		t.Fatal(err)
	}
	if createdBy != "rbac-author" {
		t.Fatalf("created_by = %q", createdBy)
	}
	var worker string
	if err := rig.s.m.pg.QueryRow(`SELECT COALESCE(worker,'') FROM activity
WHERE exploration_id=$1 AND kind='audit' ORDER BY id LIMIT 1`, expID).Scan(&worker); err != nil {
		t.Fatal(err)
	}
	if worker != "rbac-author" {
		t.Fatalf("audit worker = %q", worker)
	}
}

func TestDisabledOperator(t *testing.T) {
	rig := newRBACRig(t)
	id, opTok := rig.createOperator("rbac-disabled", "operator")
	code, _ := rig.do("POST", "/api/auth/tokens", opTok, map[string]any{"name": "kept"})
	if code != http.StatusCreated {
		t.Fatalf("create token = %d", code)
	}
	tokens, err := rig.s.m.pg.ListAPITokens(&id)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens = %v (%v)", tokens, err)
	}
	raw := ""
	_ = raw
	if code, _ := rig.do("PATCH", "/api/operators/"+itoa(id), rig.adm, map[string]any{"disabled": true}); code != http.StatusOK {
		t.Fatalf("disable = %d", code)
	}
	if code, _ := rig.do("GET", "/api/tasks", opTok, nil); code != http.StatusUnauthorized {
		t.Fatalf("disabled JWT = %d", code)
	}
	if code, _ := rig.do("GET", "/api/tasks", raw, nil); code != http.StatusUnauthorized {
		t.Fatalf("disabled API token = %d", code)
	}
	if code, body := rig.do("POST", "/api/auth/login", "", map[string]any{
		"username": "rbac-disabled", "password": "rbac-rbac-disabled-pass",
	}); code != http.StatusUnauthorized ||
		(body["error"] != errAccountDisabled && body["error"] != trMsg(errAccountDisabled)) {
		t.Fatalf("disabled login = %d %v", code, body)
	}
}

func TestLastAdminGuard(t *testing.T) {
	rig := newRBACRig(t)
	id, admTok := rig.createOperator("rbac-second-admin", "admin")
	kudeta, err := rig.s.m.pg.GetOperatorByUsername("KUDETA")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := rig.do("PATCH", "/api/operators/"+itoa(kudeta.ID), admTok, map[string]any{"role": "operator"}); code != http.StatusOK {
		t.Fatalf("demote KUDETA = %d", code)
	}
	if code, body := rig.do("PATCH", "/api/operators/"+itoa(id), admTok, map[string]any{"role": "operator"}); code != http.StatusConflict {
		t.Fatalf("demote last admin = %d %v", code, body)
	}
	if code, _ := rig.do("DELETE", "/api/operators/"+itoa(kudeta.ID), admTok, nil); code != http.StatusOK {
		t.Fatalf("delete demoted operator = %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
