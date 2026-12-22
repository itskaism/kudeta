// SPDX-License-Identifier: AGPL-3.0-or-later
// Gateway-level stagnant HTTP loop preemption for isolated bwrap workers.

package egress

import (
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
	loopPreemptWindow           = 2 * time.Minute
	maxLoopBuckets              = 1024
)

var totalLoopPreemptions atomic.Int64

// TotalLoopPreemptions returns the process-wide count of synthetic 429
// preemptions issued by egress gateways for stagnant HTTP loops.
func TotalLoopPreemptions() int64 {
	return totalLoopPreemptions.Load()
}

type loopBucket struct {
	lastStatus int
	streak     int
	lastSeen   time.Time
}

type gatewayLoopPreemptor struct {
	mu        sync.Mutex
	threshold int
	now       func() time.Time
	buckets   map[string]*loopBucket
}

func newGatewayLoopPreemptor(now func() time.Time) *gatewayLoopPreemptor {
	if now == nil {
		now = time.Now
	}
	thresh := defaultLoopPreemptThreshold
	if raw := strings.TrimSpace(os.Getenv("KUDETA_PROXY_LOOP_THRESHOLD")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			thresh = n
		}
	}
	return &gatewayLoopPreemptor{
		threshold: thresh,
		now:       now,
		buckets:   make(map[string]*loopBucket),
	}
}

func (lp *gatewayLoopPreemptor) setThreshold(n int) {
	lp.mu.Lock()
	lp.threshold = n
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
	if !ok {
		return ""
	}
	if lp.now().Sub(b.lastSeen) > loopPreemptWindow {
		delete(lp.buckets, key)
		return ""
	}
	if b.streak >= lp.threshold {
		totalLoopPreemptions.Add(1)
		return fmt.Sprintf("stagnant HTTP loop preempted by egress gateway: %d consecutive status %d responses for %s within %s; pivot strategy instead of repeating the same endpoint pattern",
			b.streak, b.lastStatus, key, loopPreemptWindow)
	}
	return ""
}

func (lp *gatewayLoopPreemptor) observe(method string, u *url.URL, status int) {
	if lp == nil || status <= 0 {
		return
	}
	key := loopKey(method, u)
	if key == "" {
		return
	}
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
		lp.buckets[key] = &loopBucket{
			lastStatus: status,
			streak:     1,
			lastSeen:   now,
		}
		return
	}
	if now.Sub(b.lastSeen) > loopPreemptWindow || b.lastStatus != status {
		b.lastStatus = status
		b.streak = 1
		b.lastSeen = now
		return
	}
	b.streak++
	b.lastSeen = now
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
