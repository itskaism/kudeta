// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"encoding/json"
	"html/template"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestFindingsHTMLEmptyAndPrintSelfContained(t *testing.T) {
	genAt := time.Date(2026, 12, 22, 3, 4, 5, 0, time.UTC)
	out := string(FindingsHTML(nil, genAt))

	if !strings.HasPrefix(out, "<!DOCTYPE html>") {
		t.Fatalf("expected HTML5 doctype, got prefix %q", out[:min(len(out), 40)])
	}
	for _, want := range []string{
		"Executive Vulnerability Report",
		"2026-12-22 03:04:05",
		"No matching findings.",
		"@media print",
		"page-break-inside: avoid",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("empty HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"<script",
		"fonts.googleapis.com",
		"cdnjs.cloudflare.com",
		"unpkg.com",
		"https://",
		"http://",
		"\u2014",
	} {
		if strings.Contains(strings.ToLower(out), forbidden) {
			t.Errorf("empty HTML contains forbidden external/script/em-dash token %q", forbidden)
		}
	}
}

func TestFindingsHTMLSeveritySortingAndCallerImmutability(t *testing.T) {
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	low := &db.DBFinding{ID: 1, Severity: "low", Name: "Low Finding", CreatedAt: t2}
	med := &db.DBFinding{ID: 2, Severity: "medium", Name: "Medium Finding", CreatedAt: t1}
	highOld := &db.DBFinding{ID: 3, Severity: "high", Name: "Older High Finding", CreatedAt: t1}
	highNew := &db.DBFinding{ID: 4, Severity: "high", Name: "Newer High Finding", CreatedAt: t2}
	crit := &db.DBFinding{ID: 5, Severity: "critical", Name: "Critical Finding", CreatedAt: t1}

	input := []*db.DBFinding{low, med, highOld, highNew, crit}
	out := string(FindingsHTML(input, t2))

	// Caller slice must not be mutated.
	if input[0].ID != 1 || input[4].ID != 5 {
		t.Fatalf("caller slice was mutated: first=%d last=%d", input[0].ID, input[4].ID)
	}

	idxCrit := strings.Index(out, "Critical Finding")
	idxHighNew := strings.Index(out, "Newer High Finding")
	idxHighOld := strings.Index(out, "Older High Finding")
	idxMed := strings.Index(out, "Medium Finding")
	idxLow := strings.Index(out, "Low Finding")
	if !(idxCrit >= 0 && idxCrit < idxHighNew && idxHighNew < idxHighOld && idxHighOld < idxMed && idxMed < idxLow) {
		t.Fatalf("unexpected finding order: crit=%d highNew=%d highOld=%d med=%d low=%d",
			idxCrit, idxHighNew, idxHighOld, idxMed, idxLow)
	}
}

func TestFindingsHTMLXSSEscaping(t *testing.T) {
	xssScript := `<script>alert("xss")</script>`
	xssImg := `<img src=x onerror="alert(1)">`
	f := &db.DBFinding{
		ID:                42,
		Severity:          `high" onclick="evil()`,
		Name:              `Reflected XSS ` + xssScript,
		VulnClass:         `XSS ` + xssImg,
		Status:            `confirmed` + xssScript,
		VerificationState: db.VerificationReproduced,
		TaskDescription:   `Audit ` + xssScript,
		Summary:           `Summary payload ` + xssScript,
		Evidence:          `GET /search?q=` + xssImg,
		Report:            `Detailed note ` + xssScript,
		AssetIDs:          []int64{7},
		CreatedAt:         time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC),
		VerificationReceipt: json.RawMessage(`{"valid":true,"reason":"verdict <script>boom()</script>","proof":[{"traffic_id":"tx-1<script>","snapshot_id":"snap-1","status":200,"resp_hash":"abc123"}]}`),
		TrafficBindings: []db.FindingTrafficBinding{
			{
				ID:   9,
				Role: "proof",
				Note: `capture note ` + xssScript,
				Snapshot: db.TrafficEvidenceSnapshot{
					Method: "GET",
					URL:    `https://app.example.test/?q=` + xssScript,
					Status: 200,
				},
			},
		},
	}
	assets := map[int64]*db.Asset{
		7: {ID: 7, Type: "endpoint", Method: "GET", URL: `https://app.example.test/search?q=` + xssScript},
	}

	out := string(FindingsHTMLWithAssets([]*db.DBFinding{f}, assets, time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)))

	if strings.Contains(out, "<script>") {
		t.Fatalf("raw <script> tag leaked into HTML output")
	}
	if strings.Contains(out, "<img src=x") {
		t.Fatalf("raw <img> tag leaked into HTML output")
	}
	if strings.Contains(out, `onclick="evil()`) {
		t.Fatalf("attribute injection leaked into HTML output")
	}
	if !strings.Contains(out, "&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;") {
		t.Fatalf("expected escaped script text in output")
	}
	if strings.Contains(out, "\u2014") {
		t.Fatalf("output contains forbidden em dash")
	}
}

