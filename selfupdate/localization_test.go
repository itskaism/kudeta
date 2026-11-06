// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"unicode"
)

func hasHangul(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) >= 0
}

func hasHan(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) >= 0
}

func assertKorean(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: want an error", label)
	}
	msg := err.Error()
	if !hasHangul(msg) {
		t.Errorf("%s: no Hangul: %q", label, msg)
	}
	if hasHan(msg) {
		t.Errorf("%s: Chinese remains: %q", label, msg)
	}
}

func TestURLGateErrorsAreKorean(t *testing.T) {
	err := checkURL(mustURL(t, "http://api.github.com/x"))
	assertKorean(t, "non-https", err)
	if !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("HTTPS marker missing: %q", err)
	}
	err = checkURL(mustURL(t, "https://evil.example/x"))
	assertKorean(t, "foreign host", err)
	if !strings.Contains(err.Error(), "GitHub") {
		t.Errorf("GitHub marker missing: %q", err)
	}
}

func TestFetchErrorsAreKorean(t *testing.T) {
	ctx := context.Background()
	assertKorean(t, "rate limit", errOf(FetchLatest(ctx, responding(http.StatusForbidden, ""))))
	assertKorean(t, "not found", errOf(FetchLatest(ctx, responding(http.StatusNotFound, ""))))
	assertKorean(t, "bad status", errOf(FetchLatest(ctx, responding(http.StatusBadGateway, ""))))
	assertKorean(t, "bad json", errOf(FetchLatest(ctx, responding(200, "{"))))
	assertKorean(t, "missing tag", errOf(FetchLatest(ctx, responding(200, "{}"))))
}

func TestStageErrorIsKorean(t *testing.T) {
	err := Stage(context.Background(), responding(200, ""), &Release{TagName: "v1.0.0"}, "0.9.0", nil)
	assertKorean(t, "missing asset", err)
}

func errOf(_ *Release, err error) error { return err }
