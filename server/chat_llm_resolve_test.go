// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

// The operator-facing reason must distinguish "nothing configured" from
// "configured but not activated" so the UI can tell the user what to do.
func TestChatUnavailableReasonDistinguishesStates(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	dir := t.TempDir()
	s := New(context.Background(), m, dir, dir, dir)

	// Shared database: clear leftover profiles, clearing the active flag first.
	existing, _ := m.pg.ListProfiles()
	for _, p := range existing {
		if p.IsDefault {
			_, _ = m.pg.Exec(`UPDATE llm_profiles SET is_default=false WHERE id=$1`, p.ID)
		}
		_ = m.pg.DeleteProfile(p.ID)
	}

	if reason := s.chatUnavailableReason(); !strings.Contains(reason, "No LLM configured yet") {
		t.Fatalf("no-profile reason=%q, want No LLM configured yet", reason)
	}

	id, err := m.pg.SaveProfile(&db.LLMProfile{Name: "p1", Format: "anthropic", Model: "claude-x", APIKey: "sk-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`UPDATE llm_profiles SET is_default=false WHERE id=$1`, id)
		_ = m.pg.DeleteProfile(id)
	})

	if reason := s.chatUnavailableReason(); !strings.Contains(reason, "No active LLM profile") {
		t.Fatalf("inactive reason=%q, want No active LLM profile", reason)
	}

	if err := m.pg.SetActiveProfile(id); err != nil {
		t.Fatal(err)
	}
	if reason := s.chatUnavailableReason(); strings.Contains(reason, "No LLM configured yet") || strings.Contains(reason, "No active LLM profile") {
		t.Fatalf("active reason=%q should not report missing/inactive", reason)
	}
}

// Regression: a conversation that picked a valid profile must resolve a chat
// agent even with no global profile active.
func TestResolveChatAgentHonoursConversationProfile(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	dir := t.TempDir()
	s := New(context.Background(), m, dir, dir, dir)

	// Remove the global fallback so only the conversation's own profile can
	// answer — exactly the reported situation.
	s.cfgMu.Lock()
	s.chatAgent = nil
	s.cfgMu.Unlock()

	name := fmt.Sprintf("conv-pick-%d", time.Now().UnixNano())
	id, err := m.pg.SaveProfile(&db.LLMProfile{Name: name, Format: "anthropic", Model: "claude-x", APIKey: "sk-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteProfile(id) })

	conv := &db.Conversation{AgentKey: "mainagent", LLMProfileID: &id}
	if s.resolveChatAgent(conv) == nil {
		t.Fatal("resolveChatAgent(conversation with a valid profile) = nil")
	}
	if s.resolveChatAgent(&db.Conversation{AgentKey: "mainagent"}) != nil {
		t.Fatal("resolveChatAgent without a pick or global config should be nil")
	}
}
