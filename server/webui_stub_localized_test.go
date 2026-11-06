// SPDX-License-Identifier: AGPL-3.0-or-later
// The default (non-embedded UI) build must answer with a Korean stub error.

//go:build !embedui

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWebUIStubErrorLocalized guards the no-embed stub's HTTP response: "/" must
// yield a Korean 404 body rather than the former Chinese one. This is the last
// user-facing error in server/ sent through http.Error instead of writeErr, so
// the writeErr sweeps never covered it. A re-sync that brings the Chinese literal
// back breaks this test.
func TestWebUIStubErrorLocalized(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	(&Server{}).webuiHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("상태 코드가 404 가 아닙니다: %d", rec.Code)
	}
	body := strings.TrimSpace(rec.Body.String())
	assertKoreanError(t, "webui.stub", body)
	// The command references stay verbatim; they are not translated.
	for _, want := range []string{"next dev", "-tags embedui"} {
		if !strings.Contains(body, want) {
			t.Fatalf("명령 참조 %q 가 응답에 없습니다: %q", want, body)
		}
	}
}
