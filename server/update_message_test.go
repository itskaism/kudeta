// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/itskaism/kudeta/selfupdate"
)

func TestUpdateHubPublishesProgress(t *testing.T) {
	h := &updateHub{subs: map[chan updateProgress]struct{}{}}
	if !h.begin("v1.2.3") {
		t.Fatal("first begin should win")
	}
	cur, running := h.snapshot()
	if !running || cur.Phase != selfupdate.PhaseDownload {
		t.Fatalf("running=%v phase=%v", running, cur.Phase)
	}
	if h.begin("v1.2.4") {
		t.Fatal("second begin while running should fail")
	}
	h.finish(errors.New("download failed"))
	cur, running = h.snapshot()
	if running || cur.Phase != selfupdate.PhaseFailed {
		t.Fatalf("running=%v phase=%v", running, cur.Phase)
	}
	h.finish(nil)
	cur, _ = h.snapshot()
	if cur.Phase != selfupdate.PhaseStaged {
		t.Fatalf("phase=%v", cur.Phase)
	}
}

func TestUpdateRollbackRejectsWhileRunning(t *testing.T) {
	updHub.mu.Lock()
	prev := updHub.running
	updHub.running = true
	updHub.mu.Unlock()
	defer func() {
		updHub.mu.Lock()
		updHub.running = prev
		updHub.mu.Unlock()
	}()

	rec := httptest.NewRecorder()
	(&Server{}).updateRollback(rec, httptest.NewRequest(http.MethodPost, "/api/update/rollback", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %s)", rec.Code, rec.Body.Bytes())
	}
	decodeErrorField(t, rec.Body.Bytes())
}
