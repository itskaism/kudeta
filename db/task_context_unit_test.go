// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIsTerminalRecognizesFinishedStates(t *testing.T) {
	for _, status := range []string{"done", "failed", "timeout"} {
		if !IsTerminal(status) {
			t.Fatalf("%q should be terminal", status)
		}
	}
	for _, status := range []string{"created", "running", "paused", ""} {
		if IsTerminal(status) {
			t.Fatalf("%q should not be terminal", status)
		}
	}
}

func TestTruncateUTF8CutsOnRuneBoundary(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("ü: quota exhausted; ", 500)
	got := truncateUTF8(input, 1000)
	if len(got) > 1000 {
		t.Fatalf("got %d bytes, limit 1000", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncation split a rune: %q", got)
	}
	if got := truncateUTF8("anything", 0); got != "" {
		t.Fatalf("zero limit returned %q", got)
	}
	if got := truncateUTF8("short", 100); got != "short" {
		t.Fatalf("under-limit value changed: %q", got)
	}
}

func TestTruncateUTF8RepairsInvalidBytes(t *testing.T) {
	t.Parallel()
	got := truncateUTF8("bad\xffvalue", 1000)
	if !utf8.ValidString(got) {
		t.Fatalf("invalid bytes survived: %q", got)
	}
	if !strings.Contains(got, "\uFFFD") {
		t.Fatalf("invalid byte was not replaced: %q", got)
	}
}
