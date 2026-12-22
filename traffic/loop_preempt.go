// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/db"
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

const (
	// ProxyLoopPreemptHeader marks synthetic 429 responses returned directly by
	// the recording proxy when a stagnant request loop is preempted.
	ProxyLoopPreemptHeader = "X-Kudeta-Loop-Preempted"

	defaultLoopPreemptThreshold = 80
	defaultLoopPreemptCooldown  = 15 * time.Second
	maxTrackedLoopEndpoints     = 512
	loopBodyFingerprintBytes    = 512
)

type loopTrackEntry struct {
	sig         string
	count       int
	preemptedAt time.Time
	lastSeen    time.Time
}

type loopPreemptor struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	now       func() time.Time
	entries   map[string]*loopTrackEntry
}

func newLoopPreemptor(now func() time.Time) *loopPreemptor {
	threshold := defaultLoopPreemptThreshold
	if raw := strings.TrimSpace(os.Getenv("KUDETA_PROXY_LOOP_THRESHOLD")); raw != "" {
		low := strings.ToLower(raw)
		if low == "0" || low == "off" || low == "false" {
			threshold = 0
		} else if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			threshold = n
		}
	}
	if now == nil {
		now = time.Now
	}
	return &loopPreemptor{
		threshold: threshold,
		cooldown:  defaultLoopPreemptCooldown,
		now:       now,
		entries:   make(map[string]*loopTrackEntry),
	}
}

func (lp *loopPreemptor) setThreshold(n int) {
	if lp == nil {
		return
	}
	if n < 0 {
		n = 0
	}
	lp.mu.Lock()
	lp.threshold = n
	lp.entries = make(map[string]*loopTrackEntry)
	lp.mu.Unlock()
}

func loopEndpointKey(req *mproxy.Request) string {
	if req == nil || req.URL == nil {
		return ""
	}
	return strings.ToLower(req.URL.Hostname()) + "\x00" + strings.ToUpper(req.Method) + "\x00" + db.TemplatePath(req.URL.EscapedPath())
}

func loopResponseSignature(resp *mproxy.Response) string {
	if resp == nil {
		return ""
	}
	prefix := resp.Body
	if len(prefix) > loopBodyFingerprintBytes {
		prefix = prefix[:loopBodyFingerprintBytes]
	}
	sum := sha256.Sum256(prefix)
	loc := ""
	if resp.Header != nil {
		loc = resp.Header.Get("Location")
	}
	return fmt.Sprintf("%d|%d|%s|%s", resp.StatusCode, len(resp.Body), loc, hex.EncodeToString(sum[:8]))
}

// check returns a synthetic 429 message if req targets an endpoint currently
// under stagnant-loop preemption, or "" when the request should proceed.
func (lp *loopPreemptor) check(req *mproxy.Request) string {
	if lp == nil {
		return ""
	}
	key := loopEndpointKey(req)
	if key == "" {
		return ""
	}
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.threshold <= 0 {
		return ""
	}
	ent, ok := lp.entries[key]
	if !ok || ent.preemptedAt.IsZero() {
		return ""
	}
	now := lp.now()
	if now.Sub(ent.preemptedAt) >= lp.cooldown {
		// Cooldown elapsed: allow a fresh probe and reset the counter.
		delete(lp.entries, key)
		return ""
	}
	ent.lastSeen = now
	return fmt.Sprintf("[KUDETA-PROXY: loop preempted after %d identical responses on %s %s; change approach or wait %s]",
		ent.count, strings.ToUpper(req.Method), db.TemplatePath(req.URL.EscapedPath()), lp.cooldown)
}

// observe records one real upstream response and trips preemption once
// consecutive identical responses hit threshold.
func (lp *loopPreemptor) observe(f *mproxy.Flow) {
	if lp == nil || f == nil || f.Request == nil || f.Response == nil {
		return
	}
	if f.Response.Header != nil && f.Response.Header.Get(ProxyLoopPreemptHeader) != "" {
		return
	}
	key := loopEndpointKey(f.Request)
	if key == "" {
		return
	}
	sig := loopResponseSignature(f.Response)

	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.threshold <= 0 {
		return
	}
	now := lp.now()
	ent, ok := lp.entries[key]
	if !ok {
		if len(lp.entries) >= maxTrackedLoopEndpoints {
			lp.evictOldestLocked()
		}
		lp.entries[key] = &loopTrackEntry{sig: sig, count: 1, lastSeen: now}
		return
	}
	ent.lastSeen = now
	if ent.sig != sig {
		ent.sig = sig
		ent.count = 1
		ent.preemptedAt = time.Time{}
		return
	}
	ent.count++
	if ent.count >= lp.threshold && ent.preemptedAt.IsZero() {
		ent.preemptedAt = now
	}
}

func (lp *loopPreemptor) evictOldestLocked() {
	oldestKey := ""
	var oldest time.Time
	for k, e := range lp.entries {
		if oldestKey == "" || e.lastSeen.Before(oldest) {
			oldestKey = k
			oldest = e.lastSeen
		}
	}
	if oldestKey != "" {
		delete(lp.entries, oldestKey)
	}
}

// SetLoopPreemptThreshold configures the proxy's stagnant HTTP loop threshold
// (0 disables preemption) and resets tracked endpoint streaks.
func (t *Traffic) SetLoopPreemptThreshold(n int) {
	if t == nil || t.loop == nil {
		return
	}
	t.loop.setThreshold(n)
}

func makePreemptedResponse(msg string) *mproxy.Response {
	h := http.Header{}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set(ProxyLoopPreemptHeader, "1")
	h.Set("Retry-After", strconv.Itoa(int(defaultLoopPreemptCooldown.Seconds())))
	return &mproxy.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     h,
		Body:       []byte(msg),
	}
}
