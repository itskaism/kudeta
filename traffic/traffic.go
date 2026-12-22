// SPDX-License-Identifier: AGPL-3.0-or-later

// Package traffic is the disposable capture store behind the recording proxy.
//
// An embedded go-mitmproxy instance records every completed exchange: metadata,
// headers and bodies go into a SQLite index under the data directory, bodies
// above the inline threshold spill into a content-addressed blob store, and a
// trigram full-text index makes captured text searchable. The store also reads
// the older one-directory-per-request tree, so upgraded installations keep their
// history, and owns staged deletion, crash recovery, space reclamation and
// archive export/import. Capture is plaintext and unrestricted; nothing is
// redacted.
package traffic

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
	_ "modernc.org/sqlite"
)

const indexSchema = `
CREATE TABLE IF NOT EXISTS exchanges (
  id           TEXT PRIMARY KEY,
  ts           INTEGER,
  host         TEXT,
  method       TEXT,
  url_template TEXT,
  url          TEXT,
  status       INTEGER,
  content_type TEXT,
  req_len      INTEGER,
  resp_len     INTEGER,
  path         TEXT
);
CREATE INDEX IF NOT EXISTS idx_ex_host ON exchanges(host);
CREATE INDEX IF NOT EXISTS idx_ex_tmpl ON exchanges(host, url_template);
CREATE INDEX IF NOT EXISTS idx_ex_ts   ON exchanges(ts);
CREATE INDEX IF NOT EXISTS idx_ex_status ON exchanges(status);
CREATE INDEX IF NOT EXISTS idx_ex_resp   ON exchanges(resp_len);

CREATE TABLE IF NOT EXISTS exchange_bodies (
  id        TEXT PRIMARY KEY,
  req_head  TEXT NOT NULL DEFAULT '',
  req_body  BLOB,
  req_blob  TEXT,
  resp_head TEXT NOT NULL DEFAULT '',
  resp_body BLOB,
  resp_blob TEXT
);

CREATE TABLE IF NOT EXISTS exchange_meta (
  exchange_id    TEXT PRIMARY KEY,
  task_id        INTEGER NOT NULL DEFAULT 0,
  intent_id      INTEGER NOT NULL DEFAULT 0,
  retest_id      INTEGER NOT NULL DEFAULT 0,
  captured_at    INTEGER NOT NULL DEFAULT 0,
  req_hash       TEXT NOT NULL DEFAULT '',
  resp_hash      TEXT NOT NULL DEFAULT '',
  req_len        INTEGER NOT NULL DEFAULT 0,
  resp_len       INTEGER NOT NULL DEFAULT 0,
  req_truncated  INTEGER NOT NULL DEFAULT 0,
  resp_truncated INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ex_meta_retest ON exchange_meta(retest_id, captured_at, exchange_id);
CREATE INDEX IF NOT EXISTS idx_ex_meta_task ON exchange_meta(task_id);

CREATE TABLE IF NOT EXISTS blob_refs (
  hash        TEXT NOT NULL,
  exchange_id TEXT NOT NULL,
  PRIMARY KEY (hash, exchange_id)
);
CREATE INDEX IF NOT EXISTS idx_blob_refs_ex ON blob_refs(exchange_id);
`

// ftsSchema is applied apart from indexSchema so a driver build without FTS5
// degrades to metadata-only search instead of breaking the recorder. trigram is
// required: it matches arbitrary substrings ("ssw0r" finds "P@ssw0rd") and
// tokenizes CJK, which unicode61 cannot. The table is contentless because the
// text already lives in exchange_bodies; contentless_delete keeps rows
// deletable without replaying their text.
const ftsSchema = `CREATE VIRTUAL TABLE IF NOT EXISTS ex_fts USING fts5(
  content, tokenize='trigram', content='', contentless_delete=1
);`

