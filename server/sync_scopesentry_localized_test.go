// SPDX-License-Identifier: AGPL-3.0-or-later
// ScopeSentry sync messages, formats and ingest parse errors stay Korean.

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Every user-facing ScopeSentry message — whether it becomes a writeErr body or
// an entry in the sync warnings/errors arrays — must be Korean. A literal
// reverted to Chinese fails the Hangul/Han check.
func TestSyncScopeSentryConstantsLocalized(t *testing.T) {
	cases := []struct {
		label string
		msg   string
	}{
		{"errSSDataSourceMissingFmt", errSSDataSourceMissingFmt},
		{"errSSDataSourceNoURLFmt", errSSDataSourceNoURLFmt},
		{"errSSListProjectsPrefix", errSSListProjectsPrefix},
		{"errSSParseProjectsPrefix", errSSParseProjectsPrefix},
		{"errSSListTasksPrefix", errSSListTasksPrefix},
		{"errSSParseTasksPrefix", errSSParseTasksPrefix},
		{"errSSDimension", errSSDimension},
		{"errSSTargetsEmpty", errSSTargetsEmpty},
		{"warnSSProjectMetaFmt", warnSSProjectMetaFmt},
		{"warnSSCompanyCreateFmt", warnSSCompanyCreateFmt},
		{"warnSSUnknownAssetPrefix", warnSSUnknownAssetPrefix},
		{"errSSFetchFmt", errSSFetchFmt},
		{"warnSSTruncatedFmt", warnSSTruncatedFmt},
		{"errSSParseSubdomainPrefix", errSSParseSubdomainPrefix},
		{"errSSParseAppPrefix", errSSParseAppPrefix},
		{"errSSParseServicePrefix", errSSParseServicePrefix},
	}
	for _, c := range cases {
		assertKoreanError(t, c.label, c.msg)
	}

	// The dimension validator's message carries both accepted enum values.
	if !strings.Contains(errSSDimension, "project") || !strings.Contains(errSSDimension, "task") {
		t.Fatalf("errSSDimension 이 enum 값을 잃었습니다: %q", errSSDimension)
	}
}

// The sync handler formats these strings, so the real Sprintf/Errorf result is
// run here: a changed verb order or a reverted literal surfaces as Korean-ness
// or substitution failure rather than as a stale constant inspection.
func TestSyncScopeSentryFormattedLocalized(t *testing.T) {
	ds := fmt.Errorf(errSSDataSourceMissingFmt, scopeSentryMCPName).Error()
	assertSSKoreanContains(t, "scopeSentryClient/missing", ds, "ScopeSentry")

	noURL := fmt.Errorf(errSSDataSourceNoURLFmt, scopeSentryMCPName).Error()
	assertSSKoreanContains(t, "scopeSentryClient/noURL", noURL, "URL")

	meta := fmt.Sprintf(warnSSProjectMetaFmt, "proj-1", errors.New("boom"))
	assertSSKoreanContains(t, "warnSSProjectMetaFmt", meta, "proj-1", "boom")

	company := fmt.Sprintf(warnSSCompanyCreateFmt, "ACME", errors.New("boom"))
	assertSSKoreanContains(t, "warnSSCompanyCreateFmt", company, "ACME")

	fetch := fmt.Sprintf(errSSFetchFmt, "subdomain", "t1", errors.New("boom"))
	assertSSKoreanContains(t, "errSSFetchFmt", fetch, "subdomain", "t1")

	truncated := fmt.Sprintf(warnSSTruncatedFmt, "app", "t1", syncMaxPerType)
	assertSSKoreanContains(t, "warnSSTruncatedFmt", truncated, "5000")
}

// Malformed JSON for each asset kind must fail in ssIngest before any store
// access, which keeps the parse-error prefixes pinned without a live store.
func TestSyncScopeSentryIngestParseErrorsLocalized(t *testing.T) {
	s := &Server{}
	bad := json.RawMessage("not json")
	for _, kind := range []string{"subdomain", "app", "service"} {
		got := s.ssIngest(nil, kind, bad, map[string]int{})
		if got == "" {
			t.Fatalf("%s: 깨진 JSON 인데 오류 문자열이 비었습니다", kind)
		}
		assertSSKoreanContains(t, "ssIngest/"+kind, got, kind)
	}
}

// assertSSKoreanContains requires the Korean check plus every expected
// substituted token.
func assertSSKoreanContains(t *testing.T, label, msg string, wants ...string) {
	t.Helper()
	assertKoreanError(t, label, msg)
	for _, want := range wants {
		if !strings.Contains(msg, want) {
			t.Fatalf("%s: %q 가 사라졌습니다: %q", label, want, msg)
		}
	}
}
