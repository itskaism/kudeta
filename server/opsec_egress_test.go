// SPDX-License-Identifier: AGPL-3.0-or-later
// Egress chain generation, strict tool wrappers and pool refresh scheduling.

package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// preservePath restores the process PATH after a test mutates it.
func preservePath(t *testing.T) {
	t.Helper()
	old := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", old) })
}

// fakeTool writes an executable that echoes its arguments.
func fakeTool(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nprintf 'fake:%s\\n' \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// clearRefreshSetting drops the refresh period after a test so shared-database
// runs cannot leak it into the next case.
func clearRefreshSetting(t *testing.T, s *Server) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, settingOpsecPoolRefreshHours)
	})
}

func TestProxyChainsConfig(t *testing.T) {
	cases := []struct {
		name    string
		pool    string
		want    []string
		absent  []string
		entries int
		chain   int
	}{
		{
			name:    "two hop",
			pool:    "socks5://127.0.0.1:1080\nhttp://127.0.0.1:3128\n",
			want:    []string{"random_chain", "chain_len = 2", "proxy_dns", "socks5 127.0.0.1 1080", "http 127.0.0.1 3128"},
			entries: 2,
			chain:   2,
		},
		{
			name:    "default one hop",
			pool:    "socks5://127.0.0.1:1080\nhttp://127.0.0.1:3128\n",
			want:    []string{"random_chain", "chain_len = 1", "proxy_dns"},
			absent:  []string{"chain_len = 2"},
			entries: 2,
			chain:   1,
		},
		{
			name:    "capped to pool size",
			pool:    "socks5://127.0.0.1:1080\n",
			want:    []string{"chain_len = 1"},
			absent:  []string{"chain_len = 5"},
			entries: 1,
			chain:   5,
		},
		{
			name:    "empty",
			pool:    " \n# just a comment\n",
			entries: 0,
		},
		{
			name:    "comments and duplicates",
			pool:    "# pool\nhttp://127.0.0.1:8080\nhttp://127.0.0.1:8080\nhttps://127.0.0.1:8443\n",
			want:    []string{"chain_len = 2", "http 127.0.0.1 8080", "http 127.0.0.1 8443"},
			entries: 2,
			chain:   2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := parseProxyPool(tc.pool)
			if len(entries) != tc.entries {
				t.Fatalf("entries = %d, want %d (%v)", len(entries), tc.entries, entries)
			}
			cfg := proxyChainsConfig(entries, tc.chain)
			for _, want := range tc.want {
				if !strings.Contains(cfg, want) {
					t.Errorf("config missing %q:\n%s", want, cfg)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(cfg, absent) {
					t.Errorf("config has %q:\n%s", absent, cfg)
				}
			}
			if tc.entries == 0 && cfg != "" {
				t.Errorf("empty pool rendered a config: %q", cfg)
			}
		})
	}
}

func TestApplyProxyChains_WritesEveryMember(t *testing.T) {
	preservePath(t)
	s := &Server{}
	dir := t.TempDir()
	s.applyProxyChains(dir, "socks5://127.0.0.1:1080\nhttp://127.0.0.1:3128\n")
	cfg, err := os.ReadFile(filepath.Join(dir, "proxychains.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"random_chain", "chain_len = 1", "proxy_dns", "socks5 127.0.0.1 1080", "http 127.0.0.1 3128"} {
		if !strings.Contains(string(cfg), want) {
			t.Fatalf("config missing %q:\n%s", want, cfg)
		}
	}

	s.applyProxyChains(dir, "")
	if _, err := os.Stat(filepath.Join(dir, "proxychains.conf")); !os.IsNotExist(err) {
		t.Fatalf("config survived an empty pool: %v", err)
	}
}

func TestToolWrapper_StrictRefusesWithoutPool(t *testing.T) {
	preservePath(t)
	t.Setenv("OPSEC_STRICT", "1")
	realDir := t.TempDir()
	fakeTool(t, realDir, "nmap")
	_ = os.Setenv("PATH", realDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	(&Server{}).applyProxyChains(dir, "")
	wrapper := filepath.Join(dir, "bin", "nmap")
	cmd := exec.Command("sh", "-c", wrapper+" -p 80 example.test")
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("strict wrapper exit = %v, want 7 (output %q)", err, out)
	}
	for _, want := range []string{"strict egress", "nmap"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("message missing %q: %q", want, out)
		}
	}

	cmd = exec.Command("sh", "-c", wrapper+" -p 80 example.test")
	cmd.Env = append(os.Environ(), "OPSEC_STRICT=0", "PATH="+realDir+":/usr/bin:/bin")
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("non-strict wrapper: %v (%q)", err, out)
	}
	if !strings.Contains(string(out), "fake:-p 80 example.test") {
		t.Fatalf("wrapper did not exec the real tool: %q", out)
	}
}