const (
	// maxInlineBody is the largest body kept entirely in SQLite.
	maxInlineBody = 256 * 1024
	// blobPreview is the inline preview kept for a spilled body so a reader can
	// identify it without fetching the blob.
	blobPreview = 8 * 1024
	// maxIndexBody caps one body's contribution to the full-text index.
	maxIndexBody = 256 * 1024
	// staticAssetIndexBody caps FTS indexing for static assets while full
	// bodies still spill to blobs and headers/URL stay indexed.
	staticAssetIndexBody = 32 * 1024
	// blobGCGracePeriod prevents lock-free blob GC from unlinking a blob
	// written by a concurrent spill before its index transaction commits.
	blobGCGracePeriod = 60 * time.Second
	// minTrigram is the shortest term the trigram tokenizer can match.
	minTrigram = 3
	// maxBlobRead caps one traffic_blob read.
	maxBlobRead = 8 * 1024
	// autoVacuumIncremental is SQLite's numeric auto_vacuum=incremental.
	autoVacuumIncremental = 2
	// reclaimChunkPages bounds one vacuum step (~32MB of 4KiB pages); the write
	// lock is held, and record() runs before the client gets its response.
	reclaimChunkPages = 8192
	// reclaimMergePages bounds the full-text merge done in the same step.
	reclaimMergePages = 256
	// reclaimMergeSteps bounds how many merges one reclamation performs.
	reclaimMergeSteps = 16
	// reclaimMaxSteps backstops a reclamation that cannot converge.
	reclaimMaxSteps = 512
	// reclaimBudget caps one background reclamation.
	reclaimBudget = 5 * time.Minute
	// observedQueueCap bounds queued background observed exchanges.
	observedQueueCap = 512
	// observedBatchSize caps exchanges committed in one SQLite transaction.
	observedBatchSize = 32
	// observedFlushInterval bounds how long a partial batch waits before commit.
	observedFlushInterval = 50 * time.Millisecond
)

// TrafficSearchDescription is persisted into the tool catalog for new and
// upgraded installations, so the runtime tool and the catalog migration cannot
// drift apart.
const TrafficSearchDescription = "Query the target traffic the recording proxy has captured (host is required; accepts a bare host, host:port, or full URL, optionally filtered further by URL substring or body keyword). When a port is specified, only that service's traffic is returned, avoiding cross-talk between different ports on the same IP. body_contains runs a full-text search over the captured request/response headers and bodies, supporting any substring including Chinese (at least 3 characters). Returns only an ultra-light index (id/method/url/status/resp_len) with no response content; once results are non-empty, use traffic_get to verify the request/response of each one, then hand the IDs that actually support the current vulnerability to bind_finding_traffic. Returns 3 by default, at most 10 per page; use page to paginate when there are more results."

// Traffic runs the recording proxy and owns the index, blob store and legacy
// tree handling. All mutation is serialized by wmu.
type Traffic struct {
	dir   string
	addr  string
	db    *sql.DB
	wmu   sync.Mutex
	seq   atomic.Int64
	proxy *mproxy.Proxy

	// fts reports whether ex_fts exists. Recording and metadata search do not
	// depend on it.
	fts bool
	// reaping tracks background work (tree unlinks, reclamation) so Close joins
	// it instead of racing it.
	reaping sync.WaitGroup
	// incrementalVacuum reports whether deletions can return pages to the
	// filesystem themselves. False on a database created before the pragma
	// became the default, where only a full compaction converts the file.
	incrementalVacuum bool
	// reclaiming keeps one reclamation in flight.
	reclaiming atomic.Bool
	// closed is shut by Close so a reclamation drops its remaining budget. Nil on
	// the zero value, which stopping() reads as "not closing".
	closed    chan struct{}
	closeOnce sync.Once
	// pass holds hosts whose interception failed for a proxy-caused reason; they
	// are tunneled transparently from then on.
	pass sync.Map // hostname(string) -> struct{}
	// upstream is the optional global egress proxy for every captured request.
	upstream atomic.Pointer[url.URL]
	// blobGCGrace skips recently modified blobs during lock-free GC.
	blobGCGrace time.Duration
	now         func() time.Time
	loop        *loopPreemptor

	// batchCh signals the background batch writer when observed writes or flush
	// barriers arrive. Lock order is strictly wmu -> batchMu; batchMu only guards
	// in-memory queue state and never performs I/O or acquires wmu.
	batchCh        chan struct{}
	batchMu        sync.Mutex
	batchClosed    bool
	batchPending   []*pendingExchange
	batchWaiters   []flushWaiter
	batchSpaceCh   chan struct{}
	batchEnqueued  uint64
	batchCommitted uint64
	batchWG        sync.WaitGroup
	batchTxCount   atomic.Int64
}

