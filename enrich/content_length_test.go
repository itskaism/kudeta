// SPDX-License-Identifier: AGPL-3.0-or-later

package enrich

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/itskaism/kudeta/db"
)

type captureEnrichStore struct {
	lastHTTP db.UpsertHTTPServiceReq
}

func (c *captureEnrichStore) UpsertIP(db.UpsertIPReq) (int64, error)             { return 1, nil }
func (c *captureEnrichStore) UpsertSubdomain(db.UpsertSubdomainReq) (int64, error) { return 1, nil }
func (c *captureEnrichStore) UpsertHTTPService(req db.UpsertHTTPServiceReq) (int64, error) {
	c.lastHTTP = req
	return 1, nil
}

func TestDoHTTPRecordsTrueLengthAboveReadCap(t *testing.T) {
	const totalSize = maxBody + 512*1024 // 1.5 MiB
	payload := append([]byte("<title>Big Page</title>"), bytes.Repeat([]byte("A"), totalSize-23)...)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cs := &captureEnrichStore{}
	eng := &Engine{as: cs, client: buildClient(nil)}
	eng.doHTTP(1, srv.URL)

	if cs.lastHTTP.ContentLength == nil || *cs.lastHTTP.ContentLength != totalSize {
		t.Fatalf("ContentLength = %v, want %d", cs.lastHTTP.ContentLength, totalSize)
	}
	if cs.lastHTTP.PageTitle != "Big Page" {
		t.Fatalf("PageTitle = %q, want %q", cs.lastHTTP.PageTitle, "Big Page")
	}
}
