// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestParseSnapshotRejectsInvalidPayload(t *testing.T) {
	if _, err := parseSnapshot(&db.NotificationDelivery{ID: 7}); err == nil {
		t.Fatal("empty snapshot should fail")
	} else {
		if !strings.Contains(err.Error(), "7") {
			t.Fatalf("delivery id missing from %q", err.Error())
		}
	}
	if _, err := parseSnapshot(&db.NotificationDelivery{ID: 9, Snapshot: []byte("{bad")}); err == nil {
		t.Fatal("malformed snapshot should fail")
	}
}

func TestRenderBatchRejectsUnparseableSnapshots(t *testing.T) {
	n := &Notifier{}
	_, _, err := n.renderBatch(context.Background(), []*db.NotificationDelivery{{ID: 1}, {ID: 2}}, "", 30)
	if err == nil {
		t.Fatal("all-unparseable batch should fail")
	}
}
