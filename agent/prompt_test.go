// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
)

func stubPrompt(t *testing.T, hook func(string) (string, bool)) {
	t.Helper()
	previous := PromptOverride
	PromptOverride = hook
	t.Cleanup(func() { PromptOverride = previous })
}

func TestPromptRenderPrecedenceAndFallback(t *testing.T) {
	stubPrompt(t, nil)
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "g"}); got != "DEFAULT" {
		t.Fatalf("without an override the default must render, got %q", got)
	}

	stubPrompt(t, func(key string) (string, bool) {
		if key != "planner" {
			return "", false
		}
		return "Goal:{{.Goal}} Scope:{{.Scope}}", true
	})
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "capture X", Scope: "*.x.com"}); got != "Goal:capture X Scope:*.x.com" {
		t.Fatalf("stored template did not render: %q", got)
	}
	if got := renderSystem("worker", "DEFAULT", WorkerVars{}); got != "DEFAULT" {
		t.Fatalf("another key must keep its default, got %q", got)
	}
}

func TestPromptBrokenOverrideFallsBack(t *testing.T) {
	stubPrompt(t, func(string) (string, bool) { return "{{.NotInCatalog}}", true })
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "x"}); got != "DEFAULT" {
		t.Fatalf("an out-of-catalog variable must fall back, got %q", got)
	}
}

func TestPromptPlannerAppendsArtifactTail(t *testing.T) {
	stubPrompt(t, func(string) (string, bool) { return "PLANNER {{.Goal}}", true })
	got := plannerSystem("capture X", "/data", "/data")
	if !strings.HasPrefix(got, "PLANNER capture X") {
		t.Fatalf("stored planner body not used: %q", got)
	}
	if !strings.Contains(got, "Intermediate artifact output rules") || !strings.Contains(got, "/data") {
		t.Fatalf("code-owned artifact tail missing: %q", got)
	}
}

func TestPromptWorkerTrafficTailDependsOnCapture(t *testing.T) {
	stubPrompt(t, func(string) (string, bool) {
		return "{{if .ProxyAddr}}via proxy {{.ProxyAddr}}{{else}}manual{{end}}", true
	})

	recording := workerSystem("127.0.0.1:8080", "/ca.pem", "/data", "/data")
	if !strings.HasPrefix(recording, "via proxy 127.0.0.1:8080") {
		t.Fatalf("proxy branch missing: %q", recording)
	}
	if !strings.Contains(recording, "traffic_search") {
		t.Fatalf("recording worker must get traffic tools: %q", recording)
	}
	if strings.Contains(recording, "traffic_refs") {
		t.Fatalf("worker bypassed the shared evidence policy: %q", recording)
	}
	if !strings.Contains(recording, "Intermediate artifact output rules") {
		t.Fatalf("worker artifact tail missing: %q", recording)
	}

	egressOnly := workerSystem("127.0.0.1:8080", "", "/data", "/data")
	if !strings.HasPrefix(egressOnly, "via proxy 127.0.0.1:8080") {
		t.Fatalf("egress-only body must still render proxy: %q", egressOnly)
	}
	if strings.Contains(egressOnly, "traffic_search") {
		t.Fatalf("without capture the traffic tools must be absent: %q", egressOnly)
	}

	manual := workerSystem("", "", "/data", "/data")
	if !strings.HasPrefix(manual, "manual") || strings.Contains(manual, "traffic_search") {
		t.Fatalf("no-proxy body wrong: %q", manual)
	}
}

func TestOutputLanguageDirective(t *testing.T) {
	directive := langDirective()
	for _, want := range []string{"Output language contract", "in English", "verbatim"} {
		if !strings.Contains(directive, want) {
			t.Fatalf("directive lacks %q: %q", want, directive)
		}
	}
	if !strings.HasPrefix(directive, "\n\n") {
		t.Fatal("directive must start with a blank-line separator")
	}
}

func TestOutputLanguageDirectiveIsFinalTail(t *testing.T) {
	got := plannerSystem("g", "/data", "/data")
	if !strings.Contains(got, "Output language contract") {
		t.Fatalf("planner must append the directive: %q", got[len(got)-200:])
	}
	if strings.LastIndex(got, "Output language contract") < strings.LastIndex(got, "Intermediate artifact output rules") {
		t.Fatal("the directive must be the final code-owned tail")
	}
}