type flushWaiter struct {
	target uint64
	ch     chan struct{}
}

// Open prepares the data directory and index, then builds the proxy and its CA
// under dir.
func Open(dir, addr string) (*Traffic, error) {
	for _, sub := range []string{dir, filepath.Join(dir, "_index"), filepath.Join(dir, "_blobs"), filepath.Join(dir, "_ca")} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return nil, err
		}
	}
	// busy_timeout is per connection, so it belongs in the DSN: an Exec would only
	// configure whichever pooled connection served it. The driver splits the DSN
	// at the first '?', so a directory containing one falls back to the bare path
	// and initIndex applies the pragmas to its own connection instead.
	index := filepath.Join(dir, "_index", "index.sqlite")
	dsn := index
	if !strings.ContainsRune(index, '?') {
		dsn = "file:" + index + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)&_pragma=mmap_size(134217728)"
	}
	indexDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	indexDB.SetMaxOpenConns(8)
	indexDB.SetMaxIdleConns(4)
	t := &Traffic{dir: dir, addr: addr, db: indexDB, closed: make(chan struct{}), blobGCGrace: blobGCGracePeriod, now: time.Now, loop: newLoopPreemptor(time.Now)}
	if err := t.initIndex(); err != nil {
		indexDB.Close()
		return nil, err
	}

	proxy, err := mproxy.NewProxy(&mproxy.Options{
		Addr:        addr,
		SslInsecure: true,
		CaRootPath:  filepath.Join(dir, "_ca"),
	})
	if err != nil {
		indexDB.Close()
		return nil, err
	}
	// Targets are dialed directly unless a global egress proxy is set: the
	// library default consults the environment, which would silently route
	// captures through an unrelated system proxy.
	proxy.SetUpstreamProxy(func(*http.Request) (*url.URL, error) { return t.upstream.Load(), nil })
	proxy.SetShouldInterceptRule(func(req *http.Request) bool {
		_, tunneled := t.pass.Load(hostOnly(req.Host))
		return !tunneled
	})
	proxy.AddAddon(&sink{t: t})
	t.proxy = proxy
	t.startBatchWriter()
	return t, nil
}

// initIndex pins one connection to configure and migrate the database.
// auto_vacuum only takes effect while the file holds no tables, and only through
// the VACUUM that follows it, so both steps must not be split across pooled
// connections.
func (t *Traffic) initIndex() error {
	ctx := context.Background()
	conn, err := t.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, pragma := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`PRAGMA synchronous=NORMAL`,
		`PRAGMA temp_store=MEMORY`,
		`PRAGMA cache_size=-32000`,
		`PRAGMA mmap_size=134217728`,
	} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return err
		}
	}
	var tables int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&tables); err != nil {
		return err
	}
	if tables == 0 {
		for _, stmt := range []string{`PRAGMA auto_vacuum=incremental`, `VACUUM`} {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	var mode int
	if err := conn.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		return err
	}
	t.incrementalVacuum = mode == autoVacuumIncremental
	if !t.incrementalVacuum {
		log.Printf("[traffic] index database does not have incremental vacuum enabled (auto_vacuum=%d): deleting traffic will not shrink index.sqlite; run one storage compaction to convert it", mode)
	}
	if _, err := conn.ExecContext(ctx, indexSchema); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, ftsSchema); err != nil {
		log.Printf("[traffic] full-text index unavailable; body search will be disabled (metadata search is unaffected): %v", err)
		return nil
	}
	t.fts = true
	return nil
}

// hostOnly strips an optional port so CONNECT ("host:443") and URL hosts key
// the passthrough set identically.
func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

