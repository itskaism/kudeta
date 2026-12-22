// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/db"
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

// pendingExchange holds one pre-spilled exchange ready for SQLite insertion.
type pendingExchange struct {
	seq         uint64
	id          string
	ts          int64
	host        string
	method      string
	urlTemplate string
	rawURL      string
	status      int
	contentType string
	reqLen      int
	respLen     int
	reqHead     string
	reqBody     storedBody
	respHead    string
	respBody    storedBody
	meta        *exchangeSource
}

// storedBody is one body after the storage decision: inline goes into the
// SQLite column (whole body or preview), hash names the blob when it spilled,
// and index is the text handed to the full-text index (empty for binary).
type storedBody struct {
	inline []byte
	hash   string
	sha    string
	index  string
}

// record persists one intercepted exchange, hashing and spilling bodies before
// acquiring the index write lock.
func (t *Traffic) record(f *mproxy.Flow) {
	url := f.Request.URL
	contentType := f.Response.Header.Get("Content-Type")
	requestHead := fmt.Sprintf("%s %s %s\n%s", f.Request.Method, url.RequestURI(), f.Request.Proto, requestHeaderLines(f.Request))
	responseHead := fmt.Sprintf("HTTP %d\n%s", f.Response.StatusCode, headerLines(f.Response.Header))
	// Hashing and content-addressed blob writes do not need wmu.
	requestBody := t.spill(f.Request.Body, f.Request.Header.Get("Content-Type"), indexBodyCap("", f.Request.Header.Get("Content-Type")))
	responseBody := t.spill(f.Response.Body, contentType, indexBodyCap(url.Path, contentType))

	t.wmu.Lock()
	defer t.wmu.Unlock()

	now := time.Now()
	id := t.nextID(now)
	if err := t.insertExchange(
		id, now.Unix(), url.Hostname(), f.Request.Method, db.TemplatePath(url.EscapedPath()), url.String(),
		f.Response.StatusCode, contentType, len(f.Request.Body), len(f.Response.Body),
		requestHead, requestBody, responseHead, responseBody, nil,
	); err != nil {
		log.Printf("[traffic] failed to record %s: %v", url, err)
	}
}

// RecordObservedSync stores one gateway exchange synchronously under wmu and
// returns its exchange id only after the SQLite transaction commits.
func (t *Traffic) RecordObservedSync(e ObservedExchange, src ExchangeSource) (string, error) {
	if t == nil || t.db == nil {
		return "", fmt.Errorf("traffic recording store unavailable")
	}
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

	t.wmu.Lock()
	if t.stopping() || t.isBatchClosed() {
		t.wmu.Unlock()
		return "", fmt.Errorf("traffic recording store is closed")
	}
	err = t.insertExchanges([]*pendingExchange{pending})
	t.wmu.Unlock()
	if err != nil {
		log.Printf("[traffic] failed to ingest observed sync %s: %v", u.String(), err)
		return "", err
	}
	return id, nil
}

// nextID builds the recording identity: capture second plus a sequence number
// that wraps at four digits.
func (t *Traffic) nextID(now time.Time) string {
	return fmt.Sprintf("%d-%04d", now.Unix(), t.seq.Add(1)%10000)
}

// insertExchange writes the index row, body row, blob references and full-text
// entry in one transaction. Both capture paths share it so their storage layout
// cannot diverge.
func (t *Traffic) insertExchange(id string, ts int64, host, method, urlTemplate, rawURL string, status int, contentType string, reqLen, respLen int, reqHead string, reqBody storedBody, respHead string, respBody storedBody, meta *exchangeSource) error {
	return t.insertExchanges([]*pendingExchange{{
		id: id, ts: ts, host: host, method: method, urlTemplate: urlTemplate, rawURL: rawURL,
		status: status, contentType: contentType, reqLen: reqLen, respLen: respLen,
		reqHead: reqHead, reqBody: reqBody, respHead: respHead, respBody: respBody, meta: meta,
	}})
}

// insertExchanges writes a batch of pre-spilled exchanges inside one SQLite
// transaction. Callers must hold wmu.
func (t *Traffic) insertExchanges(items []*pendingExchange) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := t.db.Begin()
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	for _, item := range items {
		if err := t.insertExchangeTx(tx, item); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing: %w", err)
	}
	return nil
}

