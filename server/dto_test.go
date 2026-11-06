// SPDX-License-Identifier: AGPL-3.0-or-later
// DTO mapping details: asset labels and report staleness.

package server

import (
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestAssetLabelPrefersIdentity(t *testing.T) {
	port := 8443
	if got := assetLabel(&db.Asset{ID: 3, URL: "https://x.test/a"}); got != "https://x.test/a" {
		t.Fatalf("url label=%q", got)
	}
	if got := assetLabel(&db.Asset{ID: 3, URL: "https://x.test/a", Method: "POST"}); got != "POST https://x.test/a" {
		t.Fatalf("method label=%q", got)
	}
	if got := assetLabel(&db.Asset{ID: 3, Domain: "x.test", Port: &port}); got != "x.test:8443" {
		t.Fatalf("domain label=%q", got)
	}
	if got := assetLabel(&db.Asset{ID: 4, IP: "::1", Port: &port}); got != "[::1]:8443" {
		t.Fatalf("ipv6 label=%q", got)
	}
	if got := assetLabel(&db.Asset{ID: 9}); got != "#9" {
		t.Fatalf("fallback label=%q", got)
	}
}

func TestFindingFromDBMarksStaleReport(t *testing.T) {
	f := &db.DBFinding{ID: 5, EvidenceVersion: 3, ReportEvidenceVersion: 2, Report: "text", CreatedAt: time.Unix(10, 0)}
	if dto := findingFromDB(f, nil); !dto.ReportStale {
		t.Fatalf("stale report not flagged: %+v", dto)
	}
	f.ReportEvidenceVersion = 3
	if dto := findingFromDB(f, nil); dto.ReportStale {
		t.Fatalf("current report flagged stale: %+v", dto)
	}
	f.Report = ""
	if dto := findingFromDB(f, nil); dto.ReportStale {
		t.Fatalf("empty report flagged stale: %+v", dto)
	}
	if dto := findingFromDB(&db.DBFinding{ID: 6}, nil); dto.Status != db.FindingPending {
		t.Fatalf("empty status=%q", dto.Status)
	}
}

func TestCompletedRFC(t *testing.T) {
	if got := completedRFC(0); got != "" {
		t.Fatalf("zero time=%q", got)
	}
	if got := completedRFC(10); got == "" {
		t.Fatal("set time rendered empty")
	}
}
