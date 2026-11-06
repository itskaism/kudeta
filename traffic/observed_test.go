// SPDX-License-Identifier: AGPL-3.0-or-later
package traffic

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
	"time"
)

func observedFixture(t *testing.T, retestID int64, body string) (string, ObservedRecord) {
	t.Helper()
	tr, _ := openTraffic(t)
	now := time.Now()
	id, err := tr.RecordObserved(ObservedExchange{
		Method: "POST", URL: "https://lab.local/api/item?id=1", Status: 500,
		RequestHeaders:  http.Header{"Content-Type": {"text/plain"}},
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}, "Set-Cookie": {"a=b", "c=d"}},
		RequestBody:     []byte("REQ"), ResponseBody: []byte(body), CapturedAt: now,
	}, ExchangeSource{TaskID: 7, IntentID: 3, RetestID: retestID, CapturedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := tr.ObservedExchange(t.Context(), retestID, id)
	if err != nil {
		t.Fatal(err)
	}
	return id, *rec
}

func TestRecordObservedKeepsAttributionAndHashes(t *testing.T) {
	_, rec := observedFixture(t, 41, "ERROR")
	if rec.TaskID != 7 || rec.IntentID != 3 || rec.RetestID != 41 || rec.Status != 500 {
		t.Fatalf("record=%+v", rec)
	}
	sum := sha256.Sum256([]byte("ERROR"))
	if rec.RespHash != hex.EncodeToString(sum[:]) || rec.RespLen != 5 {
		t.Fatalf("hash=%s len=%d", rec.RespHash, rec.RespLen)
	}
	if !rec.CapturedAt.After(time.Now().Add(-time.Minute)) {
		t.Fatalf("bad captured time %v", rec.CapturedAt)
	}
}

func TestObservedListIsScopedToRetest(t *testing.T) {
	tr, _ := openTraffic(t)
	now := time.Now()
	for _, id := range []int64{1, 2, 1} {
		if _, err := tr.RecordObserved(ObservedExchange{
			Method: "GET", URL: "https://lab.local/x", Status: 200, CapturedAt: now,
			ResponseBody: []byte("x"),
		}, ExchangeSource{TaskID: 5, RetestID: id, CapturedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	one, err := tr.ObservedExchanges(t.Context(), 1, time.Time{}, 10)
	if err != nil || len(one) != 2 {
		t.Fatalf("retest 1 = %d err=%v", len(one), err)
	}
	two, err := tr.ObservedExchanges(t.Context(), 2, time.Time{}, 10)
	if err != nil || len(two) != 1 {
		t.Fatalf("retest 2 = %d err=%v", len(two), err)
	}
	none, err := tr.ObservedExchanges(t.Context(), 3, time.Time{}, 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("retest 3 = %d err=%v", len(none), err)
	}
	if _, err := tr.ObservedExchange(t.Context(), 2, one[0].ID); err == nil {
		t.Fatal("cross-retest id resolved")
	}
	// Future captures are filtered by the since bound.
	if got, err := tr.ObservedExchanges(t.Context(), 1, time.Now().Add(time.Minute), 10); err != nil || len(got) != 0 {
		t.Fatalf("since filter len=%d err=%v", len(got), err)
	}
}

func TestRecordObservedValidationAndTruncationFlag(t *testing.T) {
	tr, _ := openTraffic(t)
	for _, tc := range []struct {
		in  ObservedExchange
		src ExchangeSource
	}{
		{ObservedExchange{Method: "GET", URL: "", Status: 200}, ExchangeSource{TaskID: 1, RetestID: 1}},
		{ObservedExchange{Method: "", URL: "https://lab.local/", Status: 200}, ExchangeSource{TaskID: 1, RetestID: 1}},
		{ObservedExchange{Method: "GET", URL: "https://lab.local/", Status: 200}, ExchangeSource{RetestID: 1}},
	} {
		if _, err := tr.RecordObserved(tc.in, tc.src); err == nil {
			t.Fatalf("accepted %+v %+v", tc.in, tc.src)
		}
	}
	id, err := tr.RecordObserved(ObservedExchange{
		Method: "GET", URL: "https://lab.local/", Status: 200,
		ResponseBody: []byte("abcdef"), ResponseTruncated: true,
	}, ExchangeSource{TaskID: 1, RetestID: 1, ResponseTruncated: true})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := tr.ObservedExchange(t.Context(), 1, id)
	if err != nil || !rec.ResponseTruncated {
		t.Fatalf("truncated flag: %+v %v", rec, err)
	}
}
