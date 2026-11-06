// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// Notification responses are rendered verbatim in the settings UI, so the
// constants and the test message stay Korean.

func TestNotifyResponseConstantsLocalized(t *testing.T) {
	cases := map[string]string{
		"badJSON":          notifyErrBadJSON,
		"kindInvalid":      fmt.Sprintf(notifyErrKindInvalidFmt, "email / webhook"),
		"nameMissing":      notifyErrNameMissing,
		"nameEmpty":        notifyErrNameEmpty,
		"modeInvalid":      notifyErrModeInvalid,
		"rateNegative":     notifyErrRateNegative,
		"channelID":        notifyErrChannelID,
		"kindUnregistered": fmt.Sprintf(notifyErrKindUnregFmt, "bogus"),
		"deliveryID":       notifyErrDeliveryID,
		"channelNotFound":  notifyErrChannelNotFound,
		"testName":         notifyTestName,
		"testClass":        notifyTestClass,
		"testSummary":      notifyTestSummary,
	}
	for label, msg := range cases {
		assertKoreanError(t, label, msg)
	}
}

func TestNotifyChannelLookupErrorMapsNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	notifyChannelLookupErr(rec, db.ErrNotificationChannelNotFound)
	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
	}
	got := decodeErrorField(t, rec.Body.Bytes())
	if got != notifyErrChannelNotFound {
		t.Fatalf("error = %q, want %q", got, notifyErrChannelNotFound)
	}
	assertKoreanError(t, "channel_not_found", got)
}

func TestNotifyTestMessageIsLocalizedAndLinked(t *testing.T) {
	const base = "https://kudeta.example.test"
	msg := notifyTestMessage(base)
	if len(msg.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(msg.Items))
	}
	item := msg.Items[0]
	assertKoreanError(t, "test.name", item.Name)
	assertKoreanError(t, "test.class", item.VulnClass)
	assertKoreanError(t, "test.summary", item.Summary)
	if msg.HomeURL != base || item.DetailURL != base {
		t.Fatalf("links lost: HomeURL=%q DetailURL=%q, want %q", msg.HomeURL, item.DetailURL, base)
	}
}
