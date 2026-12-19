// SPDX-License-Identifier: AGPL-3.0-or-later
// Transport wire capture: both directions stay byte-identical, and a quota 429
// is rewritten in place without losing the body.

package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/llmrec"
)

func TestCaptureTransportPreservesWireBodies(t *testing.T) {
	const frames = "event: start\ndata: {\"n\":1}\n\nevent: stop\ndata: {}\n\n"
	var gotPath, received string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("server read: %v", err)
		}
		received = string(body)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, frames)
	}))
	defer srv.Close()

	client, err := quotaAwareHTTPClient("", "", nil)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	const sent = `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"t","input_schema":{}}]}`
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/stream", strings.NewReader(sent))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	ctx, capt := llmrec.NewCapture(req.Context())
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(body) != frames {
		t.Fatal("capture altered the delivered stream")
	}
	if gotPath != "/stream" {
		t.Fatalf("path = %q", gotPath)
	}
	if received != sent {
		t.Fatalf("server saw %q, want %q", received, sent)
	}
	if capt.RawRequest() != received {
		t.Fatalf("RawRequest = %q, want the exact server bytes", capt.RawRequest())
	}
	if capt.RawResponse() != frames {
		t.Fatalf("RawResponse = %q, want the raw frames", capt.RawResponse())
	}
}

func TestProviderSessionHeaderCarriesContextID(t *testing.T) {
	var seen string
	transport := quotaAwareTransport{
		sessionHeaderKey: "x-session",
		base: stubTransport(func(req *http.Request) (*http.Response, error) {
			seen = req.Header.Get("x-session")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	ctx := transcript.WithSessionID(context.Background(), "exp7-worker-i3")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.invalid", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if seen != "exp7-worker-i3" {
		t.Fatalf("header = %q, want the context session id", seen)
	}

	// A context without an id sends nothing.
	bare, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://example.invalid", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err = transport.RoundTrip(bare)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if seen != "" {
		t.Fatalf("header = %q without a session id", seen)
	}
}

func TestCaptureTransportQuotaRewriteKeepsBody(t *testing.T) {
	const body = `{"error":{"message":"insufficient_quota","type":"billing"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	client, err := quotaAwareHTTPClient("", "", nil)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	ctx, capt := llmrec.NewCapture(req.Context())
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	if capt.RawResponse() != body {
		t.Fatalf("RawResponse = %q, want %q", capt.RawResponse(), body)
	}
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read replacement: %v", err)
	}
	if string(rest) != body {
		t.Fatalf("replacement body = %q, want unchanged", rest)
	}
}

func TestCaptureTransportAbsentStillRewritesQuota(t *testing.T) {
	const body = `{"code":"quota_exceeded"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	client, err := quotaAwareHTTPClient("", "", nil)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	resp, err := client.Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if resp.StatusCode != http.StatusPaymentRequired || string(got) != body {
		t.Fatalf("status/body = %d/%q, want 402 and the original body", resp.StatusCode, got)
	}
}
