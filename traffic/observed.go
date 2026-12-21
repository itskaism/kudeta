// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

const maxObservedDecompressBytes = 10 << 20 // 10 MiB cap for gateway response decompression

// ExchangeSource is the run attribution of one gateway capture. RetestID is the
// durable retest that authorized the run; TaskID/IntentID keep the engagement
// and worker intent visible.
type ExchangeSource struct {
	TaskID, IntentID, RetestID          int64
	CapturedAt                          time.Time
	RequestTruncated, ResponseTruncated bool
}

// exchangeSource is the transaction-internal form of ExchangeSource.
type exchangeSource = ExchangeSource

// ObservedExchange is one exchange the engagement gateway actually forwarded.
// Bodies are the bytes on the wire, bounded by the gateway capture limit.
type ObservedExchange struct {
	Method, URL                         string
	Status                              int
	RequestHeaders                      http.Header
	ResponseHeaders                     http.Header
	RequestBody                         []byte
	ResponseBody                        []byte
	RequestTruncated, ResponseTruncated bool
	CapturedAt                          time.Time
}

// ObservedRecord is the index view of one attributed capture.
type ObservedRecord struct {
	ID                string    `json:"id"`
	TaskID            int64     `json:"task_id"`
	IntentID          int64     `json:"intent_id"`
	RetestID          int64     `json:"retest_id"`
	CapturedAt        time.Time `json:"captured_at"`
	Method            string    `json:"method"`
	URL               string    `json:"url"`
	Status            int       `json:"status"`
	ContentType       string    `json:"content_type"`
	ReqHash           string    `json:"req_hash"`
	RespHash          string    `json:"resp_hash"`
	ReqLen            int64     `json:"req_len"`
	RespLen           int64     `json:"resp_len"`
	RequestTruncated  bool      `json:"request_truncated"`
	ResponseTruncated bool      `json:"response_truncated"`
	CaptureTruncated  bool      `json:"capture_truncated"`
}

// RecordObserved stores one gateway exchange under its task run; a retest run
// also carries RetestID. It returns the traffic id handed to the model, never a
// fabricated reference.
func (t *Traffic) RecordObserved(e ObservedExchange, src ExchangeSource) (string, error) {
	u, err := url.Parse(e.URL)
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("invalid observed url %q", e.URL)
	}
	method := strings.ToUpper(strings.TrimSpace(e.Method))
	if method == "" {
		return "", fmt.Errorf("empty method for %q", e.URL)
	}
	if src.TaskID <= 0 {
		return "", fmt.Errorf("observed exchange requires a task id")
	}
	status := e.Status
	if status == 0 {
		status = 200
	}
	responseType := e.ResponseHeaders.Get("content-type")
	requestHead := fmt.Sprintf("%s %s %s\nHost: %s\n%s", method, u.RequestURI(), "HTTP/1.1", u.Host,
		headerLines(e.RequestHeaders))
	responseHead := fmt.Sprintf("HTTP %d\n%s", status, headerLines(e.ResponseHeaders))

	capturedAt := e.CapturedAt
	if capturedAt.IsZero() {
		capturedAt = time.Now()
	}

	responseBytes := decodeObservedBody(e.ResponseBody, e.ResponseHeaders)
	requestType := e.RequestHeaders.Get("content-type")
	// Hashing and atomic blob spills stay outside wmu and the batch transaction.
	requestBody := t.spill(e.RequestBody, requestType, indexBodyCap("", requestType))
	responseBody := t.spill(responseBytes, responseType, indexBodyCap(u.Path, responseType))

	id := t.nextID(capturedAt)
	pending := &pendingExchange{
		id:          id,
		ts:          capturedAt.Unix(),
		host:        u.Hostname(),
		method:      method,
		urlTemplate: urlTemplateOf(u),
		rawURL:      u.String(),
		status:      status,
		contentType: responseType,
		reqLen:      len(e.RequestBody),
		respLen:     len(responseBytes),
		reqHead:     requestHead,
		reqBody:     requestBody,
		respHead:    responseHead,
		respBody:    responseBody,
		meta: &exchangeSource{
			TaskID: src.TaskID, IntentID: src.IntentID, RetestID: src.RetestID,
			CapturedAt: capturedAt, RequestTruncated: e.RequestTruncated, ResponseTruncated: e.ResponseTruncated,
		},
	}

	// Retest runs require synchronous visibility; regular captures coalesce into
	// bounded background SQLite transactions.
	if src.RetestID == 0 && t.batchCh != nil {
		if err := t.enqueueObserved(pending); err != nil {
			log.Printf("[traffic] failed to enqueue observed %s: %v", u.String(), err)
			return "", err
		}
		return id, nil
	}

	t.wmu.Lock()
	err = t.insertExchanges([]*pendingExchange{pending})
	t.wmu.Unlock()
	if err != nil {
		log.Printf("[traffic] failed to ingest observed %s: %v", u.String(), err)
		return "", err
	}
	return id, nil
}

