// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"testing"

	"github.com/itskaism/kudeta/db"
)

// Every reason/label the resolution endpoint returns is user-facing (the chain
// editor and the system LLM page render it), so all of them must stay Korean.
// Source enum values and English error wraps are out of scope.
func TestTaskLLMResolutionLocalized(t *testing.T) {
	for _, entry := range []struct{ label, msg string }{
		{"reasonLLMProfileMissing", reasonLLMProfileMissing},
		{"reasonLLMProfileNoAPIKey", reasonLLMProfileNoAPIKey},
		{"reasonLLMProfileInvalid", reasonLLMProfileInvalid},
		{"reasonTaskLLMChainExhausted", reasonTaskLLMChainExhausted},
		{"reasonNoLLMAvailable", reasonNoLLMAvailable},
		{"sourceNameGlobalConfig", sourceNameGlobalConfig},
	} {
		assertKoreanError(t, entry.label, entry.msg)
	}

	// Both reachable failures happen before any provider build, so a zero
	// Server exercises the real branch.
	s := &Server{}

	missing := s.resolutionFromProfile(nil, "task_chain")
	if missing.Available || missing.Reason != reasonLLMProfileMissing {
		t.Fatalf("nil profile resolution=%+v, want unavailable %q", missing, reasonLLMProfileMissing)
	}
	assertKoreanError(t, "resolutionFromProfile(nil).Reason", missing.Reason)

	noKey := s.resolutionFromProfile(&db.LLMProfile{Name: "p", Format: "openai", Model: "m"}, "task_chain")
	if noKey.Available || noKey.Reason != reasonLLMProfileNoAPIKey {
		t.Fatalf("blank-key resolution=%+v, want unavailable %q", noKey, reasonLLMProfileNoAPIKey)
	}
	assertKoreanError(t, "resolutionFromProfile(noKey).Reason", noKey.Reason)
}
