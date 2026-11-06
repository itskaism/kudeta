// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// doJSON owns the HTTP-layer classification shared by every channel:
// transport faults, 408 and 429 and 5xx are retryable, other 4xx are not.

func reply(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDoJSONStatusClassification(t *testing.T) {
	cases := []struct {
		status    int
		permanent bool
		phrase    string
	}{
		{http.StatusTooManyRequests, false, "rate-limited the request"},
		{http.StatusRequestTimeout, false, "rate-limited the request"},
		{http.StatusInternalServerError, false, "returned an error"},
		{http.StatusBadGateway, false, "returned an error"},
		{http.StatusServiceUnavailable, false, "returned an error"},
		{http.StatusBadRequest, true, "rejected the request"},
		{http.StatusUnauthorized, true, "rejected the request"},
		{http.StatusForbidden, true, "rejected the request"},
		{http.StatusNotFound, true, "rejected the request"},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			srv := reply(t, tc.status, `{"detail":"upstream says no"}`)
			_, err := doJSON(context.Background(), http.MethodGet, srv.URL, nil, nil)
			if err == nil {
				t.Fatal("non-2xx returned no error")
			}
			if got := IsPermanent(err); got != tc.permanent {
				t.Fatalf("permanent = %v, want %v (%v)", got, tc.permanent, err)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(tc.status)) {
				t.Errorf("status code missing: %v", err)
			}
			if !strings.Contains(err.Error(), tc.phrase) {
				t.Errorf("classification phrase missing: %v", err)
			}
			// The peer's explanation has to reach the operator.
			if !strings.Contains(err.Error(), "upstream says no") {
				t.Errorf("response snippet missing: %v", err)
			}
		})
	}
}

func TestDoJSONSuccessReturnsBody(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
		srv := reply(t, status, `payload`)
		got, err := doJSON(context.Background(), http.MethodGet, srv.URL, nil, nil)
		if err != nil {
			t.Fatalf("%d: %v", status, err)
		}
		if status != http.StatusNoContent && string(got) != "payload" {
			t.Errorf("%d: body = %q", status, got)
		}
	}
}

func TestDoJSONPayloadAndHeaders(t *testing.T) {
	var seen *http.Request
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		body, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()

	if _, err := doJSON(context.Background(), http.MethodPost, srv.URL,
		map[string]string{"X-Extra": "1"}, map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if seen.Method != http.MethodPost {
		t.Errorf("method = %q", seen.Method)
	}
	if got := seen.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("content type = %q", got)
	}
	if seen.Header.Get("X-Extra") != "1" {
		t.Error("custom header missing")
	}
	if string(body) != `{"a":1}` {
		t.Errorf("body = %q", body)
	}
}

// Custom headers are applied after the built-in content type, so a channel
// that wants another type wins.
func TestDoJSONHeaderCanOverrideContentType(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Content-Type")
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	if _, err := doJSON(context.Background(), http.MethodPost, srv.URL,
		map[string]string{"Content-Type": "application/vnd.x"}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if got != "application/vnd.x" {
		t.Errorf("content type = %q", got)
	}
}

func TestDoJSONNilPayloadSendsNoBody(t *testing.T) {
	var body []byte
	var contentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		contentType = r.Header.Get("Content-Type")
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	if _, err := doJSON(context.Background(), http.MethodGet, srv.URL, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(body) != 0 {
		t.Errorf("body = %q", body)
	}
	if contentType != "" {
		t.Errorf("content type = %q", contentType)
	}
}

func TestDoJSONSnippetIsSingleLineAndBounded(t *testing.T) {
	long := strings.Repeat("x", 5000)
	srv := reply(t, http.StatusInternalServerError, "line1\nline2\r\n\tline3 "+long)
	_, err := doJSON(context.Background(), http.MethodGet, srv.URL, nil, nil)
	if err == nil {
		t.Fatal("500 returned no error")
	}
	msg := err.Error()
	if strings.ContainsAny(msg, "\r\n\t") {
		t.Errorf("message is not one line: %q", msg)
	}
	if len(msg) > 400 {
		t.Errorf("message is %d bytes, snippet did not bound it", len(msg))
	}
}

func TestDoJSONCapsResponseRead(t *testing.T) {
	srv := reply(t, http.StatusBadRequest, strings.Repeat("A", 1<<20))
	_, err := doJSON(context.Background(), http.MethodGet, srv.URL, nil, nil)
	if err == nil {
		t.Fatal("400 returned no error")
	}
	if len(err.Error()) > 400 {
		t.Errorf("error is %d bytes; the read was not capped", len(err.Error()))
	}
}

func TestDoJSONMarshalFailureIsPermanent(t *testing.T) {
	// A channel value cannot be marshalled, which is a local bug.
	_, err := doJSON(context.Background(), http.MethodPost, "https://example.com/hook", nil, make(chan int))
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent error, got %v", err)
	}
	if !strings.Contains(err.Error(), "could not build the request body") {
		t.Errorf("message = %v", err)
	}
}

func TestDoJSONBadRequestURLIsPermanentAndRedacted(t *testing.T) {
	_, err := doJSON(context.Background(), http.MethodPost, "http://[::1/?access_token="+leakToken, nil, nil)
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent error, got %v", err)
	}
	if !strings.Contains(err.Error(), "request address is invalid") {
		t.Errorf("message = %v", err)
	}
	if strings.Contains(err.Error(), leakToken) {
		t.Errorf("credential leaked: %v", err)
	}
}

func TestDoJSONTransportFailureIsRetryable(t *testing.T) {
	// Port 1 on loopback refuses connections.
	_, err := doJSON(context.Background(), http.MethodGet, "http://127.0.0.1:1/hook", nil, nil)
	if err == nil {
		t.Fatal("unreachable endpoint returned no error")
	}
	if IsPermanent(err) {
		t.Fatalf("transport failures are retryable: %v", err)
	}
	if !strings.Contains(err.Error(), "request failed") {
		t.Errorf("message = %v", err)
	}
}

func TestDoJSONHonoursContextCancellation(t *testing.T) {
	srv := reply(t, http.StatusOK, "{}")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := doJSON(ctx, http.MethodGet, srv.URL, nil, nil)
	if err == nil {
		t.Fatal("cancelled request returned no error")
	}
	if IsPermanent(err) {
		t.Error("cancellation is retryable")
	}
}

// Same-host hops are fine, but the chain must stop at five or a redirect loop
// hangs the delivery.
func TestDoJSONRedirectLimit(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n int
		if _, err := fmt.Sscanf(r.URL.Path, "/r/%d", &n); err == nil && n < 10 {
			http.Redirect(w, r, fmt.Sprintf("/r/%d", n+1), http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()

	_, err := doJSON(context.Background(), http.MethodGet, srv.URL+"/r/0", nil, nil)
	if err == nil {
		t.Fatal("unbounded redirect chain accepted")
	}
	if !strings.Contains(err.Error(), "too many redirects") {
		t.Errorf("message = %v", err)
	}
}
