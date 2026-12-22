// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
)

const (
	defaultBrowserWorkerSlots   = 2
	defaultBrowserReservedSlots = 2
)

// browserSlotPool enforces separate concurrent browser-MCP slot caps for worker
// intents vs reserved roles (retester, planner, main, operator chat) so parallel
// workers can never starve the independent retester or interactive console.
type browserSlotPool struct {
	mu          sync.Mutex
	workerSem   chan struct{}
	reservedSem chan struct{}
	workerCap   int
	reservedCap int
	explicit    bool
}

var defaultBrowserSlots = &browserSlotPool{}

func envPositiveInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return fallback
}

func (p *browserSlotPool) ensureLocked() {
	if p.explicit && p.workerSem != nil && p.reservedSem != nil {
		return
	}
	wCap := envPositiveInt("KUDETA_BROWSER_MAX_WORKER_SLOTS", defaultBrowserWorkerSlots)
	rCap := envPositiveInt("KUDETA_BROWSER_MAX_RESERVED_SLOTS", defaultBrowserReservedSlots)
	if p.workerSem == nil || p.workerCap != wCap {
		p.workerSem = make(chan struct{}, wCap)
		p.workerCap = wCap
	}
	if p.reservedSem == nil || p.reservedCap != rCap {
		p.reservedSem = make(chan struct{}, rCap)
		p.reservedCap = rCap
	}
}

// ConfigureBrowserSlotCaps overrides worker and reserved browser-MCP slot caps
// (primarily for deterministic tests and runtime tuning).
func ConfigureBrowserSlotCaps(workerCap, reservedCap int) {
	if workerCap <= 0 {
		workerCap = defaultBrowserWorkerSlots
	}
	if reservedCap <= 0 {
		reservedCap = defaultBrowserReservedSlots
	}
	defaultBrowserSlots.mu.Lock()
	defaultBrowserSlots.explicit = true
	defaultBrowserSlots.workerCap = workerCap
	defaultBrowserSlots.workerSem = make(chan struct{}, workerCap)
	defaultBrowserSlots.reservedCap = reservedCap
	defaultBrowserSlots.reservedSem = make(chan struct{}, reservedCap)
	defaultBrowserSlots.mu.Unlock()
}

func browserRoleBucket(agentKey string) string {
	switch strings.ToLower(strings.TrimSpace(agentKey)) {
	case "worker", "pentest":
		return "worker"
	default:
		return "reserved"
	}
}

func acquireBrowserSlot(ctx context.Context, agentKey string) (func(), error) {
	defaultBrowserSlots.mu.Lock()
	defaultBrowserSlots.ensureLocked()
	var sem chan struct{}
	if browserRoleBucket(agentKey) == "worker" {
		sem = defaultBrowserSlots.workerSem
	} else {
		sem = defaultBrowserSlots.reservedSem
	}
	defaultBrowserSlots.mu.Unlock()

	select {
	case sem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-sem })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// BrowserSlotStats returns a point-in-time snapshot of worker and reserved
// browser-MCP slot utilization for operational metrics.
func BrowserSlotStats() (workerInUse, workerCap, reservedInUse, reservedCap int) {
	defaultBrowserSlots.mu.Lock()
	defaultBrowserSlots.ensureLocked()
	workerInUse = len(defaultBrowserSlots.workerSem)
	workerCap = defaultBrowserSlots.workerCap
	reservedInUse = len(defaultBrowserSlots.reservedSem)
	reservedCap = defaultBrowserSlots.reservedCap
	defaultBrowserSlots.mu.Unlock()
	return workerInUse, workerCap, reservedInUse, reservedCap
}
