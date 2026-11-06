// SPDX-License-Identifier: AGPL-3.0-or-later
package llmpool

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode"

	"github.com/Autumn-27/norma/llm"
)

func hasHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestSentinelsAreKorean(t *testing.T) {
	msg := ErrExhausted.Error()
	if !hasHangul(msg) {
		t.Fatalf("sentinel is not Korean: %q", msg)
	}
	if hasHan(msg) {
		t.Fatalf("sentinel carries Han characters: %q", msg)
	}
	if strings.ContainsRune(msg, '：') {
		t.Fatalf("sentinel uses a full-width colon: %q", msg)
	}
}

func assertExhaustedSurfaced(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: nil error", label)
	}
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("%s: error no longer wraps ErrExhausted: %v", label, err)
	}
	msg := err.Error()
	if hasHan(msg) {
		t.Fatalf("%s: surfaced error carries Han characters: %q", label, msg)
	}
	if !strings.HasPrefix(msg, ErrExhausted.Error()) {
		t.Fatalf("%s: error does not lead with the sentinel: %q", label, msg)
	}
}

// Exhaustion is recorded in the run transcript, so both wrap sites must keep
// the sentinel's localized text and its errors.Is identity.
func TestExhaustionSurfacedLocalized(t *testing.T) {
	t.Run("Stream", func(t *testing.T) {
		p := chain(t, nil, chainMember(1, 10, failsBeforeOutput(402)), chainMember(2, 5, failsBeforeOutput(402)))
		_, err := collect(p.Stream(context.Background(), llm.CompletionRequest{}))
		assertExhaustedSurfaced(t, "Stream", err)
	})
	t.Run("Complete", func(t *testing.T) {
		p := chain(t, nil, chainMember(1, 10, failsBeforeOutput(402)), chainMember(2, 5, failsBeforeOutput(402)))
		_, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{})
		assertExhaustedSurfaced(t, "Complete", err)
	})
}
