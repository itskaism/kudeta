// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
)

func stubAntiSlop(t *testing.T, fn func() bool) {
	t.Helper()
	prev := AntiSlopEnabled
	AntiSlopEnabled = fn
	t.Cleanup(func() { AntiSlopEnabled = prev })
}

func TestAntiSlopDirectiveEnabledByDefaultAndToggleable(t *testing.T) {
	stubAntiSlop(t, nil)
	got := antiSlopDirective()
	for _, want := range []string{
		"Response quality contract (Anti Slop v4.1.6)",
		"evidence-first",
		"em dashes",
		"completely unchanged",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("default directive missing %q: %q", want, got)
		}
	}
	if !strings.HasPrefix(got, "\n\n") {
		t.Fatal("directive must begin with blank-line separator")
	}
	if compact := antiSlopCompactNote(); !strings.Contains(compact, "no em dashes") {
		t.Fatalf("compact note missing anti-slop rule: %q", compact)
	}

	stubAntiSlop(t, func() bool { return false })
	if got := antiSlopDirective(); got != "" {
		t.Fatalf("disabled directive must be empty, got %q", got)
	}
	if compact := antiSlopCompactNote(); compact != "" {
		t.Fatalf("disabled compact note must be empty, got %q", compact)
	}
}

func TestAntiSlopInjectedAcrossAllAgentPromptsBeforeLanguageTail(t *testing.T) {
	stubPrompt(t, nil)
	stubAntiSlop(t, func() bool { return true })

	userFacing := []struct {
		name string
		sys  string
	}{
		{"chat", chatSystem("custom_chat", "/data", "/work")},
		{"mainagent", mainAgentSystem("audit target", "/data", "/work")},
	}
	for _, tc := range userFacing {
		antiIdx := strings.Index(tc.sys, "Response quality contract (Anti Slop v4.1.6)")
		langIdx := strings.LastIndex(tc.sys, "Output language contract")
		if antiIdx < 0 {
			t.Errorf("%s prompt missing full Anti Slop directive", tc.name)
			continue
		}
		if langIdx <= antiIdx {
			t.Errorf("%s prompt must keep Output language contract after Anti Slop (anti=%d lang=%d)", tc.name, antiIdx, langIdx)
		}
		system, boundary := deferredSystem(tc.sys, DeferredInfo{})
		if boundary != len(system) || !strings.Contains(system[0], "Response quality contract (Anti Slop v4.1.6)") {
			t.Errorf("%s Anti Slop directive did not remain in cached prefix", tc.name)
		}
	}

	internalRoles := []struct {
		name string
		sys  string
	}{
		{"planner", plannerSystem("audit target", "/data", "/work")},
		{"worker", workerSystem("", "", "/data", "/work")},
		{"retester", chatSystem("retester", "/data", "/work")},
	}
	for _, tc := range internalRoles {
		if strings.Contains(tc.sys, "Response quality contract (Anti Slop v4.1.6)") {
			t.Errorf("%s internal role should use compact note, not full Anti Slop directive", tc.name)
		}
		compactIdx := strings.Index(tc.sys, "no em dashes")
		langIdx := strings.LastIndex(tc.sys, "Output language contract")
		if compactIdx < 0 {
			t.Errorf("%s prompt missing compact Anti Slop note", tc.name)
			continue
		}
		if langIdx <= compactIdx {
			t.Errorf("%s prompt must keep Output language contract after compact Anti Slop note (compact=%d lang=%d)", tc.name, compactIdx, langIdx)
		}
	}

	stubAntiSlop(t, func() bool { return false })
	for _, tc := range []struct {
		name string
		sys  string
	}{
		{"chat", chatSystem("custom_chat", "/data", "/work")},
		{"mainagent", mainAgentSystem("audit target", "/data", "/work")},
		{"planner", plannerSystem("audit target", "/data", "/work")},
		{"worker", workerSystem("", "", "/data", "/work")},
		{"retester", chatSystem("retester", "/data", "/work")},
	} {
		if strings.Contains(tc.sys, "Response quality contract (Anti Slop v4.1.6)") || strings.Contains(tc.sys, "no em dashes") {
			t.Errorf("%s prompt retained Anti Slop directive/note while disabled", tc.name)
		}
	}
}
