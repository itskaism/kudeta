// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"testing"

	"github.com/itskaism/kudeta/agent"
)

func TestShutdownCarriesNamedCause(t *testing.T) {
	sig, fire := context.WithCancel(context.Background())
	ctx, cancel := shutdownContext(sig)
	defer cancel(nil)
	fire()
	<-ctx.Done()
	if cause, _, _, ok := agent.AbortReason(ctx); !ok || cause != "shutdown" {
		t.Fatalf("cause=%q ok=%v, want shutdown", cause, ok)
	}
}
