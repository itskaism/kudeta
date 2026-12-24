// SPDX-License-Identifier: AGPL-3.0-or-later
// Gateway-level stagnant HTTP loop preemption for isolated bwrap workers.

package egress

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultLoopPreemptThreshold = 80
	defaultLoopPreemptCooldown  = 15 * time.Second
	maxLoopBuckets              = 1024
	loopBodyFingerprintBytes    = 512
)

var totalLoopPreemptions atomic.Int64

// TotalLoopPreemptions returns the process-wide count of synthetic 429
// preemptions issued by egress gateways for stagnant HTTP loops.
func TotalLoopPreemptions() int64 {
	return totalLoopPreemptions.Load()
}

type loopBucket struct {
	sig         string
	count       int
	preemptedAt time.Time
	lastSeen    time.Time
}

type gatewayLoopPreemptor struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	now       func() time.Time
	buckets   map[string]*loopBucket
}

func newGatewayLoopPreemptor(now func() time.Time) *gatewayLoopPreemptor {
	if now == nil {
		now = time.Now
	}
	thresh := defaultLoopPreemptThreshold
	if raw := strings.TrimSpace(os.Getenv("KUDETA_PROXY_LOOP_THRESHOLD")); raw != "" {
		low := strings.ToLower(raw)
		if low == "0" || low == "off" || low == "false" {
			thresh = 0
		} else if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			thresh = n
		}
	}
	return &gatewayLoopPreemptor{
		threshold: thresh,
		cooldown:  defaultLoopPreemptCooldown,
		now:       now,
		buckets:   make(map[string]*loopBucket),
	}
}

func (lp *gatewayLoopPreemptor) setThreshold(n int) {
	if n < 0 {
		n = 0
	}
	lp.mu.Lock()
	lp.threshold = n
	lp.buckets = make(map[string]*loopBucket)
	lp.mu.Unlock()
}

func (lp *gatewayLoopPreemptor) setCooldown(d time.Duration) {
	if d <= 0 {
		d = defaultLoopPreemptCooldown
	}
	lp.mu.Lock()
	lp.cooldown = d
	lp.mu.Unlock()
}

func normalizeLoopPath(rawPath string) string {
	if rawPath == "" {
		return "/"
	}
	parts := strings.Split(rawPath, "/")
	for i, seg := range parts {
		if seg == "" {
			continue
		}
		if isNumericOrHexToken(seg) {
			parts[i] = "{id}"
		}
	}
	return strings.Join(parts, "/")
}

func isNumericOrHexToken(s string) bool {
	if len(s) == 0 {
		return false
	}
	allDigits := true
	allHex := len(s) >= 8
	for _, r := range s {
		if r < '0' || r > '9' {
			allDigits = false
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == '-') {
			allHex = false
		}
	}
	return allDigits || allHex
}

func loopKey(method string, u *url.URL) string {
	if u == nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	if host == "" {
		return ""
	}
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = http.MethodGet
	}
	return m + " " + host + normalizeLoopPath(u.Path)
}

func loopResponseSig(status int, respLen int64, location string, prefix []byte) string {
	if len(prefix) > loopBodyFingerprintBytes {
		prefix = prefix[:loopBodyFingerprintBytes]
	}
	sum := sha256.Sum256(prefix)
	return fmt.Sprintf("%d|%d|%s|%s", status, respLen, location, hex.EncodeToString(sum[:8]))
}

func (lp *gatewayLoopPreemptor) check(method string, u *url.URL) string {
	if lp == nil {
		return ""
	}
	key := loopKey(method, u)
	if key == "" {
		return ""
	}
	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.threshold <= 0 {
		return ""
	}
	b, ok := lp.buckets[key]
	if !ok || b.preemptedAt.IsZero() {
		return ""
	}
	now := lp.now()
	if now.Sub(b.preemptedAt) >= lp.cooldown {
		// Cooldown elapsed: allow a fresh probe and reset the streak.
		delete(lp.buckets, key)
		return ""
	}
	b.lastSeen = now
	totalLoopPreemptions.Add(1)
	return fmt.Sprintf("stagnant HTTP loop preempted by egress gateway: %d consecutive identical responses for %s; pivot strategy or wait %s",
		b.count, key, lp.cooldown)
}

func (lp *gatewayLoopPreemptor) observe(method string, u *url.URL, status int, respLen int64, location string, bodyPrefix []byte) {
	if lp == nil || status <= 0 {
		return
	}
	key := loopKey(method, u)
	if key == "" {
		return
	}
	sig := loopResponseSig(status, respLen, location, bodyPrefix)
	now := lp.now()

	lp.mu.Lock()
	defer lp.mu.Unlock()
	if lp.threshold <= 0 {
		return
	}
	b, ok := lp.buckets[key]
	if !ok {
		if len(lp.buckets) >= maxLoopBuckets {
			lp.evictOldestLocked()
		}
		b = &loopBucket{sig: sig, count: 1, lastSeen: now}
		if b.count >= lp.threshold {
			b.preemptedAt = now
		}
		lp.buckets[key] = b
		return
	}
	b.lastSeen = now
	if b.sig != sig {
		b.sig = sig
		b.count = 1
		b.preemptedAt = time.Time{}
		return
	}
	b.count++
	if b.count >= lp.threshold && b.preemptedAt.IsZero() {
		b.preemptedAt = now
	}
}

func (lp *gatewayLoopPreemptor) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	for k, v := range lp.buckets {
		if oldestKey == "" || v.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.lastSeen
		}
	}
	if oldestKey != "" {
		delete(lp.buckets, oldestKey)
	}
}