// ProxyAddr is the URL agents set as HTTP(S)_PROXY. A bare ":port" binds all
// interfaces, so the consumable URL still points at loopback.
func (t *Traffic) ProxyAddr() string {
	if strings.HasPrefix(t.addr, ":") {
		return "http://127.0.0.1" + t.addr
	}
	return "http://" + t.addr
}

// SetUpstreamProxy installs or clears the global egress proxy. The swap is
// atomic and applies from the next connection on.
func (t *Traffic) SetUpstreamProxy(raw string) error {
	if strings.TrimSpace(raw) == "" {
		t.upstream.Store(nil)
		return nil
	}
	parsed, err := ValidateProxyURL(raw)
	if err != nil {
		return err
	}
	t.upstream.Store(parsed)
	return nil
}

// ValidateProxyURL checks an http/https/socks5 proxy URL with a host. Callers
// use it to validate a persisted setting while capture is switched off.
func ValidateProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse proxy address %q: %w", raw, err)
	}
	switch parsed.Scheme {
	case "http", "https", "socks5":
	case "":
		return nil, fmt.Errorf("proxy %q is missing a scheme (use http://, https://, or socks5://)", raw)
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (use http, https, or socks5)", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("proxy %q is missing a host", raw)
	}
	return parsed, nil
}

// CACertPath is the PEM certificate clients must trust for HTTPS interception.
func (t *Traffic) CACertPath() string {
	return filepath.Join(t.dir, "_ca", "mitmproxy-ca-cert.pem")
}

// Start runs the proxy and blocks; run it in a goroutine.
func (t *Traffic) Start() error { return t.proxy.Start() }

// Flush waits until all previously queued observed exchanges are committed.
// Callers must not hold wmu because the background writer acquires it per batch.
func (t *Traffic) Flush() {
	_ = t.FlushContext(context.Background())
}

// FlushContext waits until all observed exchanges queued prior to the call are
// committed in SQLite, or returns ctx.Err() if ctx expires first. Callers must
// not hold wmu.
func (t *Traffic) FlushContext(ctx context.Context) error {
	if t == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.batchMu.Lock()
	if t.batchCh == nil {
		t.batchMu.Unlock()
		return nil
	}
	target := t.batchEnqueued
	if t.batchCommitted >= target {
		t.batchMu.Unlock()
		return nil
	}
	done := make(chan struct{})
	t.batchWaiters = append(t.batchWaiters, flushWaiter{target: target, ch: done})
	t.batchMu.Unlock()

	t.signalBatchWriter()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CountNoFlush returns the number of recorded exchanges without issuing a
// redundant batch flush barrier.
func (t *Traffic) CountNoFlush() (int, error) {
	if t == nil || t.db == nil {
		return 0, nil
	}
	var n int
	err := t.db.QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&n)
	return n, err
}

func (t *Traffic) startBatchWriter() {
	t.batchMu.Lock()
	t.batchCh = make(chan struct{}, 1)
	t.batchSpaceCh = make(chan struct{})
	t.batchClosed = false
	t.batchMu.Unlock()
	t.batchWG.Add(1)
	go t.runBatchWriter()
}

func (t *Traffic) signalBatchWriter() {
	if t.batchCh == nil {
		return
	}
	select {
	case t.batchCh <- struct{}{}:
	default:
	}
}

func (t *Traffic) stopBatchWriter() {
	if t == nil {
		return
	}
	t.batchMu.Lock()
	if !t.batchClosed && t.batchCh != nil {
		t.batchClosed = true
		if t.batchSpaceCh != nil {
			close(t.batchSpaceCh)
			t.batchSpaceCh = nil
		}
	}
	t.batchMu.Unlock()
	t.signalBatchWriter()
	t.batchWG.Wait()
}

func (t *Traffic) isBatchClosed() bool {
	t.batchMu.Lock()
	closed := t.batchClosed
	t.batchMu.Unlock()
	return closed
}

