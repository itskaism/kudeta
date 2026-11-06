// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"testing"
	"time"
)

func TestConversationPinOrderingAndTitlePatch(t *testing.T) {
	d := openTaskDB(t)
	stamp := time.Now().UnixNano()
	first, err := d.CreateConversation("mainagent", fmt.Sprintf("pin-a-%d", stamp), nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.CreateConversation("mainagent", fmt.Sprintf("pin-b-%d", stamp), nil)
	if err != nil {
		_ = d.DeleteConversation(first.ID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteConversation(first.ID)
		_ = d.DeleteConversation(second.ID)
	})

	on := true
	first, err = d.UpdateConversation(first.ID, ConversationPatch{Pinned: &on})
	if err != nil || first == nil || !first.Pinned || first.PinnedAt == nil {
		t.Fatalf("pin first=%+v err=%v", first, err)
	}
	firstPin := *first.PinnedAt
	time.Sleep(5 * time.Millisecond)
	second, err = d.UpdateConversation(second.ID, ConversationPatch{Pinned: &on})
	if err != nil || second == nil || !second.Pinned {
		t.Fatalf("pin second=%+v err=%v", second, err)
	}

	title := "renamed while pinned"
	first, err = d.UpdateConversation(first.ID, ConversationPatch{Title: &title, Pinned: &on})
	if err != nil || first == nil {
		t.Fatal(err)
	}
	if first.Title != title || first.PinnedAt == nil || !first.PinnedAt.Equal(firstPin) {
		t.Fatalf("repeat pin changed time: %+v", first)
	}
	list, err := d.ListConversations()
	if err != nil {
		t.Fatal(err)
	}
	positions := map[int64]int{}
	for index, conversation := range list {
		positions[conversation.ID] = index
	}
	if positions[second.ID] >= positions[first.ID] {
		t.Fatalf("newer pin sorts later: second=%d first=%d", positions[second.ID], positions[first.ID])
	}

	if err := d.RenameConversation(second.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if reloaded, _ := d.GetConversation(second.ID); reloaded.Title != "renamed" {
		t.Fatalf("rename not applied: %+v", reloaded)
	}
	if err := d.TouchConversation(first.ID); err != nil {
		t.Fatal(err)
	}

	off := false
	first, err = d.UpdateConversation(first.ID, ConversationPatch{Pinned: &off})
	if err != nil || first == nil || first.Pinned || first.PinnedAt != nil {
		t.Fatalf("unpin first=%+v err=%v", first, err)
	}
	if missing, err := d.UpdateConversation(1<<62, ConversationPatch{Title: &title}); err != nil || missing != nil {
		t.Fatalf("missing conversation=%+v err=%v", missing, err)
	}
	if missing, err := d.GetConversation(1 << 62); err != nil || missing != nil {
		t.Fatalf("get missing=%+v err=%v", missing, err)
	}
}
