// SPDX-License-Identifier: AGPL-3.0-or-later
// Session-id header injection through the quota-aware transport.

package agent

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/transcript"
)

type headerCaptureTransport struct{ seen *http.Request }

func (f *headerCaptureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.seen = req
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
}

func sessionHeaderRequest(ctx context.Context) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.example.com/v1/messages", strings.NewReader("{}"))
	return req
}

func TestSessionHeaderInjection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		header   string
		session  string
		wantSeen string
	}{
		{"injected", "x-session-id", "conv-42", "conv-42"},
		{"empty key", "", "conv-42", ""},
		{"no session", "x-session-id", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &headerCaptureTransport{}
			transport := quotaAwareTransport{base: base, sessionHeaderKey: tc.header}
			ctx := context.Background()
			if tc.session != "" {
				ctx = transcript.WithSessionID(ctx, tc.session)
			}
			if _, err := transport.RoundTrip(sessionHeaderRequest(ctx)); err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}
			if got := base.seen.Header.Get("x-session-id"); got != tc.wantSeen {
				t.Fatalf("x-session-id = %q, want %q", got, tc.wantSeen)
			}
		})
	}
}
