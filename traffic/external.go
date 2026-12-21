// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

// ExternalExchange is one request/response pair captured outside the MITM proxy
// (currently by the browser-extension ingest endpoint). Header names arrive
// lower-cased from the extension but any casing is accepted; bodies are text.
type ExternalExchange struct {
	Method          string            `json:"method"`
	URL             string            `json:"url"`
	Status          int               `json:"status"`
	RequestHeaders  map[string]string `json:"requestHeaders"`
	RequestBody     string            `json:"requestBody"`
	ResponseHeaders map[string]string `json:"responseHeaders"`
	ResponseBody    string            `json:"responseBody"`
}

// RecordExternal stores an externally captured exchange through the same
// spill/blob/index path as proxy traffic, so ingested entries look and search
// like any other capture.
func (t *Traffic) RecordExternal(e ExternalExchange) error {
	url, err := url.Parse(e.URL)
	if err != nil || url.Host == "" {
		return fmt.Errorf("invalid url %q", e.URL)
	}
	method := strings.ToUpper(strings.TrimSpace(e.Method))
	if method == "" {
		return fmt.Errorf("empty method for %q", e.URL)
	}
	status := e.Status
	if status == 0 {
		status = 200
	}

	responseType := e.ResponseHeaders["content-type"]
	requestHead := fmt.Sprintf("%s %s %s\n%s", method, url.RequestURI(), "HTTP/1.1", headerLines(toHeaderMap(e.RequestHeaders)))
	responseHead := fmt.Sprintf("HTTP %d\n%s", status, headerLines(toHeaderMap(e.ResponseHeaders)))

	requestType := e.RequestHeaders["content-type"]
	requestBody := t.spill([]byte(e.RequestBody), requestType, indexBodyCap("", requestType))
	responseBody := t.spill([]byte(e.ResponseBody), responseType, indexBodyCap(url.Path, responseType))

	t.wmu.Lock()
	defer t.wmu.Unlock()

	now := time.Now()
	err = t.insertExchange(
		t.nextID(now), now.Unix(), url.Hostname(), method, db.TemplatePath(url.EscapedPath()), url.String(),
		status, responseType, len(e.RequestBody), len(e.ResponseBody),
		requestHead, requestBody, responseHead, responseBody, nil,
	)
	if err != nil {
		log.Printf("[traffic] failed to ingest %s: %v", url.String(), err)
		return err
	}
	return nil
}

func toHeaderMap(flat map[string]string) map[string][]string {
	headers := make(map[string][]string, len(flat))
	for key, value := range flat {
		headers[key] = []string{value}
	}
	return headers
}
