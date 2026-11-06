// SPDX-License-Identifier: AGPL-3.0-or-later
// Work-control actions and worker-message request-id validation.

package server

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The human-message path now resumes through the durable agent mailbox
// (SendRuntimeMessage resume=true), and pause goes through the plain "pause"
// action. ControlWork must therefore reject the retired "intervene" verb loudly
// instead of succeeding as a no-op for a caller that was not migrated.
func TestControlWorkRejectsRemovedInterveneAction(t *testing.T) {
	e := NewEngine(nil)
	err := e.ControlWork(context.Background(), 1, "intervene")
	if err == nil || !containsUnsupported(err) {
		t.Fatalf("intervene should be unsupported, got %v", err)
	}
}

// Controlling an intent with no registered work is a conflict: the message
// handler can lose the race against a run finishing between its read and the
// control request, and must not panic or report success.
func TestControlWorkConflictsWhenNoWorkRegistered(t *testing.T) {
	e := NewEngine(nil)
	err := e.ControlWork(context.Background(), 42, "pause")
	if !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("pause with no work = %v, want errWorkControlConflict", err)
	}
}

// The request id doubles as the idempotency token, so its accepted charset is
// pinned: client UUIDs pass and anything injection-shaped is refused.
func TestValidWorkerMessageRequestIDCharset(t *testing.T) {
	ok := []string{"worker-message-abc123", "a.b:c_d-1", "550e8400-e29b-41d4-a716-446655440000"}
	for _, id := range ok {
		if !validWorkerMessageRequestID(id) {
			t.Errorf("id %q should be valid", id)
		}
	}
	bad := []string{"", "has space", "emoji😀", "slash/here", string(make([]byte, 129))}
	for _, id := range bad {
		if validWorkerMessageRequestID(id) {
			t.Errorf("id %q should be rejected", id)
		}
	}
}

func containsUnsupported(err error) bool {
	return err != nil && !errors.Is(err, errWorkControlConflict) &&
		strings.Contains(err.Error(), "unsupported work action")
}
