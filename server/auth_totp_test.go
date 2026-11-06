// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

const testAdminPassword = "correct horse battery"

// totpRig is an auth rig with the TOTP routes registered, an initialized admin
// password and a logged-in token. It returns a code minted from the current seed.
func totpRig(t *testing.T) (*authTestRig, string, func() string) {
	t.Helper()
	rig := newAuthTestRig(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/auth/status", rig.s.authStatus)
	mux.HandleFunc("POST /api/auth/init", rig.s.authInit)
	mux.HandleFunc("POST /api/auth/login", rig.s.authLogin)
	mux.HandleFunc("GET /api/auth/totp/status", rig.s.totpStatus)
	mux.HandleFunc("POST /api/auth/totp/setup", rig.s.totpSetup)
	mux.HandleFunc("POST /api/auth/totp/enable", rig.s.totpEnable)
	mux.HandleFunc("POST /api/auth/totp/disable", rig.s.totpDisable)
	rig.h = rig.s.requireAuth(mux)

	t.Cleanup(func() {
		for _, k := range []string{settingTOTPEnabled, settingTOTPSecret, settingTOTPRecovery} {
			_, _ = rig.s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, k)
		}
	})

	// Initialise the password with the bootstrap token, then log in.
	rig.s.bootstrapAuth()
	if code, body := rig.do("POST", "/api/auth/init", "", map[string]any{
		"password": testAdminPassword, "setup_token": rig.s.currentSetupToken(),
	}); code != 200 {
		t.Fatalf("init: %d %v", code, body)
	}
	code, body := rig.do("POST", "/api/auth/login", "", map[string]any{
		"username": "KUDETA", "password": testAdminPassword,
	})
	tok, _ := body["token"].(string)
	if code != 200 || tok == "" {
		t.Fatalf("login: %d %v", code, body)
	}

	mint := func() string {
		secret, ok, _ := rig.s.m.pg.GetSetting(settingTOTPSecret)
		if !ok {
			return ""
		}
		c, err := totp.GenerateCode(secret, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	return rig, tok, mint
}

func loginBody(code string) map[string]any {
	b := map[string]any{"username": "KUDETA", "password": testAdminPassword}
	if code != "" {
		b["totp"] = code
	}
	return b
}

func TestTOTP_EnrollmentAndLogin(t *testing.T) {
	rig, tok, mint := totpRig(t)

	if c, body := rig.do("POST", "/api/auth/login", "", loginBody("")); c != 200 {
		t.Fatalf("pre-enrolment login: %d %v", c, body)
	}
	if c, body := rig.do("POST", "/api/auth/totp/setup", tok, nil); c != 200 {
		t.Fatalf("setup: %d %v", c, body)
	}
	if c, body := rig.do("POST", "/api/auth/totp/enable", tok, map[string]any{"code": "000000"}); c != 400 {
		t.Fatalf("enable with a wrong code: %d %v", c, body)
	}
	if c, body := rig.do("POST", "/api/auth/totp/enable", tok, map[string]any{"code": mint()}); c != 200 {
		t.Fatalf("enable: %d %v", c, body)
	}

	c, body := rig.do("POST", "/api/auth/login", "", loginBody(""))
	if c != 401 || body["totp_required"] != true {
		t.Fatalf("login without a code: %d %v", c, body)
	}
	if c, _ := rig.do("POST", "/api/auth/login", "", loginBody("123456")); c != 401 {
		t.Fatalf("login with a wrong code: %d", c)
	}
	if c, body := rig.do("POST", "/api/auth/login", "", loginBody(mint())); c != 200 {
		t.Fatalf("login with a valid code: %d %v", c, body)
	}
}

func TestTOTP_RecoveryCodeIsSingleUse(t *testing.T) {
	rig, tok, mint := totpRig(t)
	if c, _ := rig.do("POST", "/api/auth/totp/setup", tok, nil); c != 200 {
		t.Fatal("setup")
	}
	code, body := rig.do("POST", "/api/auth/totp/enable", tok, map[string]any{"code": mint()})
	if code != 200 {
		t.Fatalf("enable: %d %v", code, body)
	}
	codes, _ := body["recovery_codes"].([]any)
	if len(codes) != 8 {
		t.Fatalf("want 8 recovery codes, got %v", body)
	}
	recovery := codes[0].(string)
	// Make the live secret unusable so only the recovery code can pass.
	_ = rig.s.m.pg.SetSetting(settingTOTPSecret, "JBSWY3DPEHPK3PXP")

	if c, body := rig.do("POST", "/api/auth/login", "", loginBody(recovery)); c != 200 {
		t.Fatalf("recovery login: %d %v", c, body)
	}
	if c, _ := rig.do("POST", "/api/auth/login", "", loginBody(recovery)); c != 401 {
		t.Fatal("a recovery code must not work twice")
	}
}

func TestTOTP_DisableNeedsPassword(t *testing.T) {
	rig, tok, _ := totpRig(t)
	if c, _ := rig.do("POST", "/api/auth/totp/disable", tok, map[string]any{"password": "wrong"}); c != 401 {
		t.Fatalf("disable with a wrong password: %d", c)
	}
	if c, body := rig.do("POST", "/api/auth/totp/disable", tok, map[string]any{"password": testAdminPassword}); c != 200 {
		t.Fatalf("disable: %d %v", c, body)
	}
	if c, body := rig.do("POST", "/api/auth/login", "", loginBody("")); c != 200 {
		t.Fatalf("login after disable: %d %v", c, body)
	}
}

func TestSessionBoundToUserAgent(t *testing.T) {
	rig, tok, _ := totpRig(t)
	_ = tok
	// Issued for the rig's UA; a token replayed from another UA is rejected.
	bound, err := signJWT(rig.s.signingKey(rig.s.passHash), "Mozilla/5.0 A")
	if err != nil {
		t.Fatal(err)
	}
	if !rig.s.verifyToken(bound, "Mozilla/5.0 A") {
		t.Fatal("same UA must verify")
	}
	if rig.s.verifyToken(bound, "curl/8") {
		t.Fatal("a different UA must be rejected")
	}
	if !rig.s.verifyToken(strings.TrimSpace(bound), "Mozilla/5.0 A") {
		t.Fatal("unchanged UA must verify after trimming")
	}
}
