// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"os"
	"strings"
	"testing"
)

func TestVerifyStagedRejectsTampering(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	staged(t, p, "fresh", 0)
	fakeBin(t, p.New, "edited", 0) // digest no longer matches
	if err := verifyStaged(p); err == nil {
		t.Fatal("tampered binary accepted")
	}
}

func TestVerifyStagedRejectsUnrunnable(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	staged(t, p, "boom", 1)
	if err := verifyStaged(p); err == nil || !strings.Contains(err.Error(), "smoke test") {
		t.Fatalf("unrunnable binary = %v", err)
	}
}

func TestApplyStagedInstallsAndRestarts(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "old", 0)
	staged(t, p, "new", 0)
	if err := writeMarker(p.Marker, marker{From: "0.1.0", To: "0.2.0"}); err != nil {
		t.Fatal(err)
	}

	action, st := applyStaged(p)
	if action != Restart || !st.Pending {
		t.Fatalf("action=%v state=%+v", action, st)
	}
	if !strings.Contains(contents(t, p.Current), "new") {
		t.Error("current not replaced")
	}
	if !strings.Contains(contents(t, p.Old), "old") {
		t.Error("old not backed up")
	}
	for _, gone := range []string{p.New, p.Sum} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s should be gone", gone)
		}
	}
	m, ok := readMarker(p.Marker)
	if !ok || m.Attempts != 0 || m.StagedAt == 0 {
		t.Errorf("marker = %+v,%v", m, ok)
	}
}

func TestApplyStagedDiscardsBadCandidate(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "old", 0)
	staged(t, p, "new", 0)
	fakeBin(t, p.New, "tampered", 0)

	action, st := applyStaged(p)
	if action != Continue || !st.FailedStage {
		t.Fatalf("action=%v state=%+v", action, st)
	}
	if !strings.Contains(contents(t, p.Current), "old") {
		t.Error("current must not change")
	}
	if _, err := os.Stat(p.New); !os.IsNotExist(err) {
		t.Error("bad candidate must be removed")
	}
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Error("marker must be removed")
	}
}

func TestSwapReplacesOlderBackup(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "v2", 0)
	fakeBin(t, p.Old, "v1", 0)
	staged(t, p, "v3", 0)

	if err := swap(p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(contents(t, p.Current), "v3") || !strings.Contains(contents(t, p.Old), "v2") {
		t.Error("current/backup content wrong")
	}
	if _, err := os.Stat(p.Sum); !os.IsNotExist(err) {
		t.Error("sum should be dropped")
	}
}

func TestConfirmRollsBackAfterLimit(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "broken", 0)
	fakeBin(t, p.Old, "good", 0)
	m := marker{From: "0.1.0", To: "0.2.0"}

	for i := 1; i <= maxAttempts; i++ {
		action, st := confirmOrRollback(p, m)
		if action != Continue || !st.Pending {
			t.Fatalf("attempt %d: action=%v state=%+v", i, action, st)
		}
		next, ok := readMarker(p.Marker)
		if !ok || next.Attempts != i {
			t.Fatalf("attempt %d: marker %+v,%v", i, next, ok)
		}
		m = next
	}

	action, st := confirmOrRollback(p, m)
	if action != Restart || !st.RolledBack || !strings.Contains(st.Detail, "0.1.0") {
		t.Fatalf("rollback: action=%v state=%+v", action, st)
	}
	if !strings.Contains(contents(t, p.Current), "good") {
		t.Error("previous version not restored")
	}
	if _, err := os.Stat(p.Current + ".failed"); err != nil {
		t.Error("failed version not kept")
	}
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Error("marker must go after rollback")
	}
}

func TestConfirmWithoutBackupStopsRestarting(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "broken", 0)
	m := marker{Attempts: maxAttempts}

	action, st := confirmOrRollback(p, m)
	if action != Continue || st.RolledBack {
		t.Fatalf("action=%v state=%+v", action, st)
	}
	if !strings.Contains(st.Detail, "rollback also failed") {
		t.Errorf("detail = %q", st.Detail)
	}
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Error("marker must be cleared to avoid a loop")
	}
}

func TestSettleClearsMarker(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "new", 0)
	fakeBin(t, p.Old, "old", 0)
	if err := writeMarker(p.Marker, marker{From: "0.1.0", To: "0.2.0", Attempts: 1}); err != nil {
		t.Fatal(err)
	}

	settle(p)
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Error("marker must be cleared")
	}
	if _, err := os.Stat(p.Old); err != nil {
		t.Error("backup must survive settling")
	}
}

func TestSettleIsNoopWithoutMarker(t *testing.T) {
	p := testPaths(t)
	fakeBin(t, p.Current, "cur", 0)
	settle(p)
	if _, err := os.Stat(p.Current); err != nil {
		t.Error("settle touched the current binary")
	}
}

func TestBootstrapSmokeChild(t *testing.T) {
	t.Setenv(smokeEnv, "1")
	if action, st := Bootstrap(); action != Continue || st != (State{}) {
		t.Fatalf("smoke child: action=%v state=%+v", action, st)
	}
}
