// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
	"time"
)

func TestPromptChatRendersNow(t *testing.T) {
	previous := PromptOverride
	t.Cleanup(func() { PromptOverride = previous })
	PromptOverride = func(key string) (string, bool) {
		if key != "tec_benchmark" {
			return "", false
		}
		return "Current time: {{.Now}}", true
	}

	out := chatSystem("tec_benchmark", "/app/data", "/tmp/x")
	if !strings.Contains(out, "Current time: ") {
		t.Fatalf("custom chat body missing: %q", out)
	}
	if year := time.Now().Format("2006"); !strings.Contains(out, year) {
		t.Fatalf("Now did not render the current year %s: %q", year, out)
	}
}

func TestPromptChatRendersDataDir(t *testing.T) {
	previous := PromptOverride
	t.Cleanup(func() { PromptOverride = previous })
	PromptOverride = func(string) (string, bool) { return "Data root: {{.DataDir}}", true }

	out := chatSystem("tec_benchmark", "/app/data", "/tmp/x")
	if !strings.Contains(out, "Data root: /app/data") {
		t.Fatalf("DataDir did not render: %q", out)
	}
}

func TestPromptChatUnknownVarFallsBack(t *testing.T) {
	previous := PromptOverride
	t.Cleanup(func() { PromptOverride = previous })
	PromptOverride = func(string) (string, bool) { return "bad {{.Bogus}}", true }

	out := chatSystem("whatever", "/app/data", "/tmp/x")
	if strings.Contains(out, "bad ") {
		t.Fatalf("broken template must not be used: %q", out)
	}
	if !strings.Contains(out, DefaultAssistantPrompt) {
		t.Fatalf("expected the assistant fallback, got %q", out)
	}
}

func TestPromptNowUsesDatePrecisionForCacheStability(t *testing.T) {
	got := nowStr()
	wantDate := time.Now().Format("2006-01-02")
	if !strings.HasPrefix(got, wantDate+" ") {
		t.Fatalf("nowStr() = %q, want prefix %q", got, wantDate+" ")
	}
	if strings.Contains(got, ":") {
		t.Fatalf("nowStr() = %q contains clock time (breaks prompt cache across turns)", got)
	}
}
