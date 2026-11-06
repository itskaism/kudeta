// SPDX-License-Identifier: AGPL-3.0-or-later
package llmpool

import (
	"sync"
	"testing"
	"time"
)

func TestShortenedStreakAndFixedCooldown(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.SetPolicy(2, 2*time.Minute)

	if reg.Trip(7, "429", false) {
		t.Fatal("first transient failure opened the breaker")
	}
	if !reg.Trip(7, "429", false) {
		t.Fatal("second transient failure did not open the breaker")
	}
	if d := time.Until(reg.Get(7).OpenUntil); d < 110*time.Second || d > 2*time.Minute {
		t.Fatalf("cooldown = %v, want the fixed ~2m window", d)
	}

	// The fixed window must also apply to later and hard openings.
	reg.Trip(7, "402", true)
	if d := time.Until(reg.Get(7).OpenUntil); d < 110*time.Second || d > 2*time.Minute {
		t.Fatalf("second cooldown = %v, want the fixed ~2m window", d)
	}
}

func TestNegativeThresholdDisablesTransientTripping(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.SetPolicy(-1, 0)

	for range 10 {
		if reg.Trip(1, "503", false) {
			t.Fatal("a transient failure opened a disabled soft breaker")
		}
	}
	if reg.IsOpen(1) {
		t.Fatal("breaker open after transient-only failures")
	}

	if !reg.Trip(1, "401", true) {
		t.Fatal("hard failure did not open the breaker")
	}
	if d := time.Until(reg.Get(1).OpenUntil); d < 50*time.Second || d > time.Minute {
		t.Fatalf("cooldown = %v, want the default first rung (~1m)", d)
	}
}

func TestZeroPolicyUsesThreeStreakAndLadder(t *testing.T) {
	reg := NewRegistry(nil, nil)
	for range softTripAfter - 1 {
		if reg.Trip(1, "429", false) {
			t.Fatal("opened before the default streak was reached")
		}
	}
	if !reg.Trip(1, "429", false) {
		t.Fatalf("failure #%d did not open the breaker", softTripAfter)
	}
	if d := time.Until(reg.Get(1).OpenUntil); d < 50*time.Second || d > time.Minute {
		t.Fatalf("cooldown = %v, want the first ladder rung (~1m)", d)
	}
}

func TestLadderGrowsAndPlateaus(t *testing.T) {
	reg := NewRegistry(nil, nil)
	var previous time.Duration
	for n := 1; n <= len(backoff)+2; n++ {
		reg.Reset(1)
		reg.Restore(1, State{Trips: n - 1})
		reg.Trip(1, "402", true)
		got := time.Until(reg.Get(1).OpenUntil)
		if got < previous-time.Second {
			t.Fatalf("opening %d cools %v, shorter than the previous %v", n, got, previous)
		}
		previous = got
	}
	if previous < 25*time.Minute {
		t.Fatalf("ladder never reaches ~30m, last window %v", previous)
	}
}

func TestPassClearsAStreak(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "429", false)
	reg.Trip(1, "429", false)
	reg.Pass(1)

	st := reg.Get(1)
	if st.Fails != 0 || st.Trips != 0 || !st.OpenUntil.IsZero() {
		t.Fatalf("state after Pass = %+v, want clean", st)
	}
	if reg.Trip(1, "429", false) {
		t.Fatal("opened right after a success; the streak was not reset")
	}
}

func TestPassOnCleanStateDoesNotForget(t *testing.T) {
	rec := &registryRecorder{}
	reg := NewRegistry(rec.persist, rec.forget)
	reg.Pass(1) // never seen
	reg.Pass(2)

	if persists, forgets := rec.snapshot(); len(persists) != 0 || len(forgets) != 0 {
		t.Fatalf("clean Pass wrote through: persists=%v forgets=%v", persists, forgets)
	}
}

func TestPersistenceCallbacks(t *testing.T) {
	rec := &registryRecorder{}
	reg := NewRegistry(rec.persist, rec.forget)

	// Every failure persists, including ones that do not open the breaker.
	reg.Trip(4, "503", false)
	reg.Trip(4, "402", true)
	if persists, _ := rec.snapshot(); len(persists) != 2 {
		t.Fatalf("persist calls = %d, want one per Trip", len(persists))
	}
	reg.Pass(4)
	reg.Reset(4)
	if _, forgets := rec.snapshot(); len(forgets) != 2 {
		t.Fatalf("forget calls = %d, want one each from Pass and Reset", len(forgets))
	}
}

func TestRestoreBypassesPersistence(t *testing.T) {
	rec := &registryRecorder{}
	reg := NewRegistry(rec.persist, rec.forget)
	want := State{Fails: 2, Trips: 1, LastError: "boom", LastAt: time.Now()}
	reg.Restore(9, want)

	if persists, forgets := rec.snapshot(); len(persists) != 0 || len(forgets) != 0 {
		t.Fatalf("Restore called callbacks: persists=%v forgets=%v", persists, forgets)
	}
	if got := reg.Get(9); got.Fails != want.Fails || got.Trips != want.Trips || got.LastError != want.LastError {
		t.Fatalf("restored state = %+v, want %+v", got, want)
	}
}

func TestGetAndSnapshotReturnCopies(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "429", false)

	got := reg.Get(1)
	got.Fails = 99
	if reg.Get(1).Fails == 99 {
		t.Fatal("Get exposed the stored state")
	}

	snap := reg.Snapshot()
	edited := snap[1]
	edited.Fails = 42
	snap[1] = edited
	if reg.Get(1).Fails == 42 {
		t.Fatal("Snapshot exposed the stored state")
	}
	delete(snap, 1)
	if _, ok := reg.Snapshot()[1]; !ok {
		t.Fatal("deleting the snapshot removed the stored state")
	}
}

func TestExpiredAndZeroWindowsAreClosed(t *testing.T) {
	reg := NewRegistry(nil, nil)
	if reg.IsOpen(100) {
		t.Fatal("unknown profile reads as open")
	}
	reg.Restore(1, State{Trips: 1, OpenUntil: time.Now().Add(-time.Second)})
	if reg.IsOpen(1) {
		t.Fatal("expired window reads as open")
	}
	reg.Restore(2, State{OpenUntil: time.Now().Add(time.Minute)})
	if !reg.IsOpen(2) {
		t.Fatal("future window reads as closed")
	}
}

func TestRegistrySurvivesConcurrentUse(t *testing.T) {
	reg := NewRegistry(nil, nil)
	var wg sync.WaitGroup
	for id := int64(0); id < 4; id++ {
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 25 {
					reg.Trip(id, "503", false)
					_ = reg.Get(id)
					_ = reg.IsOpen(id)
					if reg.Get(id).Trips%2 == 0 {
						reg.Pass(id)
					}
				}
			}()
		}
	}
	wg.Wait()
	if got := len(reg.Snapshot()); got > 4 {
		t.Fatalf("tracked ids = %d, want at most 4", got)
	}
}

func TestResetDropsAnOpenBreaker(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Trip(3, "402", true)
	reg.Reset(3)
	if reg.IsOpen(3) {
		t.Fatal("Reset left the breaker open")
	}
	if got := reg.Get(3); got != (State{}) {
		t.Fatalf("state after Reset = %+v, want zero", got)
	}
}