func TestFindingsHTMLAssetsVerificationAndTraffic(t *testing.T) {
	port := 8443
	verifiedAt := time.Date(2026, 12, 22, 1, 30, 0, 0, time.UTC)
	retestID := int64(11)
	f := &db.DBFinding{
		ID:                    101,
		Severity:              "critical",
		Name:                  "Unauthenticated Admin API",
		VulnClass:             "Broken Access Control",
		Status:                db.FindingConfirmed,
		VerificationState:     db.VerificationReproduced,
		VerificationRetestID:  &retestID,
		VerifiedAt:            &verifiedAt,
		TaskDescription:       "External API review",
		Summary:               "Admin route accepts requests without credentials.",
		Evidence:              "GET /api/admin/users HTTP/1.1\nHost: api.example.test",
		Report:                "Impact: full user directory exposure.\nRemediation: enforce session middleware.",
		AssetIDs:              []int64{10, 11, 12, 99, 10}, // 10 duplicated, 99 unresolved
		EvidenceVersion:       3,
		ReportEvidenceVersion: 2,
		CreatedAt:             time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC),
		VerificationReceipt: json.RawMessage(`{
			"valid": true,
			"reason": "reproduced against live endpoint",
			"proof": [{"traffic_id": "t-proof-1", "snapshot_id": "s-1", "status": 200, "resp_hash": "deadbeef", "response_truncated": true}],
			"baseline": [{"traffic_id": "t-base-1", "snapshot_id": "s-0", "status": 401, "resp_hash": "cafebabe"}]
		}`),
		TrafficBindings: []db.FindingTrafficBinding{
			{
				ID:   55,
				Role: "proof",
				Note: "Unauthenticated 200 response",
				Snapshot: db.TrafficEvidenceSnapshot{
					Method: "GET",
					URL:    "https://api.example.test/api/admin/users",
					Status: 200,
				},
			},
		},
	}
	assets := map[int64]*db.Asset{
		10: {ID: 10, Type: "endpoint", Method: "GET", URL: "https://api.example.test/api/admin/users"},
		11: {ID: 11, Type: "subdomain", Domain: "api.example.test", Port: &port},
		12: {ID: 12, Type: "ip", IP: "198.51.100.10", Port: &port},
	}

	out := string(FindingsHTMLWithAssets([]*db.DBFinding{f}, assets, time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)))

	for _, want := range []string{
		"Unauthenticated Admin API",
		"Broken Access Control",
		"GET https://api.example.test/api/admin/users",
		"api.example.test:8443",
		"198.51.100.10:8443",
		"#99",
		"retest #11",
		"t-proof-1",
		"t-base-1",
		"deadbeef",
		"truncated capture: positive assertions only",
		"Evidence #55 (proof)",
		"Unauthenticated 200 response",
		"Evidence changed after the detailed report was written",
		"Validated",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("HTML report missing %q", want)
		}
	}
	if strings.Count(out, `class="asset-chip"`) != 4 {
		t.Errorf("expected 4 unique asset chips (deduping ID 10), got %d", strings.Count(out, `class="asset-chip"`))
	}
	if strings.Contains(out, "\u2014") {
		t.Errorf("HTML report contains em dash")
	}
}

func TestFindingsHTMLCVSSAndCWEBadgesAndEscaping(t *testing.T) {
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	score := 9.3
	vector := "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"

	scored := &db.DBFinding{
		ID:         501,
		Severity:   "critical",
		Name:       "Remote Code Execution",
		VulnClass:  "Command Injection",
		CVSSScore:  &score,
		CVSSVector: vector,
		CWEID:      "CWE-78",
		CreatedAt:  now,
	}
	xssScored := &db.DBFinding{
		ID:         502,
		Severity:   "medium",
		Name:       "Untrusted Scoring Metadata",
		CVSSVector: `CVSS:4.0/<script>alert(1)</script>`,
		CWEID:      `CWE-79"><img src=x onerror=alert(1)>`,
		CreatedAt:  now.Add(-time.Minute),
	}
	plain := &db.DBFinding{
		ID:        503,
		Severity:  "low",
		Name:      "Unscored Finding",
		CreatedAt: now.Add(-2 * time.Minute),
	}

	out := string(FindingsHTML([]*db.DBFinding{nil, plain, xssScored, scored, nil}, now))

	for _, want := range []string{
		"CVSS 9.3",
		vector,
		"CWE-78",
		"badge-cvss",
		"badge-cwe",
		"badge-vector",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"CWE-79&#34;&gt;&lt;img src=x onerror=alert(1)&gt;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("HTML report missing %q", want)
		}
	}
	if strings.Contains(out, "<script>") || strings.Contains(out, "<img src=x") {
		t.Fatalf("raw XSS payload leaked from CVSSVector or CWEID")
	}
	if strings.Count(out, `class="badge badge-cvss"`) != 1 {
		t.Errorf("expected 1 cvss badge (only scored finding), got %d", strings.Count(out, `class="badge badge-cvss"`))
	}
	if strings.Count(out, `class="badge badge-cwe"`) != 2 {
		t.Errorf("expected 2 cwe badges, got %d", strings.Count(out, `class="badge badge-cwe"`))
	}
	if strings.Count(out, `class="badge badge-vector mono"`) != 2 {
		t.Errorf("expected 2 vector badges, got %d", strings.Count(out, `class="badge badge-vector mono"`))
	}
	if strings.Contains(out, "\u2014") {
		t.Errorf("HTML report contains em dash")
	}
}

func TestRenderFindingsHTMLTemplateErrorFallback(t *testing.T) {
	badTmpl := template.Must(template.New("bad").Parse(`{{.MissingField}}`))
	out := string(renderFindingsHTML(badTmpl, htmlReportData{}))
	if !strings.HasPrefix(out, "<!DOCTYPE html>") || !strings.Contains(out, "Failed to render") {
		t.Fatalf("unexpected fallback HTML on template error: %q", out)
	}
	if strings.Contains(out, "\u2014") {
		t.Fatalf("fallback HTML contains em dash")
	}
}
