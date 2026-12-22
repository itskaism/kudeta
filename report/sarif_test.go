// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestFindingsSARIFValidDocumentAndDeduplicatedRules(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	verifiedAt := time.Date(2026, 12, 21, 9, 45, 0, 0, time.UTC)

	f1 := &db.DBFinding{
		ID:                101,
		VulnClass:         "SQL Injection",
		Name:              "SQL Injection in /api/items",
		Severity:          "critical",
		Status:            db.FindingConfirmed,
		VerificationState: db.VerificationReproduced,
		VerifiedAt:        &verifiedAt,
		Summary:           "Unparameterized id query allows UNION extraction (CWE-89, CVSS: 9.8)",
		Evidence:          "GET /api/items?id=1' UNION SELECT 1-- -> HTTP 200",
		AssetIDs:          []int64{10},
		VerificationReceipt: json.RawMessage(`{
			"valid": true,
			"proof": [{"traffic_id":"tx-1","snapshot_id":"snap-1","status":200,"resp_hash":"abc123"}]
		}`),
		TrafficBindings: []db.FindingTrafficBinding{
			{
				ID:         1,
				Role:       "proof",
				SnapshotID: "snap-1",
				Snapshot: db.TrafficEvidenceSnapshot{
					SourceTrafficID: "tx-1",
					Method:          "GET",
					URL:             "https://app.example.com/api/items?id=1",
					Status:          200,
					RespHash:        "abc123",
				},
			},
		},
		CreatedAt: now.Add(-10 * time.Minute),
	}
	// Second SQLi finding shares ruleId with f1 to verify rule deduplication.
	f2 := &db.DBFinding{
		ID:                102,
		VulnClass:         "SQL Injection",
		Name:              "SQL Injection in /api/users",
		Severity:          "medium",
		Status:            db.FindingPending,
		VerificationState: db.VerificationCandidate,
		Summary:           "Boolean blind injection on sort column",
		Evidence:          "Probed https://app.example.com/api/users?sort=1",
		CreatedAt:         now.Add(-5 * time.Minute),
	}
	f3 := &db.DBFinding{
		ID:                103,
		VulnClass:         "CWE-200",
		Name:              "Server banner disclosure",
		Severity:          "low",
		Status:            db.FindingPending,
		VerificationState: db.VerificationLegacy,
		Summary:           "Version header exposed",
		AssetIDs:          []int64{20},
		CreatedAt:         now.Add(-2 * time.Minute),
	}

	assets := map[int64]*db.Asset{
		10: {ID: 10, Type: "endpoint", URL: "https://app.example.com/api/items"},
		20: {ID: 20, Type: "subdomain", Domain: "static.example.com"},
	}

	raw, err := FindingsSARIFWithAssets([]*db.DBFinding{f3, f2, f1}, assets, now)
	if err != nil {
		t.Fatalf("FindingsSARIFWithAssets: %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid SARIF JSON: %v", err)
	}
	if doc["$schema"] != sarifSchemaURI {
		t.Fatalf("$schema=%v, want %s", doc["$schema"], sarifSchemaURI)
	}
	if doc["version"] != "2.1.0" {
		t.Fatalf("version=%v, want 2.1.0", doc["version"])
	}

	runs := doc["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs=%d, want 1", len(runs))
	}
	run := runs[0].(map[string]any)
	driver := run["tool"].(map[string]any)["driver"].(map[string]any)
	if driver["name"] != "Kudeta" {
		t.Fatalf("driver.name=%v, want Kudeta", driver["name"])
	}
	if driver["informationUri"] == "" {
		t.Fatal("driver.informationUri is empty")
	}

	rules := driver["rules"].([]any)
	if len(rules) != 2 {
		t.Fatalf("deduplicated rules=%d, want 2: %s", len(rules), raw)
	}
	firstRule := rules[0].(map[string]any)
	if firstRule["id"] != "kudeta/sql-injection" {
		t.Fatalf("rule[0].id=%v, want kudeta/sql-injection", firstRule["id"])
	}
	if firstRule["defaultConfiguration"].(map[string]any)["level"] != "error" {
		t.Fatalf("rule[0] level=%v, want error", firstRule["defaultConfiguration"])
	}
	secondRule := rules[1].(map[string]any)
	if secondRule["id"] != "CWE-200" {
		t.Fatalf("rule[1].id=%v, want CWE-200", secondRule["id"])
	}
	if secondRule["defaultConfiguration"].(map[string]any)["level"] != "note" {
		t.Fatalf("rule[1] level=%v, want note", secondRule["defaultConfiguration"])
	}

	results := run["results"].([]any)
	if len(results) != 3 {
		t.Fatalf("results=%d, want 3", len(results))
	}

	// Sorted by severity: critical -> medium -> low.
	r0 := results[0].(map[string]any)
	if r0["ruleId"] != "kudeta/sql-injection" || r0["level"] != "error" {
		t.Fatalf("r0=%v", r0)
	}
	locs0 := r0["locations"].([]any)
	uri0 := locs0[0].(map[string]any)["physicalLocation"].(map[string]any)["artifactLocation"].(map[string]any)["uri"]
	if uri0 != "https://app.example.com/api/items?id=1" {
		t.Fatalf("r0 uri=%v", uri0)
	}
	fps0 := r0["partialFingerprints"].(map[string]any)
	wantEvSum := sha256.Sum256([]byte(f1.Evidence))
	if fps0["kudeta/evidenceSha256/v1"] != hex.EncodeToString(wantEvSum[:]) {
		t.Fatalf("evidence fingerprint mismatch: %v", fps0)
	}
	if fps0["kudeta/findingFingerprint/v1"] == "" || fps0["kudeta/proofRespSha256/v1"] == "" {
		t.Fatalf("missing fingerprints: %v", fps0)
	}

	props0 := r0["properties"].(map[string]any)
	if props0["finding_id"] != float64(101) || props0["severity"] != "critical" ||
		props0["verification_state"] != db.VerificationReproduced ||
		props0["cwe"] != "CWE-89" || props0["cvss"] != float64(9.8) ||
		props0["verified_at"] != verifiedAt.Format(time.RFC3339) {
		t.Fatalf("unexpected r0 properties: %v", props0)
	}
	proofRefs0 := props0["proof_refs"].([]any)
	if len(proofRefs0) != 1 {
		t.Fatalf("proof_refs=%d, want 1", len(proofRefs0))
	}

	r1 := results[1].(map[string]any)
	if r1["level"] != "warning" {
		t.Fatalf("medium finding level=%v, want warning", r1["level"])
	}
	r2 := results[2].(map[string]any)
	if r2["level"] != "note" {
		t.Fatalf("low finding level=%v, want note", r2["level"])
	}
	uri2 := r2["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)["artifactLocation"].(map[string]any)["uri"]
	if uri2 != "https://static.example.com" {
		t.Fatalf("r2 asset uri=%v, want https://static.example.com", uri2)
	}
}

