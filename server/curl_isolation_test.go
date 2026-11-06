// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCurlCookieJarDoesNotCrossEngagement(t *testing.T) {
	if _, err := os.Stat("/usr/bin/curl"); err != nil {
		t.Skip("system curl unavailable")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "lab-user-a", Path: "/"})
		}
		if c, err := r.Cookie("session"); err == nil {
			fmt.Fprint(w, c.Value)
		} else {
			fmt.Fprint(w, "anonymous")
		}
	}))
	defer target.Close()
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	script, err := filepath.Abs("../deploy/opsec/opsec-curl")
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(task, path string) string {
		t.Helper()
		dir := filepath.Join(root, "tasks", task, "i1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/bash", script, "-sS", "--max-time", "3", target.URL+path)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "OPSEC_HOME="+shared, "OPSEC_STRICT=1", "OPSEC_PAUSE_PCT=0", "OPSEC_JITTER_MS=0", "OPSEC_PROXY_FILE=", "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("curl control failed: %v %s", err, out)
		}
		return string(out)
	}
	if got := invoke("1", "/login"); got != "anonymous" {
		t.Fatalf("login control=%q", got)
	}
	if got := invoke("1", "/check"); got != "lab-user-a" {
		t.Fatalf("same-task session missing: %q", got)
	}
	if got := invoke("2", "/check"); got != "anonymous" {
		t.Fatalf("another task received the first task cookie: %q", got)
	}
}

func TestCurlStrictModeRejectsPublicIPBeforeNetwork(t *testing.T) {
	script, err := filepath.Abs("../deploy/opsec/opsec-curl")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"http://203.0.113.7/", "http://[2001:db8::1]/", "http://lab.invalid/"} {
		t.Run(target, func(t *testing.T) {
			cmd := exec.Command("/bin/bash", script, "-sS", "--max-time", "0.2", target)
			cmd.Env = append(os.Environ(), "OPSEC_HOME="+t.TempDir(), "OPSEC_STRICT=1", "OPSEC_PROXY_FILE=", "OPSEC_PAUSE_PCT=0", "OPSEC_JITTER_MS=0")
			out, err := cmd.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 7 || !strings.Contains(string(out), "strict egress, no proxy pool configured") {
				t.Fatalf("not rejected by the strict gate: %v %q", err, out)
			}
		})
	}
}
