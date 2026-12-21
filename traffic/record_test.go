// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRecordKeepsBodiesInIndex is the core storage contract: nothing is written
// to a per-request directory and the raw text is served from SQLite.
func TestRecordKeepsBodiesInIndex(t *testing.T) {
	tr, dir := openTraffic(t)
	tr.record(newFlow("api.example.com", "POST", "/v1/login",
		[]byte(`{"user":"admin","password":"P@ssw0rd"}`),
		[]byte(`{"token":"abc123","note":"internal test account"}`)))

	if _, err := os.Stat(filepath.Join(dir, "api.example.com")); !os.IsNotExist(err) {
		t.Fatalf("record created a host directory: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "_") {
			t.Fatalf("unexpected non-internal entry %q", entry.Name())
		}
	}

	request, response, err := tr.Get(onlyExchangeID(t, tr))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"POST /v1/login HTTP/1.1", "Host: api.example.com", `"password":"P@ssw0rd"`} {
		if !strings.Contains(request, want) {
			t.Fatalf("request missing %q:\n%s", want, request)
		}
	}
	for _, want := range []string{"HTTP 200", `"token":"abc123"`, "internal test account"} {
		if !strings.Contains(response, want) {
			t.Fatalf("response missing %q:\n%s", want, response)
		}
	}

	// The id carries the capture second and a wrapping sequence.
	id := onlyExchangeID(t, tr)
	if _, err := fmt.Sscanf(id, "%d-", new(int64)); err != nil {
		t.Fatalf("id %q is not <seconds>-<sequence>", id)
	}
}

func TestRecordWorksWithoutFullTextIndex(t *testing.T) {
	tr, _ := openTraffic(t)
	if _, err := tr.DB().Exec(`DROP TABLE ex_fts`); err != nil {
		t.Fatal(err)
	}
	tr.fts = false
	tr.record(newFlow("plain.example.com", "GET", "/x", nil, []byte("body text")))
	_, response, err := tr.Get(onlyExchangeID(t, tr))
	if err != nil || !strings.Contains(response, "body text") {
		t.Fatalf("response=%q err=%v", response, err)
	}
}

// TestFullTextSearchMatchesBodies covers arbitrary substrings and multi-word
// phrases across both directions.
func TestFullTextSearchMatchesBodies(t *testing.T) {
	tr, _ := openTraffic(t)
	if !tr.fts {
		t.Skip("driver has no FTS5")
	}
	const host = "api.example.com"
	tr.record(newFlow(host, "POST", "/v1/login",
		[]byte(`{"user":"admin","password":"P@ssw0rd"}`),
		[]byte(`{"token":"abc123","note":"internal test account"}`)))
	tr.record(newFlow(host, "GET", "/v1/health", nil, []byte(`{"status":"ok"}`)))

	hits := func(term string) int {
		t.Helper()
		rows, err := tr.query(host, "", term, 0, 10)
		if err != nil {
			t.Fatalf("body search %q: %v", term, err)
		}
		return len(rows)
	}
	if n := hits("password"); n != 1 {
		t.Fatalf("password hit %d rows", n)
	}
	if n := hits("ssw0r"); n != 1 {
		t.Fatalf("substring ssw0r hit %d rows", n)
	}
	if n := hits("internal test"); n != 1 {
		t.Fatalf("phrase hit %d rows", n)
	}
	if n := hits("nonexistent-marker"); n != 0 {
		t.Fatalf("unrelated keyword hit %d rows", n)
	}
	if _, err := tr.query(host, "", "ab", 0, 10); err == nil {
		t.Fatal("two-character keyword must error explicitly")
	}
	// FTS operators inside the term are matched literally.
	if n := hits(`{"status":"ok"}`); n != 1 {
		t.Fatalf("punctuated term hit %d rows", n)
	}
}

