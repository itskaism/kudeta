// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDeepenFindingBodyTooLarge drives the 413 path. It fails inside
// MaxBytesReader before touching the database, so an empty Server suffices.
func TestDeepenFindingBodyTooLarge(t *testing.T) {
	s := &Server{}
	body := `{"description":"` + strings.Repeat("a", 33<<10) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/exploration/findings/1/deepen", strings.NewReader(body))
	req.SetPathValue("id", "1")
	recorder := httptest.NewRecorder()
	s.deepenFinding(recorder, req)

	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d (body %q)", recorder.Code, http.StatusRequestEntityTooLarge, recorder.Body.String())
	}
	decodeErrorField(t, recorder.Body.Bytes())
}
