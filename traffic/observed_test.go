// SPDX-License-Identifier: AGPL-3.0-or-later
package traffic

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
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

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zlibBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func rawFlateBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRecordObservedDecompressesGzipAndDeflateForFTS(t *testing.T) {
	tr, _ := openTraffic(t)
	now := time.Now()

	t.Run("gzip JSON indexed in ex_fts while preserving Content-Encoding header", func(t *testing.T) {
		plain := []byte(`{"status":"ok","needle":"gzip_observed_secret_marker_991"}`)
		id, err := tr.RecordObserved(ObservedExchange{
			Method: "GET", URL: "https://lab.local/api/users/42", Status: 200,
			ResponseHeaders: http.Header{
				"Content-Type":     {"application/json"},
				"Content-Encoding": {"gzip"},
			},
			ResponseBody: gzipBytes(t, plain),
			CapturedAt:   now,
		}, ExchangeSource{TaskID: 9, RetestID: 1, CapturedAt: now})
		if err != nil {
			t.Fatal(err)
		}

		var respHead string
		var respBody []byte
		if err := tr.DB().QueryRow(`SELECT resp_head, resp_body FROM exchange_bodies WHERE id=?`, id).Scan(&respHead, &respBody); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.ToLower(respHead), "content-encoding: gzip") {
			t.Fatalf("original Content-Encoding header lost:\n%s", respHead)
		}
		if string(respBody) != string(plain) {
			t.Fatalf("stored body=%q, want decompressed %q", string(respBody), string(plain))
		}

		var ftsHits int
		if err := tr.DB().QueryRow(`SELECT COUNT(*) FROM ex_fts WHERE ex_fts MATCH ?`, `"gzip_observed_secret_marker_991"`).Scan(&ftsHits); err != nil {
			t.Fatal(err)
		}
		if ftsHits != 1 {
			t.Fatalf("ex_fts hits=%d, want 1", ftsHits)
		}
	})

	t.Run("zlib and raw deflate HTML indexed in ex_fts", func(t *testing.T) {
		zlibPlain := []byte(`<html><body>zlib_marker_alpha_772</body></html>`)
		if _, err := tr.RecordObserved(ObservedExchange{
			Method: "GET", URL: "https://lab.local/z", Status: 200,
			ResponseHeaders: http.Header{"Content-Type": {"text/html"}, "Content-Encoding": {"deflate"}},
			ResponseBody:    zlibBytes(t, zlibPlain),
			CapturedAt:      now,
		}, ExchangeSource{TaskID: 9, CapturedAt: now}); err != nil {
			t.Fatal(err)
		}

		rawPlain := []byte(`<html><body>rawflate_marker_beta_883</body></html>`)
		if _, err := tr.RecordObserved(ObservedExchange{
			Method: "GET", URL: "https://lab.local/f", Status: 200,
			ResponseHeaders: http.Header{"Content-Type": {"text/html"}, "Content-Encoding": {"deflate"}},
			ResponseBody:    rawFlateBytes(t, rawPlain),
			CapturedAt:      now,
		}, ExchangeSource{TaskID: 9, CapturedAt: now}); err != nil {
			t.Fatal(err)
		}

		for _, needle := range []string{`"zlib_marker_alpha_772"`, `"rawflate_marker_beta_883"`} {
			var hits int
			if err := tr.DB().QueryRow(`SELECT COUNT(*) FROM ex_fts WHERE ex_fts MATCH ?`, needle).Scan(&hits); err != nil {
				t.Fatal(err)
			}
			if hits != 1 {
				t.Fatalf("ex_fts hits for %s = %d, want 1", needle, hits)
			}
		}
	})

	t.Run("malformed gzip falls back cleanly to raw bytes", func(t *testing.T) {
		malformed := []byte("not-valid-gzip-payload")
		id, err := tr.RecordObserved(ObservedExchange{
			Method: "GET", URL: "https://lab.local/bad-gzip", Status: 200,
			ResponseHeaders: http.Header{"Content-Type": {"text/plain"}, "Content-Encoding": {"gzip"}},
			ResponseBody:    malformed,
			CapturedAt:      now,
		}, ExchangeSource{TaskID: 9, CapturedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		var respBody []byte
		if err := tr.DB().QueryRow(`SELECT resp_body FROM exchange_bodies WHERE id=?`, id).Scan(&respBody); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(respBody, malformed) {
			t.Fatalf("malformed fallback stored %q, want %q", respBody, malformed)
		}
	})

	t.Run("gzip decompression strictly capped at 10 MiB", func(t *testing.T) {
		huge := bytes.Repeat([]byte("A"), maxObservedDecompressBytes+512*1024)
		compressed := gzipBytes(t, huge)
		decoded := decodeObservedBody(compressed, http.Header{"Content-Encoding": {"gzip"}})
		if len(decoded) != maxObservedDecompressBytes {
			t.Fatalf("decompressed len=%d, want capped %d", len(decoded), maxObservedDecompressBytes)
		}
	})
}

func TestRecordObservedURLTemplateMatchesProxy(t *testing.T) {
	tr, _ := openTraffic(t)
	now := time.Now()
	id, err := tr.RecordObserved(ObservedExchange{
		Method: "GET",
		URL:    "https://lab.local/api/users/12345/orders/550e8400-e29b-41d4-a716-446655440000?page=2&sort=asc",
		Status: 200,
		ResponseBody: []byte("ok"),
		CapturedAt:   now,
	}, ExchangeSource{TaskID: 10, CapturedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	var tmpl string
	if err := tr.DB().QueryRow(`SELECT url_template FROM exchanges WHERE id=?`, id).Scan(&tmpl); err != nil {
		t.Fatal(err)
	}
	want := "/api/users/{id}/orders/{uuid}"
	if tmpl != want {
		t.Fatalf("url_template=%q, want %q", tmpl, want)
	}
}