func TestToolWrapper_PoolPresentStaysChained(t *testing.T) {
	preservePath(t)
	realDir := t.TempDir()
	fakeTool(t, realDir, "nmap")
	_ = os.Setenv("PATH", realDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	(&Server{}).applyProxyChains(dir, "socks5://127.0.0.1:1080\n")
	wrapper := filepath.Join(dir, "bin", "nmap")
	cmd := exec.Command("sh", "-c", wrapper+" -p 80 example.test")
	cmd.Env = os.Environ()
	out, _ := cmd.CombinedOutput()
	if _, err := exec.LookPath("proxychains4"); err != nil {
		// No proxychains: strict still holds rather than falling back to direct.
		if !strings.Contains(string(out), "strict egress") {
			t.Fatalf("wrapper without proxychains did not refuse: %q", out)
		}
		return
	}
	if !strings.Contains(string(out), "fake:-p 80 example.test") {
		t.Fatalf("wrapper did not run the tool through proxychains: %q", out)
	}
}

func TestOpsecRefresh_StoresTrimmedPool(t *testing.T) {
	preservePath(t)
	s := opsecRig(t)
	clearRefreshSetting(t, s)
	s.opsecRefreshExec = func(_ context.Context, _, path string) error {
		return os.WriteFile(path, []byte("\n socks5://127.0.0.1:1080 \nhttp://127.0.0.1:3128\n\n"), 0o600)
	}
	s.runOpsecRefresh()
	if got, want := s.opsecPool(), "socks5://127.0.0.1:1080 \nhttp://127.0.0.1:3128"; got != want {
		t.Fatalf("stored pool = %q, want %q", got, want)
	}
	data, err := os.ReadFile(filepath.Join(s.m.dir, ".opsec", "proxies.txt"))
	if err != nil || !strings.Contains(string(data), "http://127.0.0.1:3128") {
		t.Fatalf("pool file = %q (%v)", data, err)
	}
}

func TestOpsecRefresh_DedupesConcurrentRuns(t *testing.T) {
	preservePath(t)
	s := opsecRig(t)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	s.opsecRefreshExec = func(_ context.Context, _, path string) error {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return os.WriteFile(path, []byte("http://127.0.0.1:3128\n"), 0o600)
	}
	done := make(chan struct{})
	go func() {
		s.runOpsecRefresh()
		close(done)
	}()
	<-started
	s.runOpsecRefresh() // must return while the first run holds the lock
	select {
	case <-done:
		t.Fatal("second refresh was not dropped")
	default:
	}
	close(release)
	<-done
	if calls.Load() != 1 {
		t.Fatalf("runner called %d times, want 1", calls.Load())
	}
}

func TestOpsecRefresh_LoopSchedulesAndStops(t *testing.T) {
	preservePath(t)
	s := opsecRig(t)
	clearRefreshSetting(t, s)
	fakeBin := t.TempDir()
	fakeTool(t, fakeBin, "opsec-pool-refresh")
	_ = os.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := s.m.pg.SetSetting(settingOpsecPoolRefreshHours, "1"); err != nil {
		t.Fatal(err)
	}
	oldDelay, oldHour := opsecRefreshFirstDelay, opsecHour
	opsecRefreshFirstDelay, opsecHour = 5*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { opsecRefreshFirstDelay, opsecHour = oldDelay, oldHour })

	var calls atomic.Int32
	s.opsecRefreshExec = func(_ context.Context, _, path string) error {
		calls.Add(1)
		return os.WriteFile(path, []byte("http://127.0.0.1:3128\n"), 0o600)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx = ctx
	done := make(chan struct{})
	go func() {
		s.opsecRefreshLoop()
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh loop did not stop")
	}
	if calls.Load() < 2 {
		t.Fatalf("refresh ran %d times, want at least 2", calls.Load())
	}
	if s.opsecPool() == "" {
		t.Fatal("refresh did not store the pool")
	}
}

func TestOpsecRefresh_ZeroDisables(t *testing.T) {
	preservePath(t)
	s := opsecRig(t)
	clearRefreshSetting(t, s)
	fakeBin := t.TempDir()
	fakeTool(t, fakeBin, "opsec-pool-refresh")
	_ = os.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := s.m.pg.SetSetting(settingOpsecPoolRefreshHours, "0"); err != nil {
		t.Fatal(err)
	}
	oldDelay := opsecRefreshFirstDelay
	opsecRefreshFirstDelay = time.Millisecond
	t.Cleanup(func() { opsecRefreshFirstDelay = oldDelay })

	var calls atomic.Int32
	s.opsecRefreshExec = func(_ context.Context, _, _ string) error {
		calls.Add(1)
		return nil
	}
	s.ctx = context.Background()
	s.opsecRefreshLoop()
	if calls.Load() != 0 {
		t.Fatalf("disabled refresh ran %d times", calls.Load())
	}
}

func TestToolWrapperNeverReplaysCommittedCommand(t *testing.T) {
	preservePath(t)
	realDir := t.TempDir()
	writes := filepath.Join(t.TempDir(), "writes")
	program := "#!/bin/sh\nprintf 'committed\\n' >> " + shquote(writes) + "\nexit \"${TOOL_RC:-0}\"\n"
	if err := os.WriteFile(filepath.Join(realDir, "nmap"), []byte(program), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "proxychains4"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", realDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OPSEC_TRIES", "3")
	dir := t.TempDir()
	(&Server{}).applyProxyChains(dir, "socks5://127.0.0.1:1080\n")
	for _, status := range []string{"0", "42"} {
		cmd := exec.Command("sh", filepath.Join(dir, "bin", "nmap"), "-p", "80", "lab.test")
		cmd.Env = append(os.Environ(), "TOOL_RC="+status)
		out, err := cmd.CombinedOutput()
		if status == "0" && err != nil {
			t.Fatalf("normal control failed: %v %q", err, out)
		}
		if status == "42" {
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 42 {
				t.Fatalf("committed failure status lost: %v %q", err, out)
			}
		}
	}
	data, err := os.ReadFile(writes)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), "committed\n"); count != 2 {
		t.Fatalf("two invocations produced %d committed writes", count)
	}
}
