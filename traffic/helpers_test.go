// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

type flowOption func(*mproxy.Flow)

func withResponseType(contentType string) flowOption {
	return func(f *mproxy.Flow) { f.Response.Header.Set("Content-Type", contentType) }
}

func withStatus(code int) flowOption {
	return func(f *mproxy.Flow) { f.Response.StatusCode = code }
}

// newFlow builds the minimal flow record() consumes.
func newFlow(host, method, path string, requestBody, responseBody []byte, options ...flowOption) *mproxy.Flow {
	target, err := url.Parse("http://" + host + path)
	if err != nil {
		panic(err)
	}
	f := &mproxy.Flow{
		Request: &mproxy.Request{
			Method: method,
			URL:    target,
			Proto:  "HTTP/1.1",
			Header: http.Header{"Content-Type": []string{"application/json"}},
			Body:   requestBody,
		},
		Response: &mproxy.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       responseBody,
		},
	}
	for _, option := range options {
		option(f)
	}
	return f
}

func openTraffic(t *testing.T) (*Traffic, string) {
	t.Helper()
	dir := t.TempDir()
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Disable the 60s GC grace period in unit tests so deletion tests observe
	// blob reclamation immediately; blob_test.go covers the grace window directly.
	tr.blobGCGrace = 0
	t.Cleanup(func() { tr.Close() })
	return tr, dir
}

func onlyExchangeID(t *testing.T, tr *Traffic) string {
	t.Helper()
	var id string
	if err := tr.DB().QueryRow(`SELECT id FROM exchanges`).Scan(&id); err != nil {
		t.Fatalf("read exchange id: %v", err)
	}
	return id
}

func countRows(t *testing.T, tr *Traffic, query string, args ...any) int {
	t.Helper()
	var n int
	if err := tr.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// writeLegacyExchange seeds a pre-SQLite exchange: index row plus on-disk files.
func writeLegacyExchange(t *testing.T, tr *Traffic, root, id, host, body string) string {
	t.Helper()
	rel := filepath.Join(sanitize(host), "GET", id)
	exchangeDir := filepath.Join(root, rel)
	if err := os.MkdirAll(exchangeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exchangeDir, "request.http"), []byte("GET / HTTP/1.1\nHost: "+host+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exchangeDir, "response.http"), []byte("HTTP 200\n\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	insertRow(t, tr, id, host, host+"/GET/"+id, "text/html")
	return rel
}

func insertRow(t *testing.T, tr *Traffic, id, host, path, contentType string) {
	t.Helper()
	if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,'GET','/','http://`+host+`/',200,?,0,0,?)`, id, 1, host, contentType, path); err != nil {
		t.Fatal(err)
	}
}

func bulkRecord(tr *Traffic, host string, n, size int) {
	body := []byte(strings.Repeat("A", size))
	for i := range n {
		tr.record(newFlow(host, "GET", fmt.Sprintf("/blob/%d", i), nil, body, withResponseType("application/octet-stream")))
	}
}
