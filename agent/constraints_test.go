// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
)

func TestConstraintBlockRendersGroupsAndSkipsBlanks(t *testing.T) {
	if constraintBlock(nil) != "" {
		t.Fatal("nil store rendered a block")
	}
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("constraints", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)

	if got := constraintBlock(store); got != "" {
		t.Fatalf("empty store rendered %q", got)
	}
	if _, err := store.AddConstraint("allow", "stay on the current port", "system"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddConstraint("deny", "  ", "system"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddConstraint("deny", "no writes to production", "system"); err != nil {
		t.Fatal(err)
	}

	got := constraintBlock(store)
	for _, want := range []string{
		"[Operation constraints (highest priority",
		"\nAllowed operations:\n- stay on the current port",
		"\nForbidden operations:\n- no writes to production",
		"does not grant authorization",
		"do not spawn intents or execute actions for it",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("block missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "- \n") {
		t.Fatalf("blank constraint produced a bullet:\n%s", got)
	}
	if strings.Index(got, "Allowed operations") > strings.Index(got, "Forbidden operations") {
		t.Fatal("allowed group must precede the forbidden group")
	}
}

func TestScopeBlockCarriesSourceAndDigest(t *testing.T) {
	if scopeBlock(nil) != "" {
		t.Fatal("nil store rendered a block")
	}
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("scope", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	if got := scopeBlock(store); got != "" {
		t.Fatalf("unpinned scope rendered %q", got)
	}

	const source = "allow: example.test"
	const digest = "0123456789abcdef0123456789abcdef"
	if err := d.SetTaskScope(task.ExplorationID, source, digest, ""); err != nil {
		t.Fatal(err)
	}
	got := scopeBlock(store)
	if !strings.Contains(got, source) || !strings.Contains(got, digest[:12]) {
		t.Fatalf("block missing source/digest:\n%s", got)
	}
	if !strings.Contains(got, "blocked by the platform, not by the target") {
		t.Fatalf("block missing enforcement note:\n%s", got)
	}
}

func TestOpsecBlockFollowsSwitch(t *testing.T) {
	saved := OpsecEnabled
	t.Cleanup(func() { OpsecEnabled = saved })

	OpsecEnabled = nil
	if opsecBlock() != "" {
		t.Fatal("unset switch rendered the doctrine")
	}
	OpsecEnabled = func() bool { return false }
	if opsecBlock() != "" {
		t.Fatal("off switch rendered the doctrine")
	}
	OpsecEnabled = func() bool { return true }
	got := opsecBlock()
	for _, want := range []string{"Passive before active", "Keep one identity", "Record the exact tool output"} {
		if !strings.Contains(got, want) {
			t.Fatalf("doctrine missing %q", want)
		}
	}
}
