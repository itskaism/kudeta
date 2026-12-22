// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
)

type systemCapturingProvider struct {
	mu          sync.Mutex
	seenSystems [][]string
}

func (p *systemCapturingProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.seenSystems = append(p.seenSystems, append([]string(nil), req.System...))
	p.mu.Unlock()
	return llm.Message{
		Role:    llm.RoleAssistant,
		Content: []llm.ContentBlock{llm.TextBlock("compacted summary")},
	}, "end_turn", llm.Usage{}, nil
}

func (p *systemCapturingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, _, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: msg.Text()}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *systemCapturingProvider) lastSystem() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seenSystems) == 0 || len(p.seenSystems[len(p.seenSystems)-1]) == 0 {
		return ""
	}
	return p.seenSystems[len(p.seenSystems)-1][0]
}

func TestW8CompactorPromptSeedAndOverride(t *testing.T) {
	seeds := BuiltinPromptSeeds()
	seed, ok := seeds["compactor"]
	if !ok {
		t.Fatal("BuiltinPromptSeeds missing compactor key")
	}
	if seed != compressionSystemPrompt {
		t.Fatal("BuiltinPromptSeeds compactor entry does not match compressionSystemPrompt")
	}
	if strings.Contains(seed, "\u2014") {
		t.Fatal("compactor seed contains em dash")
	}

	g := newColdGraph([]cgNode{{ID: 1, Kind: db.KindFact, State: "confirmed"}}, nil)
	nodes := map[int64]*db.Node{
		1: {ID: 1, Kind: db.KindFact, State: "confirmed", Payload: json.RawMessage(`{"summary":"port 8080 open"}`)},
	}
	blk := block{Members: []int64{1}}

	prevOverride := PromptOverride
	t.Cleanup(func() { PromptOverride = prevOverride })

	// 1. Nil PromptOverride uses compressionSystemPrompt.
	PromptOverride = nil
	prov := &systemCapturingProvider{}
	comp := NewCompactor(prov, "m")
	if body, err := comp.compress(context.Background(), g, blk, nodes); err != nil || body != "compacted summary" {
		t.Fatalf("compress default failed: body=%q err=%v", body, err)
	}
	if got := prov.lastSystem(); !strings.HasPrefix(got, compressionSystemPrompt) {
		t.Fatalf("default compactor system prompt mismatch: %q", got)
	}

	// 2. Custom PromptOverride for compactor renders template vars and appends antiSlopCompactNote.
	PromptOverride = func(key string) (string, bool) {
		if key == "compactor" {
			return "Custom compactor prompt on {{.Now}}", true
		}
		return "", false
	}
	if _, err := comp.compress(context.Background(), g, blk, nodes); err != nil {
		t.Fatalf("compress custom override failed: %v", err)
	}
	wantPrefix := "Custom compactor prompt on " + nowStr()
	if got := prov.lastSystem(); !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("custom compactor system=%q, want prefix %q", got, wantPrefix)
	}
	if got := prov.lastSystem(); strings.Contains(got, compressionSystemPrompt) {
		t.Fatalf("custom compactor system unexpectedly kept default prompt: %q", got)
	}

	// 3. Empty override, unrelated agent override, and invalid template fall back cleanly to compressionSystemPrompt.
	for name, hook := range map[string]func(string) (string, bool){
		"empty": func(string) (string, bool) { return "", true },
		"other_role": func(key string) (string, bool) {
			if key == "planner" {
				return "planner-only prompt", true
			}
			return "", false
		},
		"invalid_template": func(key string) (string, bool) {
			if key == "compactor" {
				return "broken {{.DoesNotExist}}", true
			}
			return "", false
		},
	} {
		t.Run(name, func(t *testing.T) {
			PromptOverride = hook
			if _, err := comp.compress(context.Background(), g, blk, nodes); err != nil {
				t.Fatalf("compress fallback (%s) failed: %v", name, err)
			}
			if got := prov.lastSystem(); !strings.HasPrefix(got, compressionSystemPrompt) {
				t.Fatalf("fallback (%s) did not restore compressionSystemPrompt: %q", name, got)
			}
		})
	}
}
