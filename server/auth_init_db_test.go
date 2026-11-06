// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/itskaism/kudeta/db"
)

// End-to-end database coverage of the first-run takeover defense: init without
// the console token, the full init/login/change cycle, outside resets revoking
// tokens and the login throttle. Skips like the other integration tests when
// no database is configured.

type authTestRig struct {
	t *testing.T
	s *Server
	h http.Handler
}

func newAuthTestRig(t *testing.T) *authTestRig {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	clear := func() { _, _ = d.Exec(`DELETE FROM settings WHERE key = $1`, authPassKey) }
	clear()
	t.Cleanup(clear)
	t.Setenv(setupTokenEnv, "")
	t.Setenv(adminPasswordEnv, "")

	s := &Server{m: &Manager{pg: d}, jwtKey: []byte(strings.Repeat("s", 32))}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/auth/status", s.authStatus)
	mux.HandleFunc("POST /api/auth/init", s.authInit)
	mux.HandleFunc("POST /api/auth/login", s.authLogin)
	mux.HandleFunc("POST /api/auth/change-password", s.authChangePassword)
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return &authTestRig{t: t, s: s, h: s.requireAuth(mux)}
}

func (r *authTestRig) do(method, path, token string, body map[string]any) (int, map[string]any) {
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
	r.h.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (r *authTestRig) expect(code, got int, body map[string]any, wantErr string) {
	r.t.Helper()
	if got != code {
		r.t.Fatalf("status = %d, want %d (body=%v)", got, code, body)
	}
	if wantErr != "" {
		if msg, _ := body["error"].(string); msg != wantErr {
			r.t.Fatalf("error = %q, want %q", msg, wantErr)
		}
	}
}

func TestAuthInitRequiresSetupTokenDB(t *testing.T) {
	pinKorean(t)
	rig := newAuthTestRig(t)
	s := rig.s
	s.bootstrapAuth()
	if hash, _ := s.cachedPassHash(); hash != "" {
		t.Fatal("a blank database must start without a password")
	}
	setup := s.currentSetupToken()
	if setup == "" {
		t.Fatal("startup must issue a setup token")
	}

	code, body := rig.do(http.MethodGet, "/api/auth/status", "", nil)
	rig.expect(http.StatusOK, code, body, "")
	if body["initialized"] != false || body["setup_token_required"] != true {
		t.Fatalf("pre-init status = %v", body)
	}

	// The reported PoC: password only, no setup token.
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "attacker-set-password-123!"})
	rig.expect(http.StatusForbidden, code, body, authErrSetupTokenInvalid)
	if _, ok := body["token"]; ok {
		t.Fatal("a rejected init must not issue a token")
	}
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "attacker-set-password-123!", "setup_token": "guess"})
	rig.expect(http.StatusForbidden, code, body, authErrSetupTokenInvalid)
	if hash, _ := s.reloadPassHash(); hash != "" {
		t.Fatal("a rejected init must store nothing")
	}

	// The token does not bypass the server-side policy.
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "short", "setup_token": setup})
	rig.expect(http.StatusBadRequest, code, body, authErrPasswordTooShort)
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "", "setup_token": setup})
	rig.expect(http.StatusBadRequest, code, body, authErrPasswordEmpty)

	// Whitespace around the pasted token is tolerated.
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "operator-pass-123", "setup_token": " " + setup + "\n"})
	rig.expect(http.StatusOK, code, body, "")
	tok1, _ := body["token"].(string)
	if tok1 == "" {
		t.Fatal("a successful init must return a token")
	}
	code, body = rig.do(http.MethodGet, "/api/ping", tok1, nil)
	rig.expect(http.StatusOK, code, body, "")
	code, body = rig.do(http.MethodGet, "/api/ping", "", nil)
	rig.expect(http.StatusUnauthorized, code, body, authErrUnauthorized)
	code, body = rig.do(http.MethodGet, "/api/auth/status", "", nil)
	rig.expect(http.StatusOK, code, body, "")
	if body["initialized"] != true || body["setup_token_required"] != false {
		t.Fatalf("post-init status = %v", body)
	}

	// Knowing the token does not re-open a set password.
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "second-pass-123", "setup_token": setup})
	rig.expect(http.StatusForbidden, code, body, authErrPasswordAlreadySet)

	// Both user name and password must match.
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "wrong-pass-123"})
	rig.expect(http.StatusUnauthorized, code, body, authErrBadCredential)
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "admin", "password": "operator-pass-123"})
	rig.expect(http.StatusUnauthorized, code, body, authErrBadCredential)
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "operator-pass-123"})
	rig.expect(http.StatusOK, code, body, "")
	tok2, _ := body["token"].(string)
	code, body = rig.do(http.MethodGet, "/api/ping", tok2, nil)
	rig.expect(http.StatusOK, code, body, "")

	// A password change kills every earlier token and returns a live one.
	code, body = rig.do(http.MethodPost, "/api/auth/change-password", tok1, map[string]any{"old_password": "nope-nope-123", "new_password": "changed-pass-123"})
	rig.expect(http.StatusUnauthorized, code, body, authErrCurrentPasswordWrong)
	code, body = rig.do(http.MethodPost, "/api/auth/change-password", tok1, map[string]any{"old_password": "operator-pass-123", "new_password": "short"})
	rig.expect(http.StatusBadRequest, code, body, authErrPasswordTooShort)
	code, body = rig.do(http.MethodPost, "/api/auth/change-password", tok1, map[string]any{"old_password": "operator-pass-123", "new_password": "changed-pass-123"})
	rig.expect(http.StatusOK, code, body, "")
	tok3, _ := body["token"].(string)
	if tok3 == "" {
		t.Fatal("a successful change must return a fresh token")
	}
	for _, old := range []string{tok1, tok2} {
		code, body = rig.do(http.MethodGet, "/api/ping", old, nil)
		rig.expect(http.StatusUnauthorized, code, body, authErrTokenInvalid)
	}
	code, body = rig.do(http.MethodGet, "/api/ping", tok3, nil)
	rig.expect(http.StatusOK, code, body, "")
	code, body = rig.do(http.MethodPost, "/api/auth/change-password", tok1, map[string]any{"old_password": "changed-pass-123", "new_password": "another-pass-123"})
	rig.expect(http.StatusUnauthorized, code, body, authErrUnauthorized)

	// An outside reset (reset-password.sh) is picked up without a restart:
	// the token survives until the cache window expires, then dies.
	resetHash, err := bcrypt.GenerateFromPassword([]byte("reset-pass-123"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetSetting(authPassKey, string(resetHash)); err != nil {
		t.Fatal(err)
	}
	code, body = rig.do(http.MethodGet, "/api/ping", tok3, nil)
	rig.expect(http.StatusOK, code, body, "")
	prevTTL := passHashCacheTTL
	passHashCacheTTL = 0
	t.Cleanup(func() { passHashCacheTTL = prevTTL })
	code, body = rig.do(http.MethodGet, "/api/ping", tok3, nil)
	rig.expect(http.StatusUnauthorized, code, body, authErrTokenInvalid)
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "changed-pass-123"})
	rig.expect(http.StatusUnauthorized, code, body, authErrBadCredential)
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "reset-pass-123"})
	rig.expect(http.StatusOK, code, body, "")
	tok4, _ := body["token"].(string)
	code, body = rig.do(http.MethodGet, "/api/ping", tok4, nil)
	rig.expect(http.StatusOK, code, body, "")
}

