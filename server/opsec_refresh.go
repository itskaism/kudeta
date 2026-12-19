// SPDX-License-Identifier: AGPL-3.0-or-later
// Background refresh of the free proxy pool.

package server

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// settingOpsecPoolRefreshHours is the refresh period in hours; 0 disables.
	settingOpsecPoolRefreshHours = "opsec_pool_refresh_hours"
	opsecRefreshDefaultHours     = 6
)

// The first refresh waits out startup traffic; both values are swapped by tests.
var (
	opsecRefreshFirstDelay = 90 * time.Second
	opsecHour              = time.Hour
)

// opsecRefreshEnv builds the child environment. opsec-pool-refresh runs on the
// control plane outside any task executor session, so when neither
// KUDETA_EGRESS_SOCKET nor KUDETA_EXECUTOR_OFFLINE is set it adds
// KUDETA_EXECUTOR_OFFLINE=1 so opsec-bash does not fail on a missing task
// egress socket.
func opsecRefreshEnv(base []string, dir, path string) []string {
	env := append(append([]string{}, base...), "OPSEC_HOME="+dir, "OPSEC_PROXY_FILE="+path)
	value := func(key string) string {
		prefix := key + "="
		for _, entry := range base {
			if strings.HasPrefix(entry, prefix) {
				return strings.TrimPrefix(entry, prefix)
			}
		}
		return ""
	}
	if strings.TrimSpace(value("KUDETA_EGRESS_SOCKET")) == "" && strings.TrimSpace(value("KUDETA_EXECUTOR_OFFLINE")) == "" {
		env = append(env, "KUDETA_EXECUTOR_OFFLINE=1")
	}
	return env
}

// opsecRefreshInterval returns the configured period, the default when unset or
// malformed, or 0 when the refresh is disabled.
func (s *Server) opsecRefreshInterval() time.Duration {
	v, ok, _ := s.m.pg.GetSetting(settingOpsecPoolRefreshHours)
	if !ok || strings.TrimSpace(v) == "" {
		return opsecRefreshDefaultHours * opsecHour
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return opsecRefreshDefaultHours * opsecHour
	}
	if n == 0 {
		return 0
	}
	return time.Duration(n) * opsecHour
}

// startOpsecRefresh starts the periodic free-pool refresh. It stays idle when
// opsec is off, the refresh binary is absent or the interval is 0.
func (s *Server) startOpsecRefresh() {
	if !s.m.OpsecEnabled() {
		return
	}
	if _, err := exec.LookPath("opsec-pool-refresh"); err != nil {
		return
	}
	if s.opsecRefreshInterval() == 0 {
		return
	}
	s.opsecRefreshExec = func(ctx context.Context, dir, path string) error {
		cmd := exec.CommandContext(ctx, "opsec-pool-refresh")
		cmd.Env = opsecRefreshEnv(os.Environ(), dir, path)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	go s.opsecRefreshLoop()
}

// opsecRefreshLoop runs after the startup grace period and then on the
// configured period. The guards are re-checked each round so disabling opsec or
// losing the binary stops it without a restart.
func (s *Server) opsecRefreshLoop() {
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	t := time.NewTimer(opsecRefreshFirstDelay)
	select {
	case <-ctx.Done():
		t.Stop()
		return
	case <-t.C:
	}
	for {
		if !s.m.OpsecEnabled() {
			return
		}
		if _, err := exec.LookPath("opsec-pool-refresh"); err != nil {
			return
		}
		interval := s.opsecRefreshInterval()
		if interval == 0 {
			return
		}
		s.runOpsecRefresh()
		ticker := time.NewTicker(interval)
		select {
		case <-ctx.Done():
			ticker.Stop()
			return
		case <-ticker.C:
			ticker.Stop()
		}
	}
}

// runOpsecRefresh runs one refresh, stores the resulting pool and re-applies it.
// Overlapping runs are dropped: the pool is global, so one refresh is enough.
func (s *Server) runOpsecRefresh() {
	if !s.refreshMu.TryLock() {
		return
	}
	defer s.refreshMu.Unlock()
	run := s.opsecRefreshExec
	if run == nil {
		return
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	dir := filepath.Join(s.m.dir, ".opsec")
	path := filepath.Join(dir, "proxies.txt")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[opsec] pool refresh dir: %v", err)
		return
	}
	if err := run(ctx, dir, path); err != nil {
		log.Printf("[opsec] pool refresh failed: %v", err)
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		log.Printf("[opsec] pool refresh read: %v", err)
		return
	}
	pool := strings.TrimSpace(string(b))
	if err := s.m.pg.SetSetting(settingOpsecProxyPool, pool); err != nil {
		log.Printf("[opsec] pool refresh store: %v", err)
		return
	}
	s.applyOpsecPool()
	n := 0
	for _, line := range strings.Split(pool, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	log.Printf("[opsec] pool refresh: %d proxies", n)
}
