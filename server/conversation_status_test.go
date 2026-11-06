// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"net/http"
	"testing"
)

// The list endpoint reports a live turn per conversation, and unrelated busy
// keys (for example a task run) must not leak into it.
func TestConversationListRunningState(t *testing.T) {
	s, _ := newRetestServer(t)
	var ids []int64
	for _, key := range []string{"auto", "reporter", "retester"} {
		thread, err := s.m.pg.CreateConversation(key, "runtime status test", nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, thread.ID)
	}
	t.Cleanup(func() {
		s.chatMu.Lock()
		clear(s.chatBusy)
		s.chatMu.Unlock()
		for _, id := range ids {
			_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id=$1`, id)
		}
	})

	verify := func(want map[int64]bool) {
		t.Helper()
		rec := retestRequest(s.pgListConversations, http.MethodGet, 0, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
		}
		var body struct {
			Conversations []conversationListItem `json:"conversations"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, item := range body.Conversations {
			expected, tracked := want[item.ID]
			if !tracked {
				continue
			}
			seen++
			if item.Running != expected {
				t.Fatalf("conversation %d running=%v want=%v", item.ID, item.Running, expected)
			}
			if item.Title != "runtime status test" {
				t.Fatalf("conversation %d title=%q", item.ID, item.Title)
			}
		}
		if seen != len(want) {
			t.Fatalf("listed %d tracked conversations, want %d", seen, len(want))
		}
	}

	verify(map[int64]bool{ids[0]: false, ids[1]: false, ids[2]: false})
	s.chatMu.Lock()
	s.chatBusy[s.convBusyKey(ids[1])] = true
	s.chatBusy[s.convBusyKey(ids[2])] = true
	s.chatBusy["unrelated-task"] = true
	s.chatMu.Unlock()
	verify(map[int64]bool{ids[0]: false, ids[1]: true, ids[2]: true})
	s.chatMu.Lock()
	clear(s.chatBusy)
	s.chatMu.Unlock()
	verify(map[int64]bool{ids[0]: false, ids[1]: false, ids[2]: false})
}
