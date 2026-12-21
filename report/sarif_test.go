// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
		{"CVSS 3.1 score: 10.0", 10.0, true},
		{"CVSS 4.0 score 6.4", 6.4, true},
		{"no score here", 0, false},
	}
	for _, tc := range cases {
		got, ok := extractCVSS(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("extractCVSS(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
