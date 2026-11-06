// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// Regressions for fail-closed auth reads, the bcrypt byte ceiling and
// first-run env bootstrap. GetSetting uses "" both for "unset" and "read
// failed"; only the error separates them, and folding it into "unset" opens
// the setup door during a database outage. Closing the pool produces the read
// failures below.

func TestAuthStatusFailsClosedWhenDataSourceUnavailable(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()
	if err := m.pg.Close(); err != nil {
		t.Fatal(err)
	}

	s := &Server{m: m}
	w := httptest.NewRecorder()
	s.authStatus(w, httptest.NewRequest("GET", "/api/auth/status", nil))

	if w.Code != 503 {
		t.Fatalf("status = %d, want 503 (an unreadable store must not look uninitialized); body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Initialized *bool `json:"initialized"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err == nil && payload.Initialized != nil {
		t.Fatalf("a failed read must not answer initialized=%v", *payload.Initialized)
	}
}

func TestAuthInitFailsClosedWhenDataSourceUnavailable(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()
	if err := m.pg.Close(); err != nil {
		t.Fatal(err)
	}

	s := &Server{m: m}
	w := httptest.NewRecorder()
	body := strings.NewReader(`{"password":"correct horse battery","setup_token":"x"}`)
	s.authInit(w, httptest.NewRequest("POST", "/api/auth/init", body))

	if w.Code != 503 {
		t.Fatalf("status = %d, want 503 (an unauthenticated caller must not overwrite on a blip); body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "token") {
		t.Fatalf("a failed read must not issue a token: %s", w.Body.String())
	}
}

// 73 bytes passes the old handler checks but makes bcrypt fail at hash time;
// the byte cap must turn it into a 400 first.
func TestAuthInitRejectsTooLongPasswordDB(t *testing.T) {
	pinKorean(t)
	rig := newAuthTestRig(t)
	code, body := rig.do("POST", "/api/auth/init", "", map[string]any{
		"password":    strings.Repeat("a", maxPasswordBytes+1),
		"setup_token": rig.s.currentSetupToken(),
	})
	rig.expect(400, code, body, authErrPasswordTooLong)
}

// With an unreadable store neither the cache nor the key may degrade to the
// empty hash: that would make signingKey("") fall back to the raw file key.
func TestVerifyTokenFailsClosedWhenDataSourceUnavailable(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()
	if err := m.pg.Close(); err != nil {
		t.Fatal(err)
	}

	s := &Server{m: m, jwtKey: []byte(strings.Repeat("s", 32))}
	tok, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}
	if s.verifyToken(tok) {
		t.Fatal("no token may pass while the password state is unreadable")
	}
}

func TestBootstrapAuthSkipsFirstRunWhenDataSourceUnavailable(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()
	if err := m.pg.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(adminPasswordEnv, "env-admin-pass-123")

	s := &Server{m: m}
	s.bootstrapAuth()
	s.authMu.Lock()
	loaded := s.passHashLoaded
	s.authMu.Unlock()
	if loaded {
		t.Fatal("a failed read must not be cached as \"no password\"")
	}
}

// The env bootstrap is first-set-only: a later instance with a different env
// value must not overwrite what another instance stored.
func TestBootstrapAdminPasswordEnvDoesNotOverwriteDB(t *testing.T) {
	rig := newAuthTestRig(t)
	t.Setenv(adminPasswordEnv, "first-admin-pass-123")
	rig.s.bootstrapAuth()
	first, err := rig.s.reloadPassHash()
	if err != nil || first == "" {
		t.Fatalf("first instance should set the password (err=%v)", err)
	}

	inserted, err := rig.s.m.pg.InsertSettingIfAbsent(authPassKey, "second-hash")
	if err != nil {
		t.Fatal(err)
	}
	if inserted {
		t.Fatal("insert-if-absent must lose against the existing password")
	}

	t.Setenv(adminPasswordEnv, "second-admin-pass-456")
	s2 := &Server{m: rig.s.m, jwtKey: rig.s.jwtKey}
	s2.bootstrapAuth()
	if got, _ := s2.reloadPassHash(); got != first {
		t.Fatal("a second instance overwrote the stored password")
	}
}

func TestBootstrapAdminPasswordEnvRejectsOverBcryptLimitDB(t *testing.T) {
	rig := newAuthTestRig(t)
	t.Setenv(adminPasswordEnv, strings.Repeat("a", maxPasswordBytes+1))
	rig.s.bootstrapAuth()
	if hash, _ := rig.s.reloadPassHash(); hash != "" {
		t.Fatal("an env password above the bcrypt cap must be ignored")
	}
	if rig.s.currentSetupToken() == "" {
		t.Fatal("an ignored env value must leave the setup-token path active")
	}
}
