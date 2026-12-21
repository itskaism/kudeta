// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestFindingsExportSARIF(t *testing.T) {
	m, s := newTestServer(t)

	task, err := m.CreateTask("sarif export test", "verify sarif output", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	taskNum, _ := strconv.ParseInt(task.ID, 10, 64)
	assetID, err := m.Assets().UpsertSubdomain(db.UpsertSubdomainReq{
		Domain: "sarif-target.example.com",
		TaskID: taskNum,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Assets().DeleteByIDs([]int64{assetID}) })

	findingID, err := m.pg.AddFinding(
		taskNum, 0,
		"SQL Injection",
		"Union SQLi on search endpoint",
		"high",
		"Parameter q vulnerable to SQL injection (CWE-89, CVSS 8.6)",
		"GET https://sarif-target.example.com/search?q=1' -> SQL syntax error",
		"Worker-1",
		[]int64{assetID},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.DeleteFinding(findingID) })

	req := httptest.NewRequest(http.MethodGet, "/api/exploration/findings/export?format=sarif&scope=selected&ids="+strconv.FormatInt(findingID, 10), nil)
	rec := httptest.NewRecorder()
	s.findingsExport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/sarif+json; charset=utf-8" {
		t.Fatalf("Content-Type=%q, want application/sarif+json; charset=utf-8", ct)
	}
	cd := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="findings-`) || !strings.HasSuffix(cd, `.sarif.json"`) {
		t.Fatalf("Content-Disposition=%q, want findings-<stamp>.sarif.json", cd)
	}

	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid SARIF response JSON: %v", err)
	}
	if doc["version"] != "2.1.0" || doc["$schema"] != "https://json.schemastore.org/sarif-2.1.0.json" {
		t.Fatalf("unexpected SARIF envelope: schema=%v version=%v", doc["$schema"], doc["version"])
	}
	runs := doc["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs=%d, want 1", len(runs))
	}
	run := runs[0].(map[string]any)
	results := run["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results=%d, want 1", len(results))
	}
	res0 := results[0].(map[string]any)
	if res0["ruleId"] != "kudeta/sql-injection" || res0["level"] != "error" {
		t.Fatalf("unexpected result header: %v", res0)
	}
	props := res0["properties"].(map[string]any)
	if props["finding_id"] != float64(findingID) || props["cwe"] != "CWE-89" || props["cvss"] != float64(8.6) {
		t.Fatalf("unexpected SARIF properties: %v", props)
	}
	locs := res0["locations"].([]any)
	if len(locs) == 0 {
		t.Fatal("expected at least one SARIF location")
	}
	uri := locs[0].(map[string]any)["physicalLocation"].(map[string]any)["artifactLocation"].(map[string]any)["uri"]
	if uri != "https://sarif-target.example.com" {
		t.Fatalf("location uri=%v, want https://sarif-target.example.com", uri)
	}
}
