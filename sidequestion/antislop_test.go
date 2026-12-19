// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestSideQuestionAntiSlopToggle(t *testing.T) {
	prev := AntiSlopEnabled
	t.Cleanup(func() { AntiSlopEnabled = prev })

	snap := Snapshot{
		Request: llm.CompletionRequest{
			Messages: []llm.Message{llm.UserText("context")},
		},
	}

	// Default (nil hook) enables Anti Slop prose discipline while preserving the
	// benchmarked instruction prefix and Question suffix.
	AntiSlopEnabled = nil
	req, err := BuildRequest(snap, nil, "what failed?")
	if err != nil {
		t.Fatalf("BuildRequest enabled: %v", err)
	}
	got := req.Messages[len(req.Messages)-1].Text()
	if !strings.HasPrefix(got, "This is an independent side question.") {
		t.Fatalf("prefix changed: %q", got)
	}
	if !strings.Contains(got, "no chatbot") && !strings.Contains(got, "without chatbot openers/closers") {
		t.Fatalf("missing anti-slop prose rule: %q", got)
	}
	if !strings.HasSuffix(got, "Question: what failed?") {
		t.Fatalf("suffix changed: %q", got)
	}

	// Disabled hook omits the Anti Slop tail completely.
	AntiSlopEnabled = func() bool { return false }
	reqOff, err := BuildRequest(snap, nil, "what failed?")
	if err != nil {
		t.Fatalf("BuildRequest disabled: %v", err)
	}
	gotOff := reqOff.Messages[len(reqOff.Messages)-1].Text()
	if strings.Contains(gotOff, "without chatbot openers/closers") {
		t.Fatalf("anti-slop tail leaked when disabled: %q", gotOff)
	}
	if !strings.HasSuffix(gotOff, "Question: what failed?") {
		t.Fatalf("disabled suffix changed: %q", gotOff)
	}
}
