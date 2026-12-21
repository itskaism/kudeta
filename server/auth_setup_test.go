// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// DB-less contracts of the first-run defense: token binding, setup-token
// handling, the failure limiter and client identity. The full database flow
// lives in auth_init_db_test.go.

func TestSigningKeyBoundToPasswordHash(t *testing.T) {
	s := &Server{jwtKey: []byte(strings.Repeat("k", 32))}
	if !bytes.Equal(s.signingKey(""), s.jwtKey) {
		t.Fatal("an unset password must fall back to the file key")
	}
	tok, err := signJWT(s.signingKey("hash-one"))
	if err != nil {
		t.Fatal(err)
	}
	if !verifyJWT(tok, s.signingKey("hash-one")) {
		t.Fatal("the key derived from the signing hash must verify")
	}
	if verifyJWT(tok, s.signingKey("hash-two")) {
		t.Fatal("a different password hash must invalidate the token")
	}
	if verifyJWT(tok, s.signingKey("")) {
		t.Fatal("a derived-key token must not verify with the raw file key")
	}
}

func TestVerifyTokenTracksPasswordChangeAndUA(t *testing.T) {
	s := &Server{jwtKey: []byte(strings.Repeat("v", 32))}
	s.setPassHash("hash-one")
	tok, err := signJWT(s.signingKey("hash-one"), "browser-A")
	if err != nil {
		t.Fatal(err)
	}
	if !s.verifyToken(tok, "browser-A") {
		t.Fatal("a token bound to this client must pass")
	}
	if s.verifyToken(tok, "browser-B") {
		t.Fatal("a copied token must not pass from another User-Agent")
	}
	s.setPassHash("hash-two")
	if s.verifyToken(tok, "browser-A") {
		t.Fatal("a password change must revoke earlier tokens")
	}
	if s.verifyToken("") {
		t.Fatal("an empty token must never pass")
	}
	unbound, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyJWT(unbound, s.jwtKey, "browser-B") || !verifyJWT(unbound, s.jwtKey, "") {
		t.Fatal("an unbound token must pass from any User-Agent")
	}
}

func TestSetupTokenEnvAndRandom(t *testing.T) {
	t.Setenv(setupTokenEnv, "fixed-setup-token")
	s := &Server{}
	if !s.checkSetupToken(" \n fixed-setup-token \t") {
		t.Fatal("the env token must match after trimming")
	}
	for _, bad := range []string{"fixed-setup-tokeN", ""} {
		if s.checkSetupToken(bad) {
			t.Fatalf("token %q must be rejected", bad)
		}
	}

	t.Setenv(setupTokenEnv, "")
	s = &Server{}
	tok := s.currentSetupToken()
	if len(tok) != setupTokenLen {
		t.Fatalf("random setup token length = %d, want %d", len(tok), setupTokenLen)
	}
	if s.currentSetupToken() != tok {
		t.Fatal("the issued token must be stable until cleared")
	}
	if !s.checkSetupToken(tok) {
		t.Fatal("the issued token must match itself")
	}
	if s.checkSetupToken(tok[:len(tok)-1]) {
		t.Fatal("a truncated token must be rejected")
	}
	s.clearSetupToken()
	if next := s.currentSetupToken(); next == tok || len(next) != setupTokenLen {
		t.Fatal("clearing must force a fresh random token")
	}
}

