// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Mention failures reach the chat composer, so every response branch must stay
// Korean. Wire labels and the agent-facing snapshot preamble intentionally keep
// their original language and are not checked here.

func TestChatMentionErrorsLocalized(t *testing.T) {
	for label, message := range map[string]string{
		"badID":       errChatMentionBadID,
		"tooMany":     errChatMentionTooMany,
		"badSearch":   errChatMentionBadSearch,
		"dataUnavail": errChatMentionDataUnavail,
		"tooLarge":    errChatMentionTooLarge,
	} {
		assertKoreanError(t, label, message)
	}

	if _, err := parseChatMentions("@[漏洞#0]"); err == nil {
		t.Fatal("zero id accepted")
	} else {
		assertKoreanError(t, "parse.badID", err.Error())
	}

	var tooMany strings.Builder
	for i := 1; i <= maxChatMentions+1; i++ {
		fmt.Fprintf(&tooMany, "@[漏洞#%d] ", i)
	}
	if _, err := parseChatMentions(tooMany.String()); err == nil {
		t.Fatal("eleventh reference accepted")
	} else {
		assertKoreanError(t, "parse.tooMany", err.Error())
	}

	if _, err := composeChatMentionMessage(nil, "@[漏洞#1]"); err == nil {
		t.Fatal("reference resolved without a database")
	} else {
		assertKoreanError(t, "compose.dataUnavail", err.Error())
	}

	for _, query := range []string{"kind=unsupported", "q=" + url.QueryEscape(strings.Repeat("字", mentionSearchRunes+1))} {
		rec := httptest.NewRecorder()
		(&Server{}).searchChatMentions(rec, httptest.NewRequest("GET", "/api/chat/mentions?"+query, nil))
		if rec.Code != 400 {
			t.Fatalf("query %s: status=%d", query, rec.Code)
		}
		assertKoreanError(t, "search."+query, decodeErrorField(t, rec.Body.Bytes()))
	}

	for _, kind := range []string{"finding", "asset", "company", "endpoint", "ip", "app", "root_domain", "subdomain", "service"} {
		if chatMentionKindLabel[kind] == "" {
			t.Fatalf("missing display label for %s", kind)
		}
	}
	assertKoreanError(t, "notFound", fmt.Sprintf(errChatMentionNotFoundFmt, chatMentionKindLabel["finding"], 7))
}
