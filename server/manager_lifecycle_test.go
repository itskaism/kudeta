// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"sync"
	"testing"
)

// Lifecycle snapshots are internally consistent and own their slices, so
// callers cannot mutate task storage through a snapshot.

func TestLifecycleSnapshotCopiesSlices(t *testing.T) {
	task := &Task{
		Status:        "running",
		SourceTaskIDs: []int64{11, 12},
		CompanyIDs:    []int64{21, 22},
	}

	first := task.lifecycleSnapshot()
	first.SourceTaskIDs[0] = 99
	first.CompanyIDs[0] = 98
	second := task.lifecycleSnapshot()
	if second.SourceTaskIDs[0] != 11 || second.CompanyIDs[0] != 21 {
		t.Fatalf("snapshot aliases storage: sources=%v companies=%v", second.SourceTaskIDs, second.CompanyIDs)
	}

	sources := []int64{31, 32}
	companies := []int64{41, 42}
	task.updateLifecycle(func(state *taskLifecycleState) {
		state.SourceTaskIDs = sources
		state.CompanyIDs = companies
	})
	sources[0] = 97
	companies[0] = 96
	third := task.lifecycleSnapshot()
	if third.SourceTaskIDs[0] != 31 || third.CompanyIDs[0] != 41 {
		t.Fatalf("update retained caller slices: sources=%v companies=%v", third.SourceTaskIDs, third.CompanyIDs)
	}
}

func TestLifecycleSnapshotStaysConsistentUnderWriters(t *testing.T) {
	task := &Task{}
	write := func(generation int64, queued bool) {
		task.updateLifecycle(func(state *taskLifecycleState) {
			state.Status = map[bool]string{true: "queued", false: "paused"}[queued]
			state.Queued = queued
			state.Paused = !queued
			state.QueuedAt = generation
			state.QueueMode = map[bool]string{true: "resume", false: "bootstrap"}[queued]
			state.CompletedAt = generation
			state.FirstRunAt = generation
			state.DeadlineAt = generation
			state.SourceTaskIDs = []int64{generation, generation + 1}
			state.CompanyIDs = []int64{generation, generation + 1}
		})
	}
	write(1, true)

	var wait sync.WaitGroup
	for writer := range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for i := 1; i <= 1000; i++ {
				generation := int64(writer*1000 + i)
				write(generation, generation%2 == 0)
			}
		}()
	}

	failures := make(chan error, 4)
	for range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range 1000 {
				state := task.lifecycleSnapshot()
				if state.Queued == state.Paused {
					failures <- fmt.Errorf("queued=%v paused=%v", state.Queued, state.Paused)
					return
				}
				wantStatus := map[bool]string{true: "queued", false: "paused"}[state.Queued]
				wantMode := map[bool]string{true: "resume", false: "bootstrap"}[state.Queued]
				if state.Status != wantStatus || state.QueueMode != wantMode {
					failures <- fmt.Errorf("inconsistent status/mode: %+v", state)
					return
				}
				generation := state.QueuedAt
				if state.CompletedAt != generation || state.FirstRunAt != generation || state.DeadlineAt != generation ||
					len(state.SourceTaskIDs) != 2 || len(state.CompanyIDs) != 2 ||
					state.SourceTaskIDs[0] != generation || state.CompanyIDs[0] != generation {
					failures <- fmt.Errorf("mixed snapshot: %+v", state)
					return
				}
			}
		}()
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
}

func TestNextRotatedProfileConcurrentSetLLMState(t *testing.T) {
	p1, p2, p3 := int64(1), int64(2), int64(3)
	task := &Task{
		LLMProfileID:       &p1,
		ActiveLLMProfileID: &p1,
		LLMProfileIDs:      []int64{p1, p2, p3},
		LLMRotate:          true,
	}

	var wg sync.WaitGroup
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(offset int64) {
			defer wg.Done()
			for i := int64(1); i <= 500; i++ {
				rev := offset*1000 + i
				if i%2 == 0 {
					task.setLLMState(&p1, &p1, []int64{p1, p2, p3}, rev, "", "")
				} else {
					task.setLLMState(&p2, &p2, []int64{p2, p3}, rev, "", "")
				}
			}
		}(int64(w))
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				pick, ok := task.nextRotatedProfile()
				if !ok || (pick != p1 && pick != p2 && pick != p3) {
					t.Errorf("unexpected rotated profile: pick=%d ok=%v", pick, ok)
					return
				}
			}
		}()
	}
	wg.Wait()
}