func TestAuthLimiterCooldown(t *testing.T) {
	l := newAuthLimiter()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	const client = "203.0.113.9"

	for i := 1; i <= authFreeFailures; i++ {
		if !l.allow(client) {
			t.Fatalf("attempt %d must still be allowed", i)
		}
		l.fail(client)
	}
	if l.allow(client) {
		t.Fatal("the free allowance must be followed by a cooldown")
	}
	now = now.Add(authCooldownBase + time.Second)
	if !l.allow(client) {
		t.Fatal("the first cooldown must expire")
	}
	l.fail(client)
	now = now.Add(authCooldownBase + time.Second)
	if l.allow(client) {
		t.Fatal("each further failure must double the cooldown")
	}
	now = now.Add(authCooldownBase)
	if !l.allow(client) {
		t.Fatal("the doubled cooldown must expire")
	}

	// reset forgets everything, so one failure is free again.
	l.reset(client)
	l.fail(client)
	if !l.allow(client) {
		t.Fatal("a reset record must be back inside the free allowance")
	}
	for range 20 {
		l.fail(client)
	}
	if wait := l.clients[client].until.Sub(now); wait > authCooldownMax {
		t.Fatalf("cooldown %v exceeds the %v cap", wait, authCooldownMax)
	}
	now = now.Add(authFailureWindow + time.Second)
	if !l.allow(client) || !l.allow("198.51.100.1") {
		t.Fatal("the failure window must expire records and not leak to other clients")
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		":8787":           false,
		"0.0.0.0:8787":    false,
		"[::]:8787":       false,
		"10.0.0.5:8787":   false,
		"192.168.0.10:80": false,
		"127.0.0.1:8787":  true,
		"127.0.0.1":       true,
		"localhost:8787":  true,
		"[::1]:8787":      true,
	} {
		if got := isLoopbackAddr(addr); got != want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

// The auth routes are the pre-session edge, so the CORS allowlist must not
// shape them into a cross-site target; the origin decision still varies per
// request and must say so.
func TestCORSAllowlist(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := corsWith(map[string]bool{"http://localhost:5173": true}, ok)

	call := func(method, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/auth/init", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	if rec := call(http.MethodPost, ""); rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("a same-origin request must not receive Access-Control-Allow-Origin")
	}
	unlisted := call(http.MethodPost, "https://evil.example")
	if unlisted.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("an unlisted origin must not receive Access-Control-Allow-Origin")
	}
	if unlisted.Header().Get("Vary") != "Origin" {
		t.Fatal("origin-dependent responses must vary on Origin")
	}
	preflight := call(http.MethodOptions, "https://evil.example")
	if preflight.Code != http.StatusNoContent || preflight.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unlisted preflight: code=%d ACAO=%q", preflight.Code, preflight.Header().Get("Access-Control-Allow-Origin"))
	}
	allowed := call(http.MethodPost, "http://LOCALHOST:5173")
	if got := allowed.Header().Get("Access-Control-Allow-Origin"); got != "http://LOCALHOST:5173" {
		t.Fatalf("an allowed origin must be echoed with its original case, got %q", got)
	}
	if !strings.Contains(allowed.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatal("an allowed origin must be permitted the Authorization header")
	}

	wild := corsWith(map[string]bool{"*": true}, ok)
	r := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	r.Header.Set("Origin", "https://anything.example")
	rec := httptest.NewRecorder()
	wild.ServeHTTP(rec, r)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://anything.example" {
		t.Fatalf("explicit wildcard ACAO = %q, want the request origin", got)
	}
}

func TestCORSAllowedOriginsEnv(t *testing.T) {
	t.Setenv(corsOriginsEnv, "")
	got := corsAllowedOrigins()
	for _, origin := range defaultCORSOrigins {
		if !got[origin] {
			t.Fatalf("default allowlist is missing %s", origin)
		}
	}
	t.Setenv(corsOriginsEnv, " https://UI.example.com , http://10.0.0.2:5173,, ")
	got = corsAllowedOrigins()
	if !got["https://ui.example.com"] || !got["http://10.0.0.2:5173"] || len(got) != 2 {
		t.Fatalf("env allowlist parsed to %v", got)
	}
	if got["http://localhost:5173"] {
		t.Fatal("the env list must replace, not extend, the defaults")
	}
}

func TestClientKeyUsesTCPPeerAndLogsForwardedFor(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	r.RemoteAddr = "198.51.100.7:40000"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	if got := clientKey(r); got != "198.51.100.7" {
		t.Fatalf("limiter key = %q, want the TCP peer, not spoofable X-Forwarded-For", got)
	}
	if id := clientLogID(r); !strings.Contains(id, "198.51.100.7:40000") || !strings.Contains(id, "1.2.3.4") {
		t.Fatalf("log identity should carry both addresses, got %q", id)
	}
	plain := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	plain.RemoteAddr = "198.51.100.8:1234"
	if got := clientLogID(plain); got != plain.RemoteAddr {
		t.Fatalf("log identity without a forwarded header = %q, want %q", got, plain.RemoteAddr)
	}
}

