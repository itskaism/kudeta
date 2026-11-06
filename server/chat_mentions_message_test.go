// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestChatMentionRequiresDatabase(t *testing.T) {
	if _, err := composeChatMentionMessage(nil, "@[finding#1]"); err == nil {
		t.Fatal("reference resolved without a database")
	}
}

func TestSearchChatMentionsRejectsUnsupported(t *testing.T) {
	for _, query := range []string{"kind=unsupported", "q=" + url.QueryEscape(strings.Repeat("字", mentionSearchRunes+1))} {
		rec := httptest.NewRecorder()
		(&Server{}).searchChatMentions(rec, httptest.NewRequest("GET", "/api/chat/mentions?"+query, nil))
		if rec.Code != 400 {
			t.Fatalf("query %s: status=%d", query, rec.Code)
		}
	}
}