func TestAuthLoginThrottledDB(t *testing.T) {
	pinKorean(t)
	rig := newAuthTestRig(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("operator-pass-123"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.s.m.pg.SetSetting(authPassKey, string(hash)); err != nil {
		t.Fatal(err)
	}
	rig.s.bootstrapAuth()
	for range authFreeFailures {
		code, body := rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "brute-force-attempt"})
		rig.expect(http.StatusUnauthorized, code, body, authErrBadCredential)
	}
	code, body := rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "operator-pass-123"})
	rig.expect(http.StatusTooManyRequests, code, body, authErrTooManyAttempts)
	if _, ok := body["token"]; ok {
		t.Fatal("a cooled-down client must not receive a token even with the right password")
	}
	rig.s.limiter().reset(clientKey(httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)))
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "operator-pass-123"})
	rig.expect(http.StatusOK, code, body, "")
}

func TestAuthBootstrapAdminPasswordEnvDB(t *testing.T) {
	pinKorean(t)
	rig := newAuthTestRig(t)
	t.Setenv(adminPasswordEnv, "env-admin-pass-123")
	rig.s.bootstrapAuth()
	code, body := rig.do(http.MethodGet, "/api/auth/status", "", nil)
	rig.expect(http.StatusOK, code, body, "")
	if body["initialized"] != true {
		t.Fatalf("the env password should initialize the instance: %v", body)
	}
	code, body = rig.do(http.MethodPost, "/api/auth/init", "", map[string]any{"password": "attacker-set-password-123!", "setup_token": rig.s.currentSetupToken()})
	rig.expect(http.StatusForbidden, code, body, authErrPasswordAlreadySet)
	code, body = rig.do(http.MethodPost, "/api/auth/login", "", map[string]any{"username": "KUDETA", "password": "env-admin-pass-123"})
	rig.expect(http.StatusOK, code, body, "")
	tok, _ := body["token"].(string)
	code, body = rig.do(http.MethodGet, "/api/ping", tok, nil)
	rig.expect(http.StatusOK, code, body, "")

	// A too-short env value is ignored and leaves the setup-token path.
	_, _ = rig.s.m.pg.Exec(`DELETE FROM settings WHERE key = $1`, authPassKey)
	t.Setenv(adminPasswordEnv, "short")
	s2 := &Server{m: rig.s.m, jwtKey: rig.s.jwtKey}
	s2.bootstrapAuth()
	if hash, _ := s2.cachedPassHash(); hash != "" {
		t.Fatal("an env password under eight characters must be ignored")
	}
	if s2.currentSetupToken() == "" {
		t.Fatal("an ignored env value must still issue a setup token")
	}
}