func TestLoadOrCreateJWTKeyEnvAndFileOverride(t *testing.T) {
	raw32 := bytes.Repeat([]byte{0x5a}, 32)

	t.Run("env_std_base64", func(t *testing.T) {
		t.Setenv(jwtKeyEnv, base64.StdEncoding.EncodeToString(raw32))
		t.Setenv(jwtKeyFileEnv, "")
		key, err := loadOrCreateJWTKey(t.TempDir(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(key, raw32) {
			t.Fatalf("decoded key len=%d, want 32 exact bytes", len(key))
		}
	})

	t.Run("env_raw_base64", func(t *testing.T) {
		t.Setenv(jwtKeyEnv, base64.RawStdEncoding.EncodeToString(raw32))
		t.Setenv(jwtKeyFileEnv, "")
		key, err := loadOrCreateJWTKey(t.TempDir(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(key, raw32) {
			t.Fatalf("raw base64 decoded mismatch")
		}
	})

	t.Run("env_hex", func(t *testing.T) {
		t.Setenv(jwtKeyEnv, hex.EncodeToString(raw32))
		t.Setenv(jwtKeyFileEnv, "")
		key, err := loadOrCreateJWTKey(t.TempDir(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(key, raw32) {
			t.Fatalf("hex decoded mismatch")
		}
	})

	t.Run("env_raw_string", func(t *testing.T) {
		secret := "raw-secret-string-that-is-over-32-bytes!"
		t.Setenv(jwtKeyEnv, secret)
		t.Setenv(jwtKeyFileEnv, "")
		key, err := loadOrCreateJWTKey(t.TempDir(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if string(key) != secret {
			t.Fatalf("raw key=%q, want %q", string(key), secret)
		}
	})

	t.Run("env_too_short_errors", func(t *testing.T) {
		t.Setenv(jwtKeyEnv, "too-short")
		t.Setenv(jwtKeyFileEnv, "")
		if _, err := loadOrCreateJWTKey(t.TempDir(), t.TempDir()); err == nil {
			t.Fatal("expected error for short KUDETA_JWT_KEY")
		}
	})

	t.Run("file_override_existing_and_create", func(t *testing.T) {
		keyDir := t.TempDir()
		overridePath := filepath.Join(t.TempDir(), "custom-jwt.key")
		t.Setenv(jwtKeyEnv, "")
		t.Setenv(jwtKeyFileEnv, overridePath)

		created, err := loadOrCreateJWTKey(keyDir, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if len(created) < 32 {
			t.Fatalf("created key len=%d, want >= 32", len(created))
		}
		if _, err := os.Stat(overridePath); err != nil {
			t.Fatalf("override key file not written: %v", err)
		}
		if _, err := os.Stat(filepath.Join(keyDir, jwtKeyFilename)); !os.IsNotExist(err) {
			t.Fatalf("default keyDir/jwt.key should not be created when override is set")
		}

		// Reload returns the exact persisted key from overridePath.
		reloaded, err := loadOrCreateJWTKey(keyDir, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(reloaded, created) {
			t.Fatal("reloaded key from KUDETA_JWT_KEY_FILE did not match")
		}

		// KUDETA_JWT_KEY takes precedence over KUDETA_JWT_KEY_FILE.
		t.Setenv(jwtKeyEnv, hex.EncodeToString(raw32))
		fromEnv, err := loadOrCreateJWTKey(keyDir, t.TempDir())
		if err != nil || !bytes.Equal(fromEnv, raw32) {
			t.Fatalf("env did not override file: err=%v", err)
		}
	})
}

func TestDecodeBodyRejectsOversizedPayload(t *testing.T) {
	oversized := `{"password":"` + strings.Repeat("a", maxJSONBodyBytes+64) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(oversized))
	rec := httptest.NewRecorder()
	var body map[string]string
	err := decodeBody(rec, req, &body)
	var maxErr *http.MaxBytesError
	if !errors.As(err, &maxErr) {
		t.Fatalf("expected *http.MaxBytesError, got %v", err)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(oversized))
	err = decode(req2, &body)
	if !errors.As(err, &maxErr) {
		t.Fatalf("decode() expected *http.MaxBytesError, got %v", err)
	}
}