// decodeObservedBody inflates gzip or deflate response payloads under a strict
// size ceiling so stored previews and ex_fts index readable text/JSON instead
// of compressed bytes. Original headers stay untouched and malformed payloads
// fall back to the raw wire bytes.
func decodeObservedBody(body []byte, headers http.Header) []byte {
	if len(body) == 0 || headers == nil {
		return body
	}
	enc := strings.ToLower(strings.TrimSpace(headers.Get("Content-Encoding")))
	if enc == "" {
		return body
	}
	switch enc {
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return body
		}
		defer gr.Close()
		decoded, err := io.ReadAll(io.LimitReader(gr, maxObservedDecompressBytes+1))
		if err != nil {
			return body
		}
		if len(decoded) > maxObservedDecompressBytes {
			return decoded[:maxObservedDecompressBytes]
		}
		return decoded
	case "deflate":
		if zr, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			defer zr.Close()
			decoded, rerr := io.ReadAll(io.LimitReader(zr, maxObservedDecompressBytes+1))
			if rerr == nil {
				if len(decoded) > maxObservedDecompressBytes {
					return decoded[:maxObservedDecompressBytes]
				}
				return decoded
			}
		}
		fr := flate.NewReader(bytes.NewReader(body))
		defer fr.Close()
		decoded, err := io.ReadAll(io.LimitReader(fr, maxObservedDecompressBytes+1))
		if err != nil {
			return body
		}
		if len(decoded) > maxObservedDecompressBytes {
			return decoded[:maxObservedDecompressBytes]
		}
		return decoded
	default:
		return body
	}
}

// urlTemplateOf groups gateway-observed paths identically to the proxy recorder.
func urlTemplateOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	return db.TemplatePath(u.EscapedPath())
}

const observedSelect = `SELECT m.exchange_id,m.task_id,m.intent_id,m.retest_id,m.captured_at,
e.method,e.url,e.status,e.content_type,m.req_hash,m.resp_hash,m.req_len,m.resp_len,
m.req_truncated,m.resp_truncated
FROM exchange_meta m JOIN exchanges e ON e.id=m.exchange_id`

func scanObserved(row interface{ Scan(...any) error }) (*ObservedRecord, error) {
	var (
		rec                         ObservedRecord
		capturedNanos               int64
		reqTruncated, respTruncated int
	)
	err := row.Scan(&rec.ID, &rec.TaskID, &rec.IntentID, &rec.RetestID, &capturedNanos,
		&rec.Method, &rec.URL, &rec.Status, &rec.ContentType, &rec.ReqHash, &rec.RespHash,
		&rec.ReqLen, &rec.RespLen, &reqTruncated, &respTruncated)
	if err != nil {
		return nil, err
	}
	rec.CapturedAt = time.Unix(0, capturedNanos)
	rec.RequestTruncated, rec.ResponseTruncated = reqTruncated != 0, respTruncated != 0
	rec.CaptureTruncated = rec.RequestTruncated || rec.ResponseTruncated
	return &rec, nil
}

// ObservedExchanges lists a retest's captures after since, oldest first.
func (t *Traffic) ObservedExchanges(ctx context.Context, retestID int64, since time.Time, limit int) ([]ObservedRecord, error) {
	if t == nil {
		return nil, fmt.Errorf("traffic recording store unavailable")
	}
	if retestID <= 0 {
		return nil, fmt.Errorf("retest id required")
	}
	t.Flush()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := t.db.QueryContext(ctx, observedSelect+`
WHERE m.retest_id=? AND m.captured_at>=? ORDER BY m.captured_at,m.exchange_id LIMIT ?`,
		retestID, since.UnixNano(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ObservedRecord{}
	for rows.Next() {
		rec, err := scanObserved(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// ObservedExchange returns one capture only when it belongs to retestID.
func (t *Traffic) ObservedExchange(ctx context.Context, retestID int64, id string) (*ObservedRecord, error) {
	if t == nil {
		return nil, fmt.Errorf("traffic recording store unavailable")
	}
	t.Flush()
	rows, err := t.db.QueryContext(ctx, observedSelect+` WHERE m.retest_id=? AND m.exchange_id=?`, retestID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, sql.ErrNoRows
	}
	return scanObserved(rows)
}
