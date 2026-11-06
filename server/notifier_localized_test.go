// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// Delivery reasons are echoed in the delivery history; they stay Korean.

func TestNotifierDeliveryReasonsLocalized(t *testing.T) {
	reasons := map[string]string{
		"kindUnregistered":     fmt.Sprintf(errDeliveryChannelKindUnregistered, "webhook"),
		"snapshotUnrenderable": errDeliverySnapshotUnrenderable,
		"lengthCapped":         fmt.Sprintf(errDeliveryChannelLengthCapped, 3),
		"noDeliveredCount":     fmt.Sprintf(errDeliveryNoDeliveredCount, 0),
		"retryExhausted":       fmt.Sprintf(errDeliveryRetryExhausted, db.MaxNotifyAttempts, errors.New("boom")),
		"snapshotEmpty":        fmt.Sprintf(errDeliverySnapshotEmpty, 7),
		"snapshotParse":        fmt.Errorf(errDeliverySnapshotParse, 9, errors.New("unexpected end of JSON input")).Error(),
		"batchUnparseable":     fmt.Sprintf(errDeliveryBatchAllUnparseable, 2),
	}
	for label, msg := range reasons {
		assertKoreanError(t, label, msg)
	}
}

func TestParseSnapshotErrorsAreLocalized(t *testing.T) {
	if _, err := parseSnapshot(&db.NotificationDelivery{ID: 7}); err == nil {
		t.Fatal("empty snapshot should fail")
	} else {
		assertKoreanError(t, "empty", err.Error())
		if !strings.Contains(err.Error(), "7") {
			t.Fatalf("delivery id missing from %q", err.Error())
		}
	}
	if _, err := parseSnapshot(&db.NotificationDelivery{ID: 9, Snapshot: []byte("{bad")}); err == nil {
		t.Fatal("malformed snapshot should fail")
	} else {
		assertKoreanError(t, "malformed", err.Error())
	}
}

func TestRenderBatchAllUnparseableIsLocalized(t *testing.T) {
	n := &Notifier{}
	_, _, err := n.renderBatch(context.Background(), []*db.NotificationDelivery{{ID: 1}, {ID: 2}}, "", 30)
	if err == nil {
		t.Fatal("all-unparseable batch should fail")
	}
	assertKoreanError(t, "all-unparseable", err.Error())
}
