// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"github.com/itskaism/kudeta/db"
	"net/url"
	"testing"
)

var dbEmptyFilter = db.InterceptApprovalFilter{}

func TestInterceptAndArchiveValidation(t *testing.T) {
	for _, query := range []url.Values{
		{"status": {"bogus"}},
		{"decision_source": {"bogus"}},
	} {
		_, err := interceptFilterParams(query)
		if err == nil {
			t.Fatalf("%v: filter validation passed", query)
		}
	}

	ruleCases := []struct {
		label string
		req   interceptRuleReq
	}{
		{"rule.name", interceptRuleReq{Name: ""}},
		{"rule.match_target", interceptRuleReq{Name: "r", MatchTarget: "bad"}},
		{"rule.match_type", interceptRuleReq{Name: "r", MatchTarget: "tool_name", MatchType: "bad"}},
		{"rule.pattern_empty", interceptRuleReq{Name: "r", MatchTarget: "tool_name", MatchType: "string", Pattern: ""}},
		{"rule.action", interceptRuleReq{Name: "r", MatchTarget: "tool_name", MatchType: "string", Pattern: "p", Action: "bad"}},
		{"rule.regex", interceptRuleReq{Name: "r", MatchTarget: "tool_name", MatchType: "regex", Pattern: "(", Action: "allow"}},
	}
	for _, tc := range ruleCases {
		err := validateInterceptRuleReq(tc.req)
		if err == nil {
			t.Fatalf("%s: rule validation passed", tc.label)
		}
	}

	if _, err := normalizeArchiveIDs(nil); err == nil {
		t.Fatal("empty archive_ids passed")
	}
	tooMany := make([]int64, 101)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	if _, err := normalizeArchiveIDs(tooMany); err == nil {
		t.Fatal("101 archive_ids passed")
	}
	if _, err := normalizeArchiveIDs([]int64{0}); err == nil {
		t.Fatal("zero archive id passed")
	}

	if err := validateArchivePath("/tmp/kudeta-data", ""); err == nil {
		t.Fatal("empty archive path passed")
	}
	if err := validateArchivePath("/tmp/kudeta-data", "/etc/passwd"); err == nil {
		t.Fatal("archive path outside the managed directory passed")
	}
}

func TestInterceptFilterParams(t *testing.T) {
	for _, tc := range []struct {
		query  url.Values
		status string
		source string
	}{
		{url.Values{}, "", ""},
		{url.Values{"status": {"pending"}}, "pending", ""},
		{url.Values{"status": {"allowed"}}, "allowed", ""},
		{url.Values{"status": {"denied"}, "decision_source": {"model"}}, "denied", "model"},
		{url.Values{"status": {"timeout"}, "decision_source": {"rule"}}, "timeout", "rule"},
		{url.Values{"decision_source": {"unknown"}}, "", "unknown"},
	} {
		filter, err := interceptFilterParams(tc.query)
		if err != nil {
			t.Fatalf("%v: %v", tc.query, err)
		}
		if filter.Status != tc.status || filter.DecisionSource != tc.source {
			t.Fatalf("%v: %+v", tc.query, filter)
		}
	}
	for _, invalid := range []string{
		"status=pending%27+OR+1%3D1--",
		"status=PENDING",
		"status=invalid",
		"decision_source=invalid",
		"decision_source=MODEL",
	} {
		query, _ := url.ParseQuery(invalid)
		if _, err := interceptFilterParams(query); err == nil {
			t.Fatalf("%s: accepted", invalid)
		}
	}
}

func TestInterceptPageParams(t *testing.T) {
	for _, tc := range []struct {
		query            string
		wantPage, wantSz int
	}{
		{"", 1, 20},
		{"page=0&size=0", 1, 20},
		{"page=-3&size=-2", 1, 20},
		{"page=2&size=5", 2, 5},
		{"page=4&size=1000", 4, 100},
		{"page=abc&size=xyz", 1, 20},
	} {
		query, _ := url.ParseQuery(tc.query)
		page, size := interceptPageParams(query)
		if page != tc.wantPage || size != tc.wantSz {
			t.Fatalf("%q = (%d,%d), want (%d,%d)", tc.query, page, size, tc.wantPage, tc.wantSz)
		}
	}
}

func TestFilteredPage(t *testing.T) {
	if filteredPage(url.Values{}, dbEmptyFilter) {
		t.Fatal("empty request needs no page")
	}
	for _, query := range []string{"page=1", "size=2", "status=denied", "decision_source=model"} {
		values, _ := url.ParseQuery(query)
		filter, err := interceptFilterParams(values)
		if err != nil {
			t.Fatal(err)
		}
		if !filteredPage(values, filter) {
			t.Fatalf("%q should use the paged reader", query)
		}
	}
}
