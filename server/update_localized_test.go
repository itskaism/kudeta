// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Update progress and errors render directly in the settings card, so they
// stay Korean.

func TestUpdateMessageConstantsLocalized(t *testing.T) {
	for label, msg := range map[string]string{
		"updateMsgPreparing":          updateMsgPreparing,
		"updateMsgFailed":             updateMsgFailed,
		"updateMsgStaged":             updateMsgStaged,
		"updateErrInProgress":         updateErrInProgress,
		"updateErrRollbackInProgress": updateErrRollbackInProgress,
	} {
		assertKoreanError(t, label, msg)
	}

	notRelease := fmt.Sprintf(updateErrNotReleaseFmt, "v0.0.0-dev")
	assertKoreanError(t, "notRelease", notRelease)
	if !strings.Contains(notRelease, "v0.0.0-dev") {
		t.Fatalf("version placeholder lost: %q", notRelease)
	}
	latest := fmt.Sprintf(updateErrAlreadyLatestFmt, "v1.2.3")
	assertKoreanError(t, "alreadyLatest", latest)
	if !strings.Contains(latest, "v1.2.3") {
		t.Fatalf("version placeholder lost: %q", latest)
	}
}

func TestUpdateHubPublishesLocalizedProgress(t *testing.T) {
	h := &updateHub{subs: map[chan updateProgress]struct{}{}}
	if !h.begin("v1.2.3") {
		t.Fatal("first begin should win")
	}
	cur, running := h.snapshot()
	if !running || cur.Message != updateMsgPreparing {
		t.Fatalf("running=%v message=%q", running, cur.Message)
	}
	if h.begin("v1.2.4") {
		t.Fatal("second begin while running should fail")
	}
	h.finish(errors.New("download failed"))
	cur, running = h.snapshot()
	if running || cur.Message != updateMsgFailed {
		t.Fatalf("running=%v message=%q", running, cur.Message)
	}
	h.finish(nil)
	cur, _ = h.snapshot()
	if cur.Message != updateMsgStaged {
		t.Fatalf("message=%q", cur.Message)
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
	msg := decodeErrorField(t, rec.Body.Bytes())
	if msg != updateErrRollbackInProgress {
		t.Fatalf("error = %q, want %q", msg, updateErrRollbackInProgress)
	}
	assertKoreanError(t, "rollback-in-progress", msg)
}
