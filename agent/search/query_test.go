// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"strings"
	"testing"
	"time"
)

func TestParseRecency(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    Recency
		wantErr bool
	}{
		{"", RecencyNone, false},
		{"day", RecencyDay, false},
		{"WEEK", RecencyWeek, false},
		{" Month ", RecencyMonth, false},
		{"year", RecencyYear, false},
		{"decade", RecencyNone, true},
	} {
		got, err := ParseRecency(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseRecency(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Errorf("ParseRecency(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseQueryOperatorsAndBooleanLogic(t *testing.T) {
	raw := `site:https://www.Go.dev/doc/ -site:reddit.com inurl:security -inurl:draft intitle:"Memory Model" -intitle:deprecated filetype:.PDF after:2024-01-15 before:2025-12-31 "exact phrase" -"bad phrase" oauth OR oidc CVE-2025-1234 -noise`
	q := ParseQuery(raw, RecencyMonth)

	if len(q.Sites) != 1 || q.Sites[0] != "go.dev/doc" {
		t.Fatalf("Sites = %v, want [go.dev/doc]", q.Sites)
	}
	if len(q.ExcludedSites) != 1 || q.ExcludedSites[0] != "reddit.com" {
		t.Fatalf("ExcludedSites = %v, want [reddit.com]", q.ExcludedSites)
	}
	if len(q.InURL) != 1 || q.InURL[0] != "security" {
		t.Fatalf("InURL = %v, want [security]", q.InURL)
	}
	if len(q.ExcludedInURL) != 1 || q.ExcludedInURL[0] != "draft" {
		t.Fatalf("ExcludedInURL = %v, want [draft]", q.ExcludedInURL)
	}
	if len(q.InTitle) != 1 || q.InTitle[0] != "Memory Model" {
		t.Fatalf("InTitle = %v, want [Memory Model]", q.InTitle)
	}
	if len(q.ExcludedInTitle) != 1 || q.ExcludedInTitle[0] != "deprecated" {
		t.Fatalf("ExcludedInTitle = %v, want [deprecated]", q.ExcludedInTitle)
	}
	if len(q.FileTypes) != 1 || q.FileTypes[0] != "pdf" {
		t.Fatalf("FileTypes = %v, want [pdf]", q.FileTypes)
	}
	if q.After == nil || q.After.Format("2006-01-02") != "2024-01-15" {
		t.Fatalf("After = %v, want 2024-01-15", q.After)
	}
	if q.Before == nil || q.Before.Format("2006-01-02") != "2025-12-31" {
		t.Fatalf("Before = %v, want 2025-12-31", q.Before)
	}
	if len(q.Phrases) != 1 || q.Phrases[0] != "exact phrase" {
		t.Fatalf("Phrases = %v, want [exact phrase]", q.Phrases)
	}
	if len(q.ExcludedPhrases) != 1 || q.ExcludedPhrases[0] != "bad phrase" {
		t.Fatalf("ExcludedPhrases = %v, want [bad phrase]", q.ExcludedPhrases)
	}
	if len(q.ExcludedTerms) != 1 || q.ExcludedTerms[0] != "noise" {
		t.Fatalf("ExcludedTerms = %v, want [noise]", q.ExcludedTerms)
	}
	if len(q.OrGroups) != 1 || len(q.OrGroups[0]) != 2 || q.OrGroups[0][0] != "oauth" || q.OrGroups[0][1] != "oidc" {
		t.Fatalf("OrGroups = %v, want [[oauth oidc]]", q.OrGroups)
	}
	foundCVE := false
	for _, term := range q.Terms {
		if term == "CVE-2025-1234" {
			foundCVE = true
		}
	}
	if !foundCVE {
		t.Fatalf("Terms = %v, expected hyphenated token CVE-2025-1234 preserved", q.Terms)
	}
}

func TestProviderQueryRendering(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	qRecency := ParseQuery(`site:go.dev -site:old.go.dev "http client" OR transport filetype:pdf`, RecencyWeek)

	ddgQ, df := qRecency.RenderDDG(now)
	if df != "w" {
		t.Fatalf("RenderDDG df = %q, want w", df)
	}
	if !strings.Contains(ddgQ, "site:go.dev") || !strings.Contains(ddgQ, `"http client" OR transport`) || !strings.Contains(ddgQ, "filetype:pdf") {
		t.Fatalf("RenderDDG query = %q", ddgQ)
	}

	braveQ, freshness := qRecency.RenderBrave(now)
	if freshness != "pw" {
		t.Fatalf("RenderBrave freshness = %q, want pw", freshness)
	}
	if !strings.Contains(braveQ, "site:go.dev") {
		t.Fatalf("RenderBrave query = %q", braveQ)
	}

	tavQ, timeRange, _, _, inc, exc := qRecency.RenderTavily()
	if timeRange != "week" {
		t.Fatalf("RenderTavily timeRange = %q, want week", timeRange)
	}
	if len(inc) != 1 || inc[0] != "go.dev" {
		t.Fatalf("RenderTavily includeDomains = %v, want [go.dev]", inc)
	}
	if len(exc) != 1 || exc[0] != "old.go.dev" {
		t.Fatalf("RenderTavily excludeDomains = %v, want [old.go.dev]", exc)
	}
	if strings.Contains(tavQ, "site:go.dev") {
		t.Fatalf("RenderTavily should hoist plain domains instead of duplicating inline: %q", tavQ)
	}

	hnQ, numFilters := qRecency.RenderHN(now)
	if !strings.Contains(hnQ, `"http client" OR transport`) {
		t.Fatalf("RenderHN query = %q", hnQ)
	}
	if !strings.HasPrefix(numFilters, "created_at_i>=") {
		t.Fatalf("RenderHN numericFilters = %q, want created_at_i>=...", numFilters)
	}

	// Custom date bounds without explicit recency.
	qBounds := ParseQuery(`golang after:2025-01-01 before:2025-12-31`, RecencyNone)
	_, dfBounds := qBounds.RenderDDG(now)
	if dfBounds != "2025-01-01..2025-12-31" {
		t.Fatalf("RenderDDG bounds df = %q", dfBounds)
	}
	_, braveBounds := qBounds.RenderBrave(now)
	if braveBounds != "2025-01-01to2025-12-31" {
		t.Fatalf("RenderBrave bounds freshness = %q", braveBounds)
	}
	_, _, startDate, endDate, _, _ := qBounds.RenderTavily()
	if startDate != "2025-01-01" || endDate != "2025-12-31" {
		t.Fatalf("RenderTavily dates = %q..%q", startDate, endDate)
	}
}

func TestApplyConstraintsStrictAndLenientRelaxation(t *testing.T) {
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	d2026 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	d2023 := time.Date(2023, 2, 1, 0, 0, 0, 0, time.UTC)

	sample := []Result{
		{Title: "Go Security Policy", URL: "https://go.dev/security/policy.pdf", PublishedAt: &d2026, Published: "2026-05-01"},
		{Title: "Old Go Blog", URL: "https://blog.go.dev/security/old-post", PublishedAt: &d2023, Published: "2023-02-01"},
		{Title: "Draft Notes", URL: "https://go.dev/security/draft-notes", PublishedAt: &d2026, Published: "2026-05-01"},
		{Title: "Go Security Policy Mirror", URL: "https://evil.example.com/security/policy.pdf", PublishedAt: &d2026, Published: "2026-05-01"},
	}

	t.Run("strict all dimensions pass", func(t *testing.T) {
		q := ParseQuery(`site:go.dev inurl:security -inurl:draft intitle:Security filetype:pdf after:2025-01-01`, RecencyNone)
		got, notes := ApplyConstraints(sample, q, now)
		if len(notes) != 0 {
			t.Fatalf("unexpected notes: %v", notes)
		}
		if len(got) != 1 || got[0].URL != "https://go.dev/security/policy.pdf" {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("non-scope relaxation preserves strict site and inurl scope", func(t *testing.T) {
		q := ParseQuery(`site:go.dev inurl:security -inurl:draft intitle:NonExistentTitle after:2025-01-01`, RecencyNone)
		got, notes := ApplyConstraints(sample, q, now)
		if len(got) == 0 {
			t.Fatal("expected lenient relaxation to preserve scope-matched results")
		}
		for _, r := range got {
			if strings.Contains(r.URL, "evil.example.com") || strings.Contains(r.URL, "draft") {
				t.Fatalf("strict scope violated after relaxation: %s", r.URL)
			}
		}
		if len(notes) == 0 || !strings.Contains(notes[0], "relaxed") {
			t.Fatalf("expected relaxation note, got %v", notes)
		}
	})

	t.Run("strict site scope never relaxed when 0 scope matches", func(t *testing.T) {
		q := ParseQuery(`site:rust-lang.org intitle:Security`, RecencyNone)
		got, notes := ApplyConstraints(sample, q, now)
		if len(got) != 0 {
			t.Fatalf("expected 0 results when site scope fails, got %+v (notes=%v)", got, notes)
		}
	})

	t.Run("path-scoped site does not match sibling prefix", func(t *testing.T) {
		q := ParseQuery(`site:github.com/golang`, RecencyNone)
		hits := []Result{
			{Title: "Go", URL: "https://github.com/golang/go"},
			{Title: "Other", URL: "https://github.com/golang-standards/project-layout"},
		}
		got, _ := ApplyConstraints(hits, q, now)
		if len(got) != 1 || got[0].URL != "https://github.com/golang/go" {
			t.Fatalf("got = %+v", got)
		}
	})
}

func TestCanonicalizeURLAndParseDate(t *testing.T) {
	got := CanonicalizeURL("https://WWW.Example.COM:443/docs/api/?utm_source=hn&b=2&fbclid=abc&a=1#section")
	want := "https://example.com/docs/api?a=1&b=2"
	if got != want {
		t.Fatalf("CanonicalizeURL = %q, want %q", got, want)
	}
	if dedupKey("http://www.example.com/docs/") != dedupKey("https://example.com/docs?utm_medium=email") {
		t.Fatal("expected http/https www/trailing-slash/utm variants to produce the same dedupKey")
	}

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	if parsed, ok := ParseDate("3 days ago", now); !ok || parsed.Format("2006-01-02") != "2026-06-12" {
		t.Fatalf("ParseDate(3 days ago) = %v, %v", parsed, ok)
	}
	if parsed, ok := ParseDate("2025-11-04T08:30:00Z", now); !ok || parsed.Format("2006-01-02") != "2025-11-04" {
		t.Fatalf("ParseDate(RFC3339) = %v, %v", parsed, ok)
	}
}