// TestLargeBodySpillsButStaysSearchable checks both halves of the spill: only a
// preview stays inline, content within maxIndexBody is searchable in FTS, and
// content past maxIndexBody lives in the full blob without bloating the index.
func TestLargeBodySpillsButStaysSearchable(t *testing.T) {
	tr, dir := openTraffic(t)
	if !tr.fts {
		t.Skip("driver has no FTS5")
	}
	const host = "dump.example.com"
	const midMarker = "DB_PASSWORD=hunter2"
	const tailMarker = "TAIL_BEYOND_INDEX_CAP_991"
	headPad := strings.Repeat("-- MySQL dump\n", (blobPreview*2)/14+1)
	midPad := strings.Repeat("-- MySQL dump\n", maxIndexBody/14+1000)
	big := []byte(headPad + midMarker + "\n" + midPad + tailMarker)
	if len(big) <= maxInlineBody+blobPreview {
		t.Fatalf("test body too small: %d", len(big))
	}
	tr.record(newFlow(host, "GET", "/backup.sql", nil, big, withResponseType("application/sql")))

	var hash string
	if err := tr.DB().QueryRow(`SELECT resp_blob FROM exchange_bodies`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if len(hash) != 64 {
		t.Fatalf("resp_blob=%q", hash)
	}
	blob := filepath.Join(dir, "_blobs", "sha256", hash[:2], hash+".bin")
	st, err := os.Stat(blob)
	if err != nil {
		t.Fatalf("blob not in single-level bucket: %v", err)
	}
	if st.Size() != int64(len(big)) {
		t.Fatalf("blob size %d, want %d", st.Size(), len(big))
	}
	if refs := countRows(t, tr, `SELECT COUNT(*) FROM blob_refs WHERE hash=?`, hash); refs != 1 {
		t.Fatalf("blob_refs=%d", refs)
	}

	_, response, err := tr.Get(onlyExchangeID(t, tr))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(response, "-- MySQL dump") {
		t.Fatalf("preview missing:\n%s", clip(response, 200))
	}
	if !strings.Contains(response, "@blob sha256:"+hash) {
		t.Fatalf("blob pointer missing:\n%s", clip(response, 200))
	}
	if strings.Contains(response, midMarker) || strings.Contains(response, tailMarker) {
		t.Fatal("preview leaked content past blobPreview")
	}
	if len(response) > blobPreview*2 {
		t.Fatalf("inline content %d bytes exceeds the preview cap", len(response))
	}
	if rows, err := tr.query(host, "", midMarker, 0, 10); err != nil || len(rows) != 1 {
		t.Fatalf("indexed spilled keyword rows=%d err=%v", len(rows), err)
	}
	if rows, err := tr.query(host, "", tailMarker, 0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("tail beyond maxIndexBody unexpectedly indexed: rows=%d err=%v", len(rows), err)
	}
	data, total, err := tr.BlobRange(hash, int64(len(big)-len(tailMarker)), 100)
	if err != nil || total != int64(len(big)) || string(data) != tailMarker {
		t.Fatalf("BlobRange data=%q total=%d err=%v", data, total, err)
	}
}

func TestStaticAssetFTSCap(t *testing.T) {
	tr, _ := openTraffic(t)
	if !tr.fts {
		t.Skip("driver has no FTS5")
	}
	cases := []struct {
		path        string
		contentType string
	}{
		{"/static/app.bundle.js", "application/javascript"},
		{"/static/main.css", "text/css"},
		{"/static/app.js.map", "application/json"},
		{"/static/icon.svg", "text/xml"},
	}
	for i, tc := range cases {
		headMarker := fmt.Sprintf("HEAD_ASSET_MARKER_%d", i)
		farMarker := fmt.Sprintf("FAR_ASSET_MARKER_%d", i)
		body := []byte(headMarker + strings.Repeat("x", staticAssetIndexBody+2048) + farMarker)
		tr.record(newFlow("assets.example.com", "GET", tc.path, nil, body, withResponseType(tc.contentType)))

		if rows, err := tr.query("assets.example.com", "", headMarker, 0, 10); err != nil || len(rows) != 1 {
			t.Fatalf("%s head marker rows=%d err=%v, want 1", tc.path, len(rows), err)
		}
		if rows, err := tr.query("assets.example.com", "", farMarker, 0, 10); err != nil || len(rows) != 0 {
			t.Fatalf("%s far marker past 32KiB entered FTS: rows=%d err=%v", tc.path, len(rows), err)
		}
	}

	// Non-asset responses still index past 32KiB (up to maxIndexBody).
	jsonFarMarker := "JSON_MARKER_777"
	jsonBody := []byte(strings.Repeat("a", staticAssetIndexBody+4096) + jsonFarMarker)
	tr.record(newFlow("assets.example.com", "GET", "/api/data.json", nil, jsonBody, withResponseType("application/json")))
	if rows, err := tr.query("assets.example.com", "", jsonFarMarker, 0, 10); err != nil || len(rows) != 1 {
		t.Fatalf("API marker past 32KiB rows=%d err=%v, want 1", len(rows), err)
	}
}

func TestToolsAreConcurrencySafe(t *testing.T) {
	tr, _ := openTraffic(t)
	for _, tool := range tr.Tools() {
		if !tool.IsConcurrencySafe(json.RawMessage(`{}`)) {
			t.Errorf("tool %s is not marked concurrency-safe", tool.Name())
		}
	}
}

func TestSpillConcurrentLargeBodiesAtomic(t *testing.T) {
	tr, dir := openTraffic(t)
	body := []byte(strings.Repeat("ATOMIC_SPILL_PAYLOAD_", maxInlineBody/20+100))
	const workers = 16
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			tr.record(newFlow("spill.example.com", "GET", fmt.Sprintf("/item/%d", i), nil, body, withResponseType("text/plain")))
		})
	}
	wg.Wait()
	if exchanges := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); exchanges != workers {
		t.Fatalf("exchanges=%d, want %d", exchanges, workers)
	}
	if files := countFiles(t, filepath.Join(dir, "_blobs", "sha256")); files != 1 {
		t.Fatalf("blob files=%d, want 1 (no stray temp files)", files)
	}
	var hash string
	if err := tr.DB().QueryRow(`SELECT DISTINCT resp_blob FROM exchange_bodies`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	got, total, err := tr.BlobRange(hash, 0, int64(len(body)))
	if err != nil || total != int64(len(body)) || string(got) != string(body) {
		t.Fatalf("spilled blob corrupted: len=%d total=%d err=%v", len(got), total, err)
	}
}

