// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestTaskLLMResolutionUnavailableProfiles(t *testing.T) {
	// Both reachable failures happen before any provider build, so a zero
	// Server exercises the real branch.
	s := &Server{}

	missing := s.resolutionFromProfile(nil, "task_chain")
	if missing.Available {
		t.Fatalf("nil profile resolution=%+v, want unavailable", missing)
	}

	noKey := s.resolutionFromProfile(&db.LLMProfile{Name: "p", Format: "openai", Model: "m"}, "task_chain")
	if noKey.Available {
		t.Fatalf("blank-key resolution=%+v, want unavailable", noKey)
	}
}
