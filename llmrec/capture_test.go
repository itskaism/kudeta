// SPDX-License-Identifier: AGPL-3.0-or-later

package llmrec

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestCaptureFromAbsent(t *testing.T) {
	var nilCtx context.Context
	if CaptureFrom(nilCtx) != nil {
		t.Fatal("nil context returned a capture")
	}
	if CaptureFrom(context.Background()) != nil {
		t.Fatal("bare context returned a capture")
	}
}

func TestNilCaptureIsInert(t *testing.T) {
	var c *Capture
	c.SetRequest("body")
	if c.RawRequest() != "" || c.RawResponse() != "" {
		t.Fatal("nil capture stored data")
	}
	if c.Attempts() != nil {
		t.Fatal("nil capture listed attempts")
	}
	rc := io.NopCloser(strings.NewReader("x"))
	if got := c.TeeResponse(200, rc); got != rc {
		t.Fatal("nil capture wrapped the body")
	}
}

func TestCaptureKeepsFirstRequestAndVerbatimStream(t *testing.T) {
	ctx, c := NewCapture(context.Background())
	if CaptureFrom(ctx) != c {
		t.Fatal("capture missing from its own context")
	}
	c.SetRequest(`{"n":1}`)
	c.SetRequest(`{"n":2}`)

	const sse = "event: message_start\ndata: {}\n\nevent: message_stop\ndata: {}\n\n"
	body := c.TeeResponse(200, io.NopCloser(strings.NewReader(sse)))
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != sse {
		t.Fatal("tee changed the caller's stream")
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if c.RawRequest() != `{"n":1}` {
		t.Fatalf("RawRequest()=%q", c.RawRequest())
	}
	if c.RawResponse() != sse {
		t.Fatalf("single attempt not verbatim: %q", c.RawResponse())
	}
	if attempts := c.Attempts(); len(attempts) != 1 || attempts[0].Status != 200 || attempts[0].Body != sse {
		t.Fatalf("Attempts()=%+v", attempts)
	}
}

func TestCaptureKeepsEveryRetryInOrder(t *testing.T) {
	_, c := NewCapture(context.Background())
	first := c.TeeResponse(429, io.NopCloser(strings.NewReader(`{"error":"rate_limit"}`)))
	if _, err := io.ReadAll(first); err != nil {
		t.Fatal(err)
	}
	second := c.TeeResponse(200, io.NopCloser(strings.NewReader("data: ok\n")))
	if _, err := io.ReadAll(second); err != nil {
		t.Fatal(err)
	}
	raw := c.RawResponse()
	if strings.Index(raw, "rate_limit") > strings.Index(raw, "data: ok") {
		t.Fatalf("attempt order lost: %q", raw)
	}
	for _, want := range []string{"attempt 1/2 — HTTP 429", "attempt 2/2 — HTTP 200"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %q in %q", want, raw)
		}
	}
	if !strings.Contains(raw, `{"error":"rate_limit"}`) || !strings.Contains(raw, "data: ok") {
		t.Fatalf("attempt body dropped: %q", raw)
	}
	attempts := c.Attempts()
	if len(attempts) != 2 || attempts[0].Status != 429 || attempts[1].Status != 200 {
		t.Fatalf("Attempts()=%+v", attempts)
	}
}

func TestCaptureEmptyBeforeUse(t *testing.T) {
	_, c := NewCapture(context.Background())
	if c.RawRequest() != "" || c.RawResponse() != "" || len(c.Attempts()) != 0 {
		t.Fatal("fresh capture not empty")
	}
}
