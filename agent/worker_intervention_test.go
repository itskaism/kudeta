// SPDX-License-Identifier: AGPL-3.0-or-later
// Worker conversation identity and chat-marker behavior.

package agent

import (
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestWorkerSessionIDStablePerIntent(t *testing.T) {
	first := WorkerSessionID(7, 19)
	if first != "exp7-worker-i19" {
		t.Fatalf("session id = %q, want exp7-worker-i19", first)
	}
	if again := WorkerSessionID(7, 19); again != first {
		t.Fatalf("session id changed between calls: %q vs %q", first, again)
	}
	if other := WorkerSessionID(7, 20); other == first {
		t.Fatalf("different intents share session id %q", other)
	}
}

func TestHasWorkerChatMessageOnlyMatchesOwnUserTurn(t *testing.T) {
	requestID := "req-abc"
	marker := workerChatMarker(requestID)
	messages := []llm.Message{
		// Assistant quoting the marker must not count.
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(marker)}},
		// A different request's user turn must not count.
		llm.UserText(workerChatMarker("req-def") + "\nother"),
	}
	if hasWorkerChatMessage(messages, requestID) {
		t.Fatal("matched before the request's own user turn existed")
	}
	messages = append(messages, llm.UserText(marker+"\nnew instruction"))
	if !hasWorkerChatMessage(messages, requestID) {
		t.Fatal("own user turn not detected")
	}
}

func TestWorkerChatMarkerEmbedsRequestID(t *testing.T) {
	if got := workerChatMarker("xyz"); got != "<!-- KUDETA_WORKER_CHAT:xyz -->" {
		t.Fatalf("marker = %q", got)
	}
}