func TestIdenticalBodiesShareOneBlob(t *testing.T) {
	tr, _ := openTraffic(t)
	body := []byte(strings.Repeat("D", maxInlineBody+10))
	tr.record(newFlow("a.example.com", "GET", "/1", nil, body, withResponseType("application/sql")))
	tr.record(newFlow("a.example.com", "GET", "/2", nil, body, withResponseType("application/sql")))
	if hashes := countRows(t, tr, `SELECT COUNT(DISTINCT resp_blob) FROM exchange_bodies`); hashes != 1 {
		t.Fatalf("distinct blobs=%d, want 1", hashes)
	}
	if files := countFiles(t, filepath.Join(tr.dir, "_blobs", "sha256")); files != 1 {
		t.Fatalf("blob files=%d, want 1", files)
	}
}

func TestBinaryBodyStaysOutOfIndex(t *testing.T) {
	tr, _ := openTraffic(t)
	if !tr.fts {
		t.Skip("driver has no FTS5")
	}
	const host = "cdn.example.com"
	const marker = "SECRETINIMAGE"
	png := append([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00},
		[]byte(strings.Repeat("x", maxInlineBody)+marker)...)
	tr.record(newFlow(host, "GET", "/logo.png", nil, png, withResponseType("image/png")))

	if rows, err := tr.query(host, "", marker, 0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("binary body entered the index: rows=%d err=%v", len(rows), err)
	}
	_, response, err := tr.Get(onlyExchangeID(t, tr))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(response, "[binary image/png") || !strings.Contains(response, "magic=89504e47") {
		t.Fatalf("binary tag missing:\n%s", clip(response, 200))
	}
}

func TestGetFallsBackToLegacyTree(t *testing.T) {
	tr, dir := openTraffic(t)
	rel := writeLegacyExchange(t, tr, dir, "1-0001", "old.example.com", "legacy body")
	request, response, err := tr.Get("1-0001")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(request, "Host: old.example.com") {
		t.Fatalf("legacy request=%q", request)
	}
	if !strings.Contains(response, "legacy body") {
		t.Fatalf("legacy response=%q", response)
	}
	if rel != "old.example.com/GET/1-0001" {
		t.Fatalf("legacy relative path=%q", rel)
	}
}

func TestGetMissingBodyRecord(t *testing.T) {
	tr, _ := openTraffic(t)
	insertRow(t, tr, "hollow", "hollow.example.com", "", "text/plain")
	if _, _, err := tr.Get("hollow"); err == nil || !strings.Contains(err.Error(), "no body record") {
		t.Fatalf("err=%v", err)
	}
	if _, _, err := tr.Get("nope"); err == nil {
		t.Fatal("unknown id must error")
	}
}