func (t *Traffic) insertExchangeTx(tx *sql.Tx, item *pendingExchange) error {
	result, err := tx.Exec(`INSERT OR REPLACE INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,'')`,
		item.id, item.ts, item.host, item.method, item.urlTemplate, item.rawURL, item.status, item.contentType, item.reqLen, item.respLen)
	if err != nil {
		return fmt.Errorf("writing index: %w", err)
	}
	rowid, err := result.LastInsertId()
	if err != nil {
		return fmt.Errorf("fetching rowid: %w", err)
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO exchange_bodies(id,req_head,req_body,req_blob,resp_head,resp_body,resp_blob)
VALUES(?,?,?,?,?,?,?)`,
		item.id, item.reqHead, item.reqBody.inline, nullIfEmpty(item.reqBody.hash), item.respHead, item.respBody.inline, nullIfEmpty(item.respBody.hash)); err != nil {
		return fmt.Errorf("writing body: %w", err)
	}
	if item.meta != nil {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO exchange_meta(exchange_id,task_id,intent_id,retest_id,captured_at,req_hash,resp_hash,req_len,resp_len,req_truncated,resp_truncated)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			item.id, item.meta.TaskID, item.meta.IntentID, item.meta.RetestID, item.meta.CapturedAt.UnixNano(),
			item.reqBody.sha, item.respBody.sha, item.reqLen, item.respLen, item.meta.RequestTruncated, item.meta.ResponseTruncated); err != nil {
			return fmt.Errorf("writing capture attribution: %w", err)
		}
	}
	for _, hash := range []string{item.reqBody.hash, item.respBody.hash} {
		if hash == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO blob_refs(hash,exchange_id) VALUES(?,?)`, hash, item.id); err != nil {
			return fmt.Errorf("registering blob reference: %w", err)
		}
	}
	if t.fts {
		// Fed from memory, so a body that spilled is still indexed in full.
		indexText := strings.Join([]string{item.rawURL, item.reqHead, item.reqBody.index, item.respHead, item.respBody.index}, "\n")
		if _, err := tx.Exec(`INSERT INTO ex_fts(rowid,content) VALUES(?,?)`, rowid, indexText); err != nil {
			return fmt.Errorf("writing full-text index: %w", err)
		}
	}
	return nil
}

// indexBodyCap returns the FTS indexing cap for one body, capping static
// assets lower to avoid trigram index bloat on minified bundles.
func indexBodyCap(urlPath, contentType string) int {
	if isStaticAsset(urlPath, contentType) {
		return staticAssetIndexBody
	}
	return maxIndexBody
}

func isStaticAsset(urlPath, contentType string) bool {
	lowerPath := strings.ToLower(strings.TrimSpace(urlPath))
	for _, ext := range []string{".js", ".css", ".map", ".svg"} {
		if strings.HasSuffix(lowerPath, ext) {
			return true
		}
	}
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = strings.TrimSpace(mediaType[:i])
	}
	switch mediaType {
	case "text/javascript", "application/javascript", "application/x-javascript",
		"text/css", "application/source-map", "image/svg+xml":
		return true
	}
	return false
}

