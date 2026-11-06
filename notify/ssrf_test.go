// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The delivery address is admin-controlled, but an XSS'd admin session or a
// second JWT holder can point a channel at the host itself. The dial guard is
// the enforcement point (it also covers DNS rebinding), so loopback and the
// cloud metadata endpoint stay closed unless the operator opts in.
//
// Most tests in this package use fake receivers on 127.0.0.1, so TestMain
// turns the opt-in on globally; every guard test below clears it itself to
// assert the default.
func TestMain(m *testing.M) {
	_ = os.Setenv(AllowLocalTargetsEnv, "1")

	// The email channel verifies TLS peers against the system pool; trust the
	// throwaway certificate here, before any pool is loaded.
	certPEM, keyPEM, err := generateTestCert()
	dir := ""
	if err == nil {
		testCertPEM, testKeyPEM = certPEM, keyPEM
		if dir, err = os.MkdirTemp("", "notify-tls"); err == nil {
			path := dir + "/ca.pem"
			_ = os.WriteFile(path, certPEM, 0o600)
			_ = os.Setenv("SSL_CERT_FILE", path)
		}
	}

	code := m.Run()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

func TestIsBlockedDialIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.9.9.9", "::1",
		"169.254.169.254", // the metadata endpoint, the main reason this exists
		"169.254.1.1", "fe80::1",
		"0.0.0.0", "::",
		"224.0.0.1", "ff02::1",
		"::ffff:127.0.0.1", // IPv4-mapped form must be normalized first
	}
	for _, raw := range blocked {
		if !isBlockedDialIP(net.ParseIP(raw)) {
			t.Errorf("%s should be blocked", raw)
		}
	}
	if !isBlockedDialIP(nil) {
		t.Error("nil IP should be blocked")
	}
	// RFC1918 is deliberately allowed: intranet relays are normal.
	for _, raw := range []string{"10.0.0.5", "172.16.3.4", "192.168.1.10", "8.8.8.8", "2606:4700::1111"} {
		if isBlockedDialIP(net.ParseIP(raw)) {
			t.Errorf("%s should pass", raw)
		}
	}
}

func TestBlockInternalDial(t *testing.T) {
	t.Run("opt-in passes everything", func(t *testing.T) {
		t.Setenv(AllowLocalTargetsEnv, "1")
		for _, addr := range []string{"127.0.0.1:25", "169.254.169.254:80", "[::1]:443"} {
			if err := blockInternalDial("tcp", addr, nil); err != nil {
				t.Errorf("%s rejected under opt-in: %v", addr, err)
			}
		}
	})
	t.Run("default blocks loopback and link-local", func(t *testing.T) {
		t.Setenv(AllowLocalTargetsEnv, "")
		for _, addr := range []string{"127.0.0.1:25", "169.254.169.254:80", "[::1]:443"} {
			err := blockInternalDial("tcp", addr, nil)
			if err == nil {
				t.Errorf("%s accepted", addr)
				continue
			}
			if !strings.Contains(err.Error(), AllowLocalTargetsEnv) {
				t.Errorf("%s: message should name the opt-in: %v", addr, err)
			}
		}
	})
	t.Run("default passes public and private", func(t *testing.T) {
		t.Setenv(AllowLocalTargetsEnv, "")
		for _, addr := range []string{"8.8.8.8:443", "10.1.2.3:25", "192.168.0.9:8080"} {
			if err := blockInternalDial("tcp", addr, nil); err != nil {
				t.Errorf("%s rejected: %v", addr, err)
			}
		}
	})
	t.Run("unparseable host", func(t *testing.T) {
		t.Setenv(AllowLocalTargetsEnv, "")
		err := blockInternalDial("tcp", "not-an-ip:80", nil)
		if err == nil {
			t.Fatal("hostname accepted at the dial stage")
		}
		if !strings.Contains(err.Error(), "could not parse the target address") {
			t.Errorf("message = %v", err)
		}
	})
	t.Run("missing port surfaces the split error", func(t *testing.T) {
		t.Setenv(AllowLocalTargetsEnv, "")
		if err := blockInternalDial("tcp", "127.0.0.1", nil); err == nil {
			t.Fatal("address without a port accepted")
		}
	})
}

func TestHTTPDialGuardDefault(t *testing.T) {
	var hit bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit = true
		_, _ = io.WriteString(w, `{"errcode":0}`)
	}))
	defer srv.Close()

	t.Setenv(AllowLocalTargetsEnv, "")
	_, err := (dingTalkChannel{}).Send(context.Background(),
		map[string]any{"webhook": srv.URL + "/robot/send"}, Message{Items: []Item{{Severity: "high"}}})
	if err == nil {
		t.Fatal("loopback delivery accepted by default")
	}
	if hit {
		t.Error("the local server was contacted")
	}
	if !strings.Contains(err.Error(), AllowLocalTargetsEnv) {
		t.Errorf("message should name the opt-in: %v", err)
	}
}

func TestHTTPDialGuardOptIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	defer srv.Close()

	t.Setenv(AllowLocalTargetsEnv, "1")
	if _, err := (dingTalkChannel{}).Send(context.Background(),
		map[string]any{"webhook": srv.URL + "/robot/send"}, Message{Items: []Item{{Severity: "high"}}}); err != nil {
		t.Fatalf("opted-in delivery failed: %v", err)
	}
}

// SMTP dials outside the HTTP transport; it must share the guard or it is the
// one hole left open.
func TestSMTPDialGuardDefault(t *testing.T) {
	f := newFakeSMTP(t)
	t.Setenv(AllowLocalTargetsEnv, "")
	_, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg())
	if err == nil {
		t.Fatal("loopback SMTP accepted by default")
	}
	if f.saw("EHLO") || f.saw("HELO") {
		t.Error("the SMTP session was opened")
	}
	if !strings.Contains(err.Error(), AllowLocalTargetsEnv) {
		t.Errorf("message should name the opt-in: %v", err)
	}
}

func TestSMTPDialGuardOptIn(t *testing.T) {
	f := newFakeSMTP(t)
	t.Setenv(AllowLocalTargetsEnv, "1")
	if _, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg()); err != nil {
		t.Fatalf("opted-in SMTP delivery failed: %v", err)
	}
	if !f.saw("EHLO") {
		t.Error("no EHLO seen; no session was established")
	}
}