func TestPageSearchesBodies(t *testing.T) {
	tr, _ := openTraffic(t)
	if !tr.fts {
		t.Skip("driver has no FTS5")
	}
	tr.record(newFlow("api.example.com", "POST", "/v1/login", nil, []byte(`{"error":"invalid credentials"}`)))
	tr.record(newFlow("api.example.com", "GET", "/v1/health", nil, []byte(`{"status":"ok"}`)))

	rows, total, err := tr.Page(PageQuery{Query: "invalid credentials", RespMin: -1, RespMax: -1}, 0, 100)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("body query total=%d rows=%d err=%v", total, len(rows), err)
	}
	if _, total, err := tr.Page(PageQuery{Query: "health", RespMin: -1, RespMax: -1}, 0, 100); err != nil || total != 1 {
		t.Fatalf("metadata query total=%d err=%v", total, err)
	}
	if _, total, err := tr.Page(PageQuery{Body: "invalid", RespMin: -1, RespMax: -1}, 0, 100); err != nil || total != 1 {
		t.Fatalf("content box total=%d err=%v", total, err)
	}
	// Too-short content-box terms are skipped rather than guessed at.
	if _, total, err := tr.Page(PageQuery{Body: "ok", RespMin: -1, RespMax: -1}, 0, 100); err != nil || total != 2 {
		t.Fatalf("short content term total=%d err=%v", total, err)
	}
}

func TestPageFiltersAndSort(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.record(newFlow("api.example.com", "GET", "/api/users", nil, make([]byte, 10), withStatus(200)))
	tr.record(newFlow("api.example.com", "GET", "/api/admin", nil, make([]byte, 100), withStatus(404)))
	tr.record(newFlow("api.example.com", "GET", "/api/users/1", nil, make([]byte, 50), withStatus(500)))

	if rows, _, err := tr.Page(PageQuery{Status: "4xx", RespMin: -1, RespMax: -1}, 0, 100); err != nil || len(rows) != 1 || rows[0].Status != 404 {
		t.Fatalf("4xx rows=%d err=%v", len(rows), err)
	}
	if rows, _, err := tr.Page(PageQuery{Status: "500", RespMin: -1, RespMax: -1}, 0, 100); err != nil || len(rows) != 1 || rows[0].Status != 500 {
		t.Fatalf("500 rows=%d err=%v", len(rows), err)
	}
	if rows, _, err := tr.Page(PageQuery{RespMin: 60, RespMax: -1}, 0, 100); err != nil || len(rows) != 1 || rows[0].RespLen != 100 {
		t.Fatalf("resp_min rows=%d err=%v", len(rows), err)
	}
	if rows, _, err := tr.Page(PageQuery{Path: "/api/admin", RespMin: -1, RespMax: -1}, 0, 100); err != nil || len(rows) != 1 || rows[0].Status != 404 {
		t.Fatalf("path rows=%d err=%v", len(rows), err)
	}
	if rows, _, err := tr.Page(PageQuery{Host: "api.", Method: "get", RespMin: -1, RespMax: -1}, 0, 100); err != nil || len(rows) != 3 {
		t.Fatalf("host/method rows=%d err=%v", len(rows), err)
	}
	ascending, _, err := tr.Page(PageQuery{RespMin: -1, RespMax: -1, Sort: "resp_len", Order: "asc"}, 0, 100)
	if err != nil || len(ascending) != 3 || ascending[0].RespLen != 10 || ascending[2].RespLen != 100 {
		t.Fatalf("ascending order wrong: %+v err=%v", ascending, err)
	}
	descending, _, err := tr.Page(PageQuery{RespMin: -1, RespMax: -1, Sort: "resp_len", Order: "desc"}, 0, 100)
	if err != nil || len(descending) != 3 || descending[0].RespLen != 100 || descending[2].RespLen != 10 {
		t.Fatalf("descending order wrong: %+v err=%v", descending, err)
	}
	// A page beyond the end still reports the total.
	rows, total, err := tr.Page(PageQuery{RespMin: -1, RespMax: -1}, 1, 2)
	if err != nil || len(rows) != 1 || total != 3 {
		t.Fatalf("paging rows=%d total=%d err=%v", len(rows), total, err)
	}
	// Unknown sort columns fall back to ts.
	if _, _, err := tr.Page(PageQuery{Sort: "host; DROP TABLE exchanges", RespMin: -1, RespMax: -1}, 0, 10); err != nil {
		t.Fatal(err)
	}
}

