// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"sync"
	"testing"
)

func TestActiveLLMCallsTracksConcurrentProviderCalls(t *testing.T) {
	engine := NewEngine(nil)
	const taskID = "42"
	const calls = 64

	var started, finished sync.WaitGroup
	gate := make(chan struct{})
	started.Add(calls)
	finished.Add(calls)
	for range calls {
		go func() {
			defer finished.Done()
			engine.BeginLLMCall(taskID)
			started.Done()
			<-gate
			engine.EndLLMCall(taskID)
		}()
	}

	started.Wait()
	if active := engine.ActiveLLMCalls(taskID); active != calls {
		t.Fatalf("active calls = %d, want %d", active, calls)
	}

	close(gate)
	finished.Wait()
	if active := engine.ActiveLLMCalls(taskID); active != 0 {
		t.Fatalf("active calls after finish = %d, want 0", active)
	}

	// A defensive extra end must not produce a negative gauge.
	engine.EndLLMCall(taskID)
	if active := engine.ActiveLLMCalls(taskID); active != 0 {
		t.Fatalf("active calls after extra end = %d, want 0", active)
	}
	if active := engine.ActiveLLMCalls("unknown"); active != 0 {
		t.Fatalf("unseen task reports %d active calls", active)
	}
}
