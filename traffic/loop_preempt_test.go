// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

func TestLoopPreemptorShortCircuitsStagnantEndpointAndResetsOnChange(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	lp := newLoopPreemptor(func() time.Time { return now })
	lp.setThreshold(3)

	mkFlow := func(path string, status int, body string) *mproxy.Flow {
		u, _ := url.Parse("https://app.example.com" + path)
		return &mproxy.Flow{
			Request: &mproxy.Request{Method: http.MethodGet, URL: u, Header: http.Header{}},
			Response: &mproxy.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       []byte(body),
			},
		}
	}

	// First 2 identical responses do not preempt yet.
	for i := range 2 {
		f := mkFlow("/api/items/1", 200, `{"items":[]}`)
		if msg := lp.check(f.Request); msg != "" {
			t.Fatalf("unexpected preemption on attempt %d: %s", i+1, msg)
		}
		lp.observe(f)
	}

	// Changing response resets the streak.
	lp.observe(mkFlow("/api/items/2", 200, `{"items":[1]}`))
	if msg := lp.check(mkFlow("/api/items/3", 200, "").Request); msg != "" {
		t.Fatalf("expected streak reset after differing response, got: %s", msg)
	}

	// Three consecutive identical responses trip preemption.
	for range 3 {
		lp.observe(mkFlow("/api/items/4", 404, `{"error":"not found"}`))
	}
	msg := lp.check(mkFlow("/api/items/5", 404, "").Request)
	if !strings.Contains(msg, "loop preempted") {
		t.Fatalf("expected preemption after threshold=3, got %q", msg)
	}
	resp := makePreemptedResponse(msg)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get(ProxyLoopPreemptHeader) != "1" {
		t.Fatalf("unexpected synthetic preempt response: status=%d hdr=%q", resp.StatusCode, resp.Header.Get(ProxyLoopPreemptHeader))
	}

	// A different endpoint stays unaffected.
	if other := lp.check(mkFlow("/api/health", 200, "").Request); other != "" {
		t.Fatalf("unrelated endpoint was preempted: %s", other)
	}

	// After cooldown elapses, the endpoint is admitted again.
	now = now.Add(defaultLoopPreemptCooldown + time.Second)
	if after := lp.check(mkFlow("/api/items/6", 200, "").Request); after != "" {
		t.Fatalf("expected preemption to clear after cooldown, got %q", after)
	}
}
