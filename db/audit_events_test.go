// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"strings"
	"testing"
)

func TestAuditEventsRecordAndList(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()

	if err := d.RecordAuditEvent(ctx, "alice", "emergency_stop.activated", "system", "global", map[string]any{"reason": "drill"}); err != nil {
		t.Fatalf("RecordAuditEvent 1: %v", err)
	}
	if err := d.RecordAuditEvent(ctx, "alice", "traffic.har_exported", "traffic", "42", map[string]any{"entries": 5}); err != nil {
		t.Fatalf("RecordAuditEvent 2: %v", err)
	}

	all, total, err := d.ListAuditEvents(ctx, "", 20, 0)
	if err != nil {
		t.Fatalf("ListAuditEvents all: %v", err)
	}
	if total < 2 || len(all) < 2 {
		t.Fatalf("expected >=2 audit events, got total=%d len=%d", total, len(all))
	}

	filtered, fTotal, err := d.ListAuditEvents(ctx, "emergency_stop", 20, 0)
	if err != nil {
		t.Fatalf("ListAuditEvents filtered: %v", err)
	}
	if fTotal < 1 || len(filtered) < 1 || !strings.Contains(filtered[0].Action, "emergency_stop") {
		t.Fatalf("unexpected filtered audit events: total=%d items=%+v", fTotal, filtered)
	}
}
