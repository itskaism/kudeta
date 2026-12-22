// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestGatewayLoopPreemptorStopsStagnantWorkerLoop(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found"))
	}))
	defer upstream.Close()

	gw, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+upstream.URL)})
	gw.SetLoopPreemptThreshold(3)

	beforeTotal := TotalLoopPreemptions()
	for i := 1; i <= 3; i++ {
		status, _ := response(t, client, http.MethodGet, fmt.Sprintf("%s/items/%d", upstream.URL, i))
		if status != http.StatusNotFound {
			t.Fatalf("req %d status = %d, want 404", i, status)
		}
	}
	if upstreamHits.Load() != 3 {
		t.Fatalf("upstreamHits = %d, want 3", upstreamHits.Load())
	}

	req, err := http.NewRequest(http.MethodGet, upstream.URL+"/items/4", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("preempted request error: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4th request status = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("X-Kudeta-Loop-Preempted") != "1" {
		t.Fatalf("missing X-Kudeta-Loop-Preempted header: %v", resp.Header)
	}
	if upstreamHits.Load() != 3 {
		t.Fatalf("preempted request reached upstream (hits=%d)", upstreamHits.Load())
	}
	if TotalLoopPreemptions() <= beforeTotal {
		t.Fatalf("TotalLoopPreemptions did not increment: before=%d after=%d", beforeTotal, TotalLoopPreemptions())
	}
}
