// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlannerRoundDurationDefaultAndOverrides(t *testing.T) {
	p := NewPlanner(nil, "m", t.TempDir(), nil, 0, 10)
	if got := p.roundDuration(); got != defaultPlannerRoundDuration {
		t.Fatalf("default roundDuration = %v, want %v", got, defaultPlannerRoundDuration)
	}
	t.Setenv("KUDETA_PLANNER_ROUND_SECONDS", "120")
	if got := p.roundDuration(); got != 2*time.Minute {
		t.Fatalf("env roundDuration = %v, want 2m", got)
	}
	p.SetRoundDuration(45 * time.Second)
	if got := p.roundDuration(); got != 45*time.Second {
		t.Fatalf("explicit roundDuration = %v, want 45s", got)
	}
}

func TestRateLimiterMaxConcurrencyBoundsInFlight(t *testing.T) {
	lim := NewRateLimiterWithConcurrency(0, 0, 2)
	if lim == nil {
		t.Fatal("expected non-nil limiter when maxConcurrency=2")
	}
	var current, peak atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := lim.Acquire(context.Background())
			if err != nil {
				t.Errorf("Acquire failed: %v", err)
				return
			}
			defer release()
			n := current.Add(1)
			for {
				old := peak.Load()
				if n <= old || peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			current.Add(-1)
		}()
	}
	wg.Wait()
	if got := peak.Load(); got > 2 {
		t.Fatalf("peak concurrent calls = %d, want <= 2", got)
	}

	// Verify canceled context does not deadlock when slots are full.
	r1, err := lim.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	r2, err := lim.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer r2()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := lim.Acquire(ctx); err == nil {
		t.Fatal("expected context error while concurrency slots are full")
	}
}

func TestBrowserRoleSlotsIsolateWorkersFromReservedRoles(t *testing.T) {
	ConfigureBrowserSlotCaps(1, 1)
	t.Cleanup(func() { ConfigureBrowserSlotCaps(defaultBrowserWorkerSlots, defaultBrowserReservedSlots) })

	// Exhaust the worker slot.
	wRel, err := acquireBrowserSlot(context.Background(), "worker")
	if err != nil {
		t.Fatalf("acquire worker slot: %v", err)
	}
	defer wRel()

	// A second worker must block until timeout.
	wCtx, wCancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer wCancel()
	if _, err := acquireBrowserSlot(wCtx, "worker"); err == nil {
		t.Fatal("second worker should block when worker cap=1")
	}

	// Meanwhile the reserved retester role still acquires immediately.
	rRel, err := acquireBrowserSlot(context.Background(), "retester")
	if err != nil {
		t.Fatalf("reserved retester role was starved by worker slot: %v", err)
	}
	rRel()
}

func TestCollectRecentRunFilesAndRedactTools(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ".hidden"), []byte("ignore"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "scan.txt"), []byte("ok"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "cmd-output"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "cmd-output", "out1.log"), []byte("log"), 0o600)

	files := collectRecentRunFiles(dir, 10)
	if len(files) != 2 {
		t.Fatalf("files = %v, want 2 non-hidden entries", files)
	}
	for _, f := range files {
		if strings.HasPrefix(f, ".") {
			t.Fatalf("hidden file leaked: %s", f)
		}
	}

	redacted := redactRecentTools([]string{
		"Bash: curl -H 'Authorization: Bearer sk-ant-secret123' https://example.com",
		"Read: notes.txt",
	}, 5)
	if len(redacted) != 2 {
		t.Fatalf("redacted len = %d, want 2", len(redacted))
	}
	if strings.Contains(redacted[0], "sk-ant-secret123") {
		t.Fatalf("secret leaked in redacted tool summary: %q", redacted[0])
	}
	// Ensure JSON payload fields stay well-formed.
	b, _ := json.Marshal(redacted)
	if !json.Valid(b) {
		t.Fatalf("invalid json: %s", string(b))
	}
}
