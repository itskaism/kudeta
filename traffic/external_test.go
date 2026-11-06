// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"strings"
	"testing"
)

func TestRecordExternalStoresLikeProxyTraffic(t *testing.T) {
	tr, _ := openTraffic(t)
	if err := tr.RecordExternal(ExternalExchange{
		Method:          "POST",
		URL:             "https://api.example.com/v1/login",
		Status:          200,
		RequestHeaders:  map[string]string{"content-type": "application/json", "authorization": "Bearer xyz"},
		RequestBody:     `{"user":"u1","password":"p1"}`,
		ResponseHeaders: map[string]string{"content-type": "application/json"},
		ResponseBody:    `{"token":"tok"}`,
	}); err != nil {
		t.Fatal(err)
	}
	// Status 0 defaults to 200; a large text body spills.
	big := strings.Repeat("A", 2<<20)
	if err := tr.RecordExternal(ExternalExchange{
		Method:          "get",
		URL:             "https://api.example.com/v1/items?page=1",
		ResponseHeaders: map[string]string{"content-type": "text/html"},
		ResponseBody:    big,
	}); err != nil {
		t.Fatal(err)
	}
	if n, _ := tr.Count(); n != 2 {
		t.Fatalf("count=%d", n)
	}

	rows, total, err := tr.Page(PageQuery{Query: "login", RespMin: -1, RespMax: -1}, 0, 10)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("filtered page rows=%d total=%d err=%v", len(rows), total, err)
	}
	request, response, err := tr.Get(rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"POST /v1/login HTTP/1.1", "Bearer xyz", `"user":"u1"`} {
		if !strings.Contains(request, want) {
			t.Fatalf("request missing %q: %q", want, request)
		}
	}
	if !strings.Contains(response, `{"token":"tok"}`) {
		t.Fatalf("response=%q", response)
	}

	// The second row is upper-cased, defaulted and searchable through its spilled body.
	second, _, err := tr.Page(PageQuery{Query: "items", RespMin: -1, RespMax: -1}, 0, 10)
	if err != nil || len(second) != 1 || second[0].Method != "GET" || second[0].Status != 200 {
		t.Fatalf("second rows=%+v err=%v", second, err)
	}
	if hits, _, err := tr.Page(PageQuery{Body: strings.Repeat("A", 64), RespMin: -1, RespMax: -1}, 0, 10); err != nil || len(hits) != 1 {
		t.Fatalf("spilled body search rows=%d err=%v", len(hits), err)
	}
}

func TestRecordExternalRejectsBadInput(t *testing.T) {
	tr, _ := openTraffic(t)
	for _, exchange := range []ExternalExchange{
		{Method: "GET", URL: "not a url"},
		{Method: "GET", URL: ""},
		{Method: "", URL: "https://api.example.com/"},
		{Method: "  ", URL: "https://api.example.com/"},
	} {
		if err := tr.RecordExternal(exchange); err == nil {
			t.Fatalf("accepted %+v", exchange)
		}
	}
	if n, _ := tr.Count(); n != 0 {
		t.Fatalf("count=%d", n)
	}
}

func TestRecordExternalHeaderCasing(t *testing.T) {
	tr, _ := openTraffic(t)
	if err := tr.RecordExternal(ExternalExchange{
		Method:          "GET",
		URL:             "https://api.example.com/x",
		RequestHeaders:  map[string]string{"X-Trace": "abc"},
		ResponseHeaders: map[string]string{"Content-Type": "text/plain"},
		ResponseBody:    "plain",
	}); err != nil {
		t.Fatal(err)
	}
	request, response, err := tr.Get(onlyExchangeID(t, tr))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(request, "X-Trace: abc") || !strings.Contains(request, "HTTP/1.1") {
		t.Fatalf("request=%q", request)
	}
	if !strings.Contains(response, "plain") {
		t.Fatalf("response=%q", response)
	}
}
