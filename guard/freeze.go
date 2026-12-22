// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"strings"
	"sync"
	"time"
)

// FreezeState captures the process-wide emergency stop state.
type FreezeState struct {
	Active    bool      `json:"active"`
	Reason    string    `json:"reason,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

var (
	globalFreezeMu    sync.RWMutex
	globalFreezeState FreezeState
)

// SetGlobalToolFreeze activates or clears the process-wide emergency tool
// freeze. While active, Guard.preToolUse denies every tool call fail-closed.
func SetGlobalToolFreeze(active bool, reason, actor string) FreezeState {
	globalFreezeMu.Lock()
	defer globalFreezeMu.Unlock()
	if !active {
		globalFreezeState = FreezeState{
			Active:    false,
			Reason:    strings.TrimSpace(reason),
			UpdatedBy: strings.TrimSpace(actor),
			UpdatedAt: time.Now().UTC(),
		}
		return globalFreezeState
	}
	r := strings.TrimSpace(reason)
	if r == "" {
		r = "emergency stop activated by operator"
	}
	globalFreezeState = FreezeState{
		Active:    true,
		Reason:    r,
		UpdatedBy: strings.TrimSpace(actor),
		UpdatedAt: time.Now().UTC(),
	}
	return globalFreezeState
}

// GlobalToolFreeze returns a snapshot of the emergency stop freeze state.
func GlobalToolFreeze() FreezeState {
	globalFreezeMu.RLock()
	defer globalFreezeMu.RUnlock()
	return globalFreezeState
}