func TestSearch(t *testing.T) {
	tr, _ := openTraffic(t)
	for i := range 5 {
		tr.record(newFlow("search.example.com", "GET", fmt.Sprintf("/x/%d", i), nil, nil))
	}
	rows, err := tr.Search("search.example.com", 0, 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if rows[0].TS < rows[1].TS {
		t.Fatal("search must be newest first")
	}
	page, err := tr.Search("search.example.com", 2, 2)
	if err != nil || len(page) != 1 {
		t.Fatalf("second page rows=%d err=%v", len(page), err)
	}
	if all, _ := tr.Search("", 0, 100); len(all) != 5 {
		t.Fatalf("unfiltered rows=%d", len(all))
	}
}

func TestQueryHostPortAndURLForms(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.record(newFlow("api.example.com:8082", "GET", "/admin", nil, []byte("8082")))
	tr.record(newFlow("api.example.com:8088", "GET", "/admin", nil, []byte("8088")))
	tr.record(newFlow("[2001:db8::1]:8443", "GET", "/admin", nil, []byte("8443")))

	for _, tc := range []struct {
		name string
		host string
		want int
	}{
		{name: "bare host", host: "api.example.com", want: 2},
		{name: "host and port", host: "api.example.com:8082", want: 1},
		{name: "full URL", host: "http://api.example.com:8088/admin", want: 1},
		{name: "IPv6 host and port", host: "[2001:db8::1]:8443", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := tr.query(tc.host, "", "", 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != tc.want {
				t.Fatalf("query(%q)=%d rows, want %d", tc.host, len(rows), tc.want)
			}
		})
	}
	if rows, err := tr.query("api.example.com:8082", "admin", "", 0, 10); err != nil || len(rows) != 1 {
		t.Fatalf("contains rows=%d err=%v", len(rows), err)
	}
	if rows, _ := tr.query("api.example.com:8082", "nomatch", "", 0, 10); len(rows) != 0 {
		t.Fatalf("unmatched contains rows=%d", len(rows))
	}
}

func TestQueryLimitClamp(t *testing.T) {
	tr, _ := openTraffic(t)
	for i := range 15 {
		tr.record(newFlow("limit.example.com", "GET", fmt.Sprintf("/%d", i), nil, nil))
	}
	if rows, err := tr.query("limit.example.com", "", "", 0, 0); err != nil || len(rows) != 3 {
		t.Fatalf("default limit rows=%d err=%v", len(rows), err)
	}
	if rows, err := tr.query("limit.example.com", "", "", 0, 50); err != nil || len(rows) != 10 {
		t.Fatalf("capped limit rows=%d err=%v", len(rows), err)
	}
	// An empty host skips the host filter entirely.
	if rows, err := tr.query("", "", "", 0, 0); err != nil || len(rows) != 3 {
		t.Fatalf("unfiltered rows=%d err=%v", len(rows), err)
	}
}

func TestNormalizeSearchHost(t *testing.T) {
	for _, tc := range []struct{ raw, host, port string }{
		{raw: "API.Example.com", host: "api.example.com"},
		{raw: "api.example.com:8088", host: "api.example.com", port: "8088"},
		{raw: "https://[2001:db8::1]:8443/path", host: "2001:db8::1", port: "8443"},
		{raw: "[2001:db8::1]", host: "2001:db8::1"},
	} {
		host, port, err := normalizeSearchHost(tc.raw)
		if err != nil || host != tc.host || port != tc.port {
			t.Fatalf("normalizeSearchHost(%q)=(%q,%q,%v), want (%q,%q)", tc.raw, host, port, err, tc.host, tc.port)
		}
	}
	for _, raw := range []string{"", "api.example.com:0", "api.example.com:70000", "api.example.com:abc"} {
		if _, _, err := normalizeSearchHost(raw); err == nil {
			t.Fatalf("normalizeSearchHost(%q) accepted", raw)
		}
	}
}

func TestTruncateUTF8(t *testing.T) {
	s := "internal test 内部账户"
	for n := 0; n <= len(s); n++ {
		got := truncateUTF8([]byte(s), n)
		if !strings.HasPrefix(s, got) {
			t.Fatalf("n=%d result %q is not a prefix", n, got)
		}
		if len(got) > n {
			t.Fatalf("n=%d truncated to %d bytes", n, len(got))
		}
	}
	if got := truncateUTF8([]byte("abc"), 10); got != "abc" {
		t.Fatalf("below cap = %q", got)
	}
}

func TestIsBinaryBody(t *testing.T) {
	for _, tc := range []struct {
		contentType, body string
		want              bool
	}{
		{"application/json", `{"a":1}`, false},
		{"text/html; charset=utf-8", "<html>", false},
		{"application/sql", "-- dump", false},
		{"", "plain text", false},
		{"image/png", "whatever", true},
		{"application/zip", "PK", true},
		{"APPLICATION/PDF", "%PDF", true},
		{"text/plain", "has\x00nul", true},
	} {
		if got := isBinaryBody(tc.contentType, []byte(tc.body)); got != tc.want {
			t.Errorf("isBinaryBody(%q, %q)=%v, want %v", tc.contentType, tc.body, got, tc.want)
		}
	}
}

func TestRecordConcurrent(t *testing.T) {
	tr, _ := openTraffic(t)
	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			tr.record(newFlow("api.example.com", "GET", fmt.Sprintf("/item/%d", i), nil, fmt.Appendf(nil, `{"id":%d}`, i)))
		})
	}
	wg.Wait()
	if exchanges := countRows(t, tr, `SELECT COUNT(*) FROM exchanges`); exchanges != n {
		t.Fatalf("exchanges=%d", exchanges)
	}
	if bodies := countRows(t, tr, `SELECT COUNT(*) FROM exchange_bodies`); bodies != n {
		t.Fatalf("bodies=%d", bodies)
	}
	if distinct := countRows(t, tr, `SELECT COUNT(DISTINCT id) FROM exchanges`); distinct != n {
		t.Fatalf("ids not unique: %d", distinct)
	}
}