// spill decides where one body lives. Only bodies above maxInlineBody reach the
// blob store, written atomically via temp file + rename so concurrent callers
// never need wmu.
func (t *Traffic) spill(body []byte, contentType string, indexCap int) storedBody {
	if len(body) == 0 {
		return storedBody{}
	}
	if indexCap <= 0 {
		indexCap = maxIndexBody
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	text := !isBinaryBody(contentType, body)
	index := func() string {
		if !text {
			return ""
		}
		return string(clipBytes(body, indexCap))
	}
	if len(body) <= maxInlineBody {
		return storedBody{inline: body, sha: sha, index: index()}
	}

	hash := sha
	blobDir := filepath.Join(t.dir, "_blobs", "sha256", hash[:2])
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		log.Printf("[traffic] failed to create blob directory: %v", err)
		return storedBody{inline: clipBytes(body, blobPreview), sha: sha, index: index()}
	}
	blobPath := filepath.Join(blobDir, hash+".bin")
	needWrite := false
	if _, err := os.Stat(blobPath); os.IsNotExist(err) {
		needWrite = true
	} else if err == nil {
		// Refresh mtime so a lock-free GC pass honors the grace window if a
		// deleted blob's hash is reused concurrently.
		now := t.nowTime()
		if err := os.Chtimes(blobPath, now, now); os.IsNotExist(err) {
			needWrite = true
		}
	}
	if needWrite {
		if err := writeBlobAtomic(blobDir, blobPath, body); err != nil {
			log.Printf("[traffic] failed to write blob %s: %v", hash, err)
			return storedBody{inline: clipBytes(body, blobPreview), sha: sha, index: index()}
		}
	}
	stored := storedBody{hash: hash, sha: sha, index: index()}
	if text {
		stored.inline = []byte(truncateUTF8(body, blobPreview))
	} else {
		stored.inline = []byte(binaryTag(contentType, body))
	}
	return stored
}

func (t *Traffic) nowTime() time.Time {
	if t != nil && t.now != nil {
		return t.now()
	}
	return time.Now()
}

func writeBlobAtomic(blobDir, blobPath string, body []byte) error {
	tmp, err := os.CreateTemp(blobDir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, blobPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// binaryTypes are prefixes that never enter the full-text index or a text
// preview. Anything unlisted is treated as text (with the NUL check as
// backstop), so unusual-but-searchable types are not dropped.
var binaryTypes = []string{
	"image/", "audio/", "video/", "font/",
	"application/octet-stream", "application/zip", "application/gzip",
	"application/x-gzip", "application/x-tar", "application/x-7z-compressed",
	"application/x-rar", "application/pdf", "application/x-msdownload",
	"application/vnd.android.package-archive", "application/java-archive",
	"application/wasm", "application/x-shockwave-flash",
}

func isBinaryBody(contentType string, body []byte) bool {
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = strings.TrimSpace(mediaType[:i])
	}
	for _, prefix := range binaryTypes {
		if strings.HasPrefix(mediaType, prefix) {
			return true
		}
	}
	// Real text does not carry NUL bytes, so one in the head means binary even
	// when the content type is missing or wrong.
	return bytes.IndexByte(clipBytes(body, 512), 0) >= 0
}

// binaryTag describes a spilled binary body, including its magic bytes.
func binaryTag(contentType string, body []byte) string {
	mediaType := strings.TrimSpace(contentType)
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	return fmt.Sprintf("[binary %s, %d bytes, magic=%s]", mediaType, len(body), hex.EncodeToString(clipBytes(body, 4)))
}

func clipBytes(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	return b[:n]
}

// truncateUTF8 cuts at most n bytes without splitting a rune, so a preview never
// ends in half a character.
func truncateUTF8(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	b = b[:n]
	// A rune is at most 4 bytes, so backing off 3 bytes always finds a boundary.
	// Invalid trailing UTF-8 keeps the cut.
	for i := 0; i < utf8.UTFMax-1 && len(b) > 0; i++ {
		if r, size := utf8.DecodeLastRune(b); r != utf8.RuneError || size != 1 {
			break
		}
		b = b[:len(b)-1]
	}
	return string(b)
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func headerLines(header map[string][]string) string {
	var b strings.Builder
	for key, values := range header {
		for _, value := range values {
			b.WriteString(key)
			b.WriteString(": ")
			b.WriteString(value)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// requestHeaderLines restores the Host header, which net/http keeps on
// Request.Host rather than in Header.
func requestHeaderLines(req *mproxy.Request) string {
	headers := req.Header.Clone()
	headers.Del("Host")
	host := req.URL.Host
	if raw := req.Raw(); raw != nil && strings.TrimSpace(raw.Host) != "" {
		host = raw.Host
	}
	var b strings.Builder
	if host = strings.TrimSpace(host); host != "" {
		b.WriteString("Host: ")
		b.WriteString(host)
		b.WriteByte('\n')
	}
	b.WriteString(headerLines(headers))
	return b.String()
}
