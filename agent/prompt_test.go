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

func TestOutputLanguageNormalizesSupportedCodes(t *testing.T) {
	previous := OutputLanguage
	t.Cleanup(func() { OutputLanguage = previous })

	OutputLanguage = nil
	if got := resolveOutputLang(); got != defaultOutputLang {
		t.Fatalf("nil hook must use the default %q, got %q", defaultOutputLang, got)
	}
	for _, code := range SupportedOutputLangs {
		OutputLanguage = func() string { return code }
		if got := resolveOutputLang(); got != code {
			t.Fatalf("supported code %q resolved to %q", code, got)
		}
	}
}

func TestOutputLanguageEmptyAndUnknownFallBack(t *testing.T) {
	previous := OutputLanguage
	t.Cleanup(func() { OutputLanguage = previous })

	OutputLanguage = func() string { return "" }
	if got := resolveOutputLang(); got != defaultOutputLang {
		t.Fatalf("empty hook must use the default, got %q", got)
	}
	OutputLanguage = func() string { return "fr" }
	if got := resolveOutputLang(); got != defaultOutputLang {
		t.Fatalf("unknown hook value must use the default, got %q", got)
	}
	if got := normalizeLang("fr"); got != defaultOutputLang {
		t.Fatalf("normalizeLang must reject unknown codes, got %q", got)
	}
}

func TestOutputLanguageNames(t *testing.T) {
	for _, code := range SupportedOutputLangs {
		if langPhrase[code] == "" || langBare[code] == "" {
			t.Fatalf("language %q lacks display names", code)
		}
	}
	if len(langPhrase) != len(SupportedOutputLangs) || len(langBare) != len(SupportedOutputLangs) {
		t.Fatal("display-name maps must match the supported set")
	}
}

func TestOutputLanguageDirectiveTail(t *testing.T) {
	previous := OutputLanguage
	t.Cleanup(func() { OutputLanguage = previous })

	OutputLanguage = func() string { return "ja" }
	got := plannerSystem("g", "/data", "/data")
	if !strings.Contains(got, langPhrase["ja"]) || !strings.Contains(got, "输出语言规约") {
		t.Fatalf("planner must append the Japanese directive: %q", got[len(got)-200:])
	}
	if strings.LastIndex(got, "输出语言规约") < strings.LastIndex(got, "Intermediate artifact output rules") {
		t.Fatal("the directive must be the final code-owned tail")
	}

	OutputLanguage = func() string { return "zh" }
	zh := langDirective("zh")
	if !strings.Contains(zh, langPhrase["zh"]) {
		t.Fatalf("zh directive must name Chinese: %q", zh)
	}
	if strings.Contains(zh, "绝不能把中文输出给用户") {
		t.Fatal("zh display must not forbid Chinese output")
	}

	OutputLanguage = func() string { return "unsupported" }
	if !strings.Contains(langDirective(resolveOutputLang()), langPhrase[defaultOutputLang]) {
		t.Fatal("unknown language must fall back to the default directive")
	}
}