func TestFindingsSARIFEmptyList(t *testing.T) {
	raw, err := FindingsSARIF(nil, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("FindingsSARIF(nil): %v", err)
	}
	var doc sarifLog
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc.Version != "2.1.0" || len(doc.Runs) != 1 || doc.Runs[0].Results == nil || doc.Runs[0].Tool.Driver.Rules == nil {
		t.Fatalf("unexpected empty SARIF doc: %s", raw)
	}
	if len(doc.Runs[0].Results) != 0 || len(doc.Runs[0].Tool.Driver.Rules) != 0 {
		t.Fatalf("expected 0 rules and 0 results, got %d/%d", len(doc.Runs[0].Tool.Driver.Rules), len(doc.Runs[0].Results))
	}
}

func TestExtractCVSSFormats(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"CVSS 8.6", 8.6, true},
		{"CVSS: 9.8", 9.8, true},
		{"CVSS v3.1: 7.5", 7.5, true},
		{"CVSS v3.1: 8.5", 8.5, true},
		{"CVSS 3.1 score: 10.0", 10.0, true},
		{"CVSS 4.0 score 6.4", 6.4, true},
		{"CVSS 3.1 Base Score: 9.8", 9.8, true},
		{"CVSS v3.1 Base Score: 0.0", 0.0, true},
		{"CVSS 3.1: 3.1", 3.1, true},
		{"CVSS: 3.1", 3.1, true},
		{"CVSS score: 3.1", 3.1, true},
		{"CVSS: 9.8.", 9.8, true},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H (9.8)", 9.8, true},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H - Base Score: 9.8", 9.8, true},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H (Base Score: 8.8)", 8.8, true},
		{"CVSS 3.1 Base Score: 9.1 (CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:N)", 9.1, true},
		{"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N (9.3)", 9.3, true},
		// Vector-only strings and bare version strings must never capture the version as a score.
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 0, false},
		{"CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 0, false},
		{"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", 0, false},
		{"CVSS:4.0/AV:N/...", 0, false},
		{"CVSS 3.1", 0, false},
		{"CVSS v3.1", 0, false},
		{"CVSS 4.0", 0, false},
		{"CVSS 3.1 vector without numeric score", 0, false},
		{"CVSS: 10.5", 0, false},
		{"no score here", 0, false},
	}
	for _, tc := range cases {
		got, ok := extractCVSS(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("extractCVSS(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	// Vector-only summary must not shadow an explicit score in the report field.
	if got, ok := extractCVSS("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "CVSS 3.1 Base Score: 9.8"); !ok || got != 9.8 {
		t.Fatalf("multi-field extractCVSS = (%v, %v), want (9.8, true)", got, ok)
	}
}

func TestFindingsSARIFRuleDeduplicationUpgradesSeverityAndUnionsTags(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	// Newest high finding has no CVSS (defaults to 8.0) and only a vector string, no CWE/OWASP.
	f1 := &db.DBFinding{
		ID:        201,
		VulnClass: "SQL Injection",
		Name:      "SQLi on /login",
		Severity:  "high",
		Summary:   "Vector CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
		CreatedAt: now,
	}
	// Older high finding carries CVSS 10.0, CWE-89, and OWASP A03:2021.
	f2 := &db.DBFinding{
		ID:        202,
		VulnClass: "SQL Injection",
		Name:      "SQLi on /admin",
		Severity:  "high",
		Summary:   "Full DB compromise (CWE-89, OWASP A03:2021, CVSS 3.1 Base Score: 10.0)",
		CreatedAt: now.Add(-5 * time.Minute),
	}
	// Older medium finding carries a second CWE and OWASP tag plus a lower score.
	f3 := &db.DBFinding{
		ID:        203,
		VulnClass: "SQL Injection",
		Name:      "ORM SQLi on /search",
		Severity:  "medium",
		Summary:   "Hibernate SQLi (CWE-89, CWE-564, OWASP A01:2021, CVSS v3.1: 6.5)",
		CreatedAt: now.Add(-10 * time.Minute),
	}

	raw, err := FindingsSARIF([]*db.DBFinding{f3, f1, f2}, now)
	if err != nil {
		t.Fatalf("FindingsSARIF: %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	run := doc["runs"].([]any)[0].(map[string]any)
	rules := run["tool"].(map[string]any)["driver"].(map[string]any)["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("rules=%d, want 1: %s", len(rules), raw)
	}
	rule := rules[0].(map[string]any)
	props := rule["properties"].(map[string]any)
	if props["security-severity"] != "10.0" {
		t.Fatalf("security-severity=%v, want 10.0", props["security-severity"])
	}

	rawTags := props["tags"].([]any)
	gotTags := make([]string, 0, len(rawTags))
	seen := make(map[string]bool)
	for _, rt := range rawTags {
		tag := rt.(string)
		if seen[tag] {
			t.Fatalf("duplicate rule tag %q in %v", tag, rawTags)
		}
		seen[tag] = true
		gotTags = append(gotTags, tag)
	}
	for _, want := range []string{
		"security",
		"sql-injection",
		"external/cwe/cwe-89",
		"external/cwe/cwe-564",
		"external/owasp/a03-2021",
		"external/owasp/a01-2021",
	} {
		if !seen[want] {
			t.Fatalf("missing tag %q in %v", want, gotTags)
		}
	}

	// Verify vector-only f1 result did not get a bogus 3.1 CVSS property.
	results := run["results"].([]any)
	r0Props := results[0].(map[string]any)["properties"].(map[string]any)
	if r0Props["finding_id"] != float64(201) {
		t.Fatalf("first result finding_id=%v, want 201", r0Props["finding_id"])
	}
	if _, hasCVSS := r0Props["cvss"]; hasCVSS {
		t.Fatalf("vector-only finding got bogus cvss property: %v", r0Props["cvss"])
	}
}

func TestFindingsSARIFStructuredCVSSAndCWEPreference(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	score := 9.3
	vector := "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"

	f := &db.DBFinding{
		ID:         301,
		VulnClass:  "SQL Injection",
		Name:       "Auth bypass via SQLi",
		Severity:   "critical",
		CVSSScore:  &score,
		CVSSVector: vector,
		CWEID:      "cwe-89",
		// Conflicting prose values must be overridden by structured fields.
		Summary:   "Legacy prose mentions CWE-200 and CVSS: 3.1 (CVSS:3.1/AV:L/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N)",
		CreatedAt: now,
	}

	raw, err := FindingsSARIF([]*db.DBFinding{f}, now)
	if err != nil {
		t.Fatalf("FindingsSARIF: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	run := doc["runs"].([]any)[0].(map[string]any)
	rule := run["tool"].(map[string]any)["driver"].(map[string]any)["rules"].([]any)[0].(map[string]any)
	ruleProps := rule["properties"].(map[string]any)
	if ruleProps["security-severity"] != "9.3" {
		t.Fatalf("rule security-severity=%v, want 9.3", ruleProps["security-severity"])
	}
	if ruleProps["cvss_score"] != float64(9.3) || ruleProps["cvss_vector"] != vector || ruleProps["cwe_id"] != "CWE-89" {
		t.Fatalf("unexpected rule properties: %v", ruleProps)
	}
	rawTags := ruleProps["tags"].([]any)
	tags := make(map[string]bool, len(rawTags))
	for _, rt := range rawTags {
		tags[rt.(string)] = true
	}
	if !tags["external/cwe/cwe-89"] {
		t.Fatalf("rule tags missing structured cwe-89: %v", rawTags)
	}
	if tags["external/cwe/cwe-200"] {
		t.Fatalf("structured CWEID should override prose CWE-200 in rule tags: %v", rawTags)
	}

	resultProps := run["results"].([]any)[0].(map[string]any)["properties"].(map[string]any)
	if resultProps["cwe"] != "CWE-89" || resultProps["cwe_id"] != "CWE-89" ||
		resultProps["cvss"] != float64(9.3) || resultProps["cvss_score"] != float64(9.3) ||
		resultProps["cvss_vector"] != vector {
		t.Fatalf("unexpected result properties: %v", resultProps)
	}
}

func TestFindingsExportsHandleNilSliceItems(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC)
	f := &db.DBFinding{
		ID:        401,
		VulnClass: "XSS",
		Name:      "Stored XSS",
		Severity:  "high",
		Summary:   "Payload executes in admin view",
		CreatedAt: now,
	}
	input := []*db.DBFinding{nil, f, nil}

	sarifRaw, err := FindingsSARIF(input, now)
	if err != nil {
		t.Fatalf("FindingsSARIF with nil items: %v", err)
	}
	var doc sarifLog
	if err := json.Unmarshal(sarifRaw, &doc); err != nil {
		t.Fatalf("unmarshal sarif: %v", err)
	}
	if len(doc.Runs) != 1 || len(doc.Runs[0].Results) != 1 {
		t.Fatalf("expected 1 SARIF result, got %+v", doc.Runs)
	}

	md := FindingsMarkdown(input, now)
	if !strings.Contains(md, "Total findings**: 1") || !strings.Contains(md, "Stored XSS") {
		t.Fatalf("unexpected markdown output: %s", md)
	}

	csvOut := string(FindingsCSV(input))
	if !strings.Contains(csvOut, "Stored XSS") {
		t.Fatalf("unexpected csv output: %s", csvOut)
	}

	htmlOut := string(FindingsHTML(input, now))
	if !strings.Contains(htmlOut, "Stored XSS") {
		t.Fatalf("unexpected html output")
	}
}