func (t *Traffic) enqueueObserved(item *pendingExchange) error {
	for {
		t.batchMu.Lock()
		if t.batchClosed || t.batchCh == nil || t.stopping() {
			t.batchMu.Unlock()
			return fmt.Errorf("traffic recording store is closed")
		}
		if len(t.batchPending) < observedQueueCap {
			t.batchEnqueued++
			item.seq = t.batchEnqueued
			t.batchPending = append(t.batchPending, item)
			notify := len(t.batchPending) == 1 || len(t.batchPending) >= observedBatchSize
			t.batchMu.Unlock()
			if notify {
				t.signalBatchWriter()
			}
			return nil
		}
		space := t.batchSpaceCh
		t.batchMu.Unlock()

		t.signalBatchWriter()
		select {
		case <-space:
		case <-t.closed:
			return fmt.Errorf("traffic recording store is closed")
		}
	}
}

// collectSatisfiedWaitersLocked detaches waiters whose target sequence is
// already committed. Callers must hold batchMu and close the returned channels
// after releasing batchMu.
func (t *Traffic) collectSatisfiedWaitersLocked() []chan struct{} {
	if len(t.batchWaiters) == 0 {
		return nil
	}
	var ready []chan struct{}
	kept := t.batchWaiters[:0]
	for _, w := range t.batchWaiters {
		if t.batchCommitted >= w.target {
			ready = append(ready, w.ch)
		} else {
			kept = append(kept, w)
		}
	}
	clear(t.batchWaiters[len(kept):])
	t.batchWaiters = kept
	return ready
}

// flushOneBatchLocked commits up to maxBatch queued items while the caller
// already holds wmu. Returns the number of committed items.
func (t *Traffic) flushOneBatchLocked(maxBatch int) int {
	t.batchMu.Lock()
	if len(t.batchPending) == 0 {
		ready := t.collectSatisfiedWaitersLocked()
		t.batchMu.Unlock()
		for _, ch := range ready {
			close(ch)
		}
		return 0
	}
	n := len(t.batchPending)
	if maxBatch > 0 && n > maxBatch {
		n = maxBatch
	}
	batch := make([]*pendingExchange, n)
	copy(batch, t.batchPending[:n])
	rem := copy(t.batchPending, t.batchPending[n:])
	clear(t.batchPending[rem:])
	t.batchPending = t.batchPending[:rem]
	if t.batchSpaceCh != nil {
		close(t.batchSpaceCh)
		t.batchSpaceCh = make(chan struct{})
	}
	t.batchMu.Unlock()

	t.commitBatchLocked(batch)
	lastSeq := batch[len(batch)-1].seq

	t.batchMu.Lock()
	if lastSeq > t.batchCommitted {
		t.batchCommitted = lastSeq
	}
	ready := t.collectSatisfiedWaitersLocked()
	t.batchMu.Unlock()
	for _, ch := range ready {
		close(ch)
	}
	return len(batch)
}

// drainBatchLocked flushes every pending observed exchange into SQLite while
// the caller holds wmu. This eliminates the window where a queued write could
// commit after a deletion releases wmu.
func (t *Traffic) drainBatchLocked() {
	if t == nil {
		return
	}
	for {
		if t.flushOneBatchLocked(observedBatchSize) == 0 {
			return
		}
	}
}

func (t *Traffic) runBatchWriter() {
	defer t.batchWG.Done()

	timer := time.NewTimer(observedFlushInterval)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	timerRunning := false

	startTimer := func() {
		if !timerRunning {
			timer.Reset(observedFlushInterval)
			timerRunning = true
		}
	}
	stopTimer := func() {
		if timerRunning {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerRunning = false
		}
	}

	for {
		t.batchMu.Lock()
		pendingLen := len(t.batchPending)
		ready := t.collectSatisfiedWaitersLocked()
		hasWaiters := len(t.batchWaiters) > 0
		closed := t.batchClosed
		var remainingWaiters []chan struct{}
		if closed && pendingLen == 0 && len(t.batchWaiters) > 0 {
			for _, w := range t.batchWaiters {
				remainingWaiters = append(remainingWaiters, w.ch)
			}
			clear(t.batchWaiters)
			t.batchWaiters = nil
		}
		t.batchMu.Unlock()

		for _, ch := range ready {
			close(ch)
		}
		if closed && pendingLen == 0 {
			stopTimer()
			for _, ch := range remainingWaiters {
				close(ch)
			}
			return
		}

		if pendingLen >= observedBatchSize || (pendingLen > 0 && (hasWaiters || closed)) {
			stopTimer()
			t.wmu.Lock()
			t.flushOneBatchLocked(observedBatchSize)
			t.wmu.Unlock()
			continue
		}

		if pendingLen > 0 {
			startTimer()
			select {
			case <-t.batchCh:
			case <-timer.C:
				timerRunning = false
				t.wmu.Lock()
				t.flushOneBatchLocked(observedBatchSize)
				t.wmu.Unlock()
			}
			continue
		}

		stopTimer()
		<-t.batchCh
	}
}