func TestToolsRoundTrip(t *testing.T) {
	tr, _ := openTraffic(t)
	tr.record(newFlow("tool.example.com", "GET", "/big", nil,
		[]byte(strings.Repeat("fetch me ", maxInlineBody)), withResponseType("text/plain")))

	tools := tr.Tools()
	search, err := tools[0].Call(context.Background(), json.RawMessage(`{"host":"tool.example.com"}`), nil)
	if err != nil || search.IsError {
		t.Fatalf("search err=%v result=%q", err, search.Flatten())
	}
	var hits []struct{ ID string }
	if err := json.Unmarshal([]byte(search.Flatten()), &hits); err != nil || len(hits) != 1 {
		t.Fatalf("search payload=%q err=%v", search.Flatten(), err)
	}

	get, err := tools[1].Call(context.Background(), json.RawMessage(`{"id":"`+hits[0].ID+`"}`), nil)
	if err != nil || get.IsError {
		t.Fatalf("get err=%v", err)
	}
	if !strings.Contains(get.Flatten(), "=== REQUEST ===") || !strings.Contains(get.Flatten(), "=== RESPONSE ===") {
		t.Fatalf("get payload=%q", clip(get.Flatten(), 200))
	}
	var hash string
	if err := tr.DB().QueryRow(`SELECT resp_blob FROM exchange_bodies`).Scan(&hash); err != nil {
		t.Fatal(err)
	}

	blob, err := tools[2].Call(context.Background(), json.RawMessage(`{"hash":"`+hash+`","length":9}`), nil)
	if err != nil || blob.IsError {
		t.Fatalf("blob err=%v result=%q", err, blob.Flatten())
	}
	if !strings.HasPrefix(blob.Flatten(), "[offset=0 chunk=9 total=") {
		t.Fatalf("blob payload=%q", blob.Flatten())
	}
	beyond, err := tools[2].Call(context.Background(), json.RawMessage(`{"hash":"`+hash+`","offset":99999999}`), nil)
	if err != nil || !strings.Contains(beyond.Flatten(), "beyond the content length") {
		t.Fatalf("beyond payload=%q err=%v", beyond.Flatten(), err)
	}
	missing, err := tools[2].Call(context.Background(), json.RawMessage(`{"hash":"`+strings.Repeat("f", 64)+`"}`), nil)
	if err != nil || !missing.IsError {
		t.Fatalf("missing blob err=%v", err)
	}
}

func TestNextIDSequenceWraps(t *testing.T) {
	tr := &Traffic{}
	now := time.Unix(1700000000, 0)
	first := tr.nextID(now)
	if first != "1700000000-0001" {
		t.Fatalf("first id=%q", first)
	}
	tr.seq.Store(9999)
	if got := tr.nextID(now); got != "1700000000-0000" {
		t.Fatalf("wrapped id=%q", got)
	}
}

func countFiles(t *testing.T, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(root, func(_ string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
