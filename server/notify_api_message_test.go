// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http/httptest"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestNotifyChannelLookupErrorMapsNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	notifyChannelLookupErr(rec, db.ErrNotificationChannelNotFound)
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
	}
	decodeErrorField(t, rec.Body.Bytes())
}

func TestNotifyTestMessageIsLinked(t *testing.T) {
	const base = "https://kudeta.example.test"
	msg := notifyTestMessage(base)
	if len(msg.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(msg.Items))
	}
	item := msg.Items[0]
	if msg.HomeURL != base || item.DetailURL != base {
		t.Fatalf("links lost: HomeURL=%q DetailURL=%q, want %q", msg.HomeURL, item.DetailURL, base)
	}
}