func (t *Traffic) commitBatchLocked(batch []*pendingExchange) {
	if len(batch) == 0 {
		return
	}
	if err := t.insertExchanges(batch); err != nil {
		log.Printf("[traffic] failed to commit observed batch (%d items): %v", len(batch), err)
		// Retry individually so one failing row does not discard healthy siblings.
		for _, item := range batch {
			if ierr := t.insertExchanges([]*pendingExchange{item}); ierr != nil {
				log.Printf("[traffic] failed to ingest observed %s: %v", item.rawURL, ierr)
			} else {
				t.batchTxCount.Add(1)
			}
		}
		return
	}
	t.batchTxCount.Add(1)
}

// Close drains queued writes, stops background work, and closes the index.
func (t *Traffic) Close() error {
	t.stopBatchWriter()
	if t.closed != nil {
		t.closeOnce.Do(func() { close(t.closed) })
	}
	t.reaping.Wait()
	if t.db == nil {
		return nil
	}
	t.wmu.Lock()
	err := t.db.Close()
	t.wmu.Unlock()
	return err
}

// stopping reports whether Close has been called.
func (t *Traffic) stopping() bool {
	select {
	case <-t.closed:
		return true
	default:
		return false
	}
}

// DB exposes the index for diagnostics and tests after flushing pending writes.
func (t *Traffic) DB() *sql.DB {
	t.Flush()
	return t.db
}

// sink records completed exchanges.
type sink struct {
	mproxy.BaseAddon
	t *Traffic
}

func (s *sink) Request(f *mproxy.Flow) {
	if f == nil || f.Request == nil || s.t == nil || s.t.loop == nil {
		return
	}
	if msg := s.t.loop.check(f.Request); msg != "" {
		f.Response = makePreemptedResponse(msg)
	}
}

func (s *sink) Response(f *mproxy.Flow) {
	if f.Request == nil || f.Response == nil {
		return
	}
	if f.Response.Header != nil && f.Response.Header.Get(ProxyLoopPreemptHeader) != "" {
		return
	}
	if s.t.loop != nil {
		s.t.loop.observe(f)
	}
	s.t.record(f)
}

func (s *sink) RequestError(f *mproxy.Flow, err error) { s.t.maybePassthrough(f, err) }

// maybePassthrough tunnels a host transparently, but only when the interception
// layer caused the failure; a target that is merely down would fail either way
// and should keep its recording.
func (t *Traffic) maybePassthrough(f *mproxy.Flow, err error) {
	if err == nil || f == nil || f.Request == nil || f.Request.URL == nil || !proxyCausedErr(err) {
		return
	}
	host := f.Request.URL.Hostname()
	if host == "" {
		return
	}
	if _, loaded := t.pass.LoadOrStore(host, struct{}{}); !loaded {
		log.Printf("[traffic] MITM with %s failed, falling back to passthrough (this host now connects straight to the target and is no longer recorded, but requests proceed normally): %v", host, err)
	}
}

// proxyCausedErr classifies an error as interception-side rather than
// target-side.
func proxyCausedErr(err error) bool {
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"head request", "http2", "http/2", "protocol error", "protocol_error", "malformed"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// sanitize turns a host into a single safe path segment.
func sanitize(s string) string {
	out := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "?", "_", "*", "_", "\"", "_", "<", "_", ">", "_", "|", "_").Replace(s)
	if out == "" || out == "_" {
		return "root"
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}
