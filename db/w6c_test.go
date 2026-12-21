// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSubdomainUpsertMergesNullAAndCNAMEToSingleRow(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	root := fmt.Sprintf("w6c-sub-%d.example", stamp)
	domain := "www." + root

	task1, err := d.CreateTask("sub-merge-1", "goal 1", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	task2, err := d.CreateTask("sub-merge-2", "goal 2", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE domain IN ($1,$2) OR ip='198.51.100.42'`, domain, root)
		_ = d.DeleteTask(task1.ID)
		_ = d.DeleteTask(task2.ID)
	})

	idNull, err := assets.UpsertSubdomain(UpsertSubdomainReq{
		Domain: domain,
		TaskID: task1.ID,
	})
	if err != nil {
		t.Fatalf("upsert null record_type: %v", err)
	}
	idCNAME, err := assets.UpsertSubdomain(UpsertSubdomainReq{
		Domain:      domain,
		RecordType:  "CNAME",
		RecordValue: []string{"cdn.example.net"},
		TaskID:      task1.ID,
	})
	if err != nil {
		t.Fatalf("upsert CNAME: %v", err)
	}
	idA, err := assets.UpsertSubdomain(UpsertSubdomainReq{
		Domain:      domain,
		RecordType:  "A",
		RecordValue: []string{"198.51.100.42"},
		TaskID:      task2.ID,
	})
	if err != nil {
		t.Fatalf("upsert A: %v", err)
	}
	idNullAgain, err := assets.UpsertSubdomain(UpsertSubdomainReq{
		Domain: domain,
		TaskID: task2.ID,
	})
	if err != nil {
		t.Fatalf("upsert null again: %v", err)
	}

	if idCNAME != idNull || idA != idNull || idNullAgain != idNull {
		t.Fatalf("expected single merged id=%d, got cname=%d a=%d nullAgain=%d", idNull, idCNAME, idA, idNullAgain)
	}

	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM assets WHERE type='subdomain' AND domain=$1`, domain).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("subdomain row count=%d, want 1", count)
	}

	rows, err := assets.GetByIDs([]int64{idNull})
	if err != nil || len(rows) != 1 {
		t.Fatalf("GetByIDs: %v len=%d", err, len(rows))
	}
	got := rows[0]
	if got.RecordType != "A" {
		t.Errorf("record_type=%q, want A", got.RecordType)
	}
	if got.IP != "198.51.100.42" {
		t.Errorf("ip=%q, want 198.51.100.42", got.IP)
	}
	if !slices.Contains(got.RecordValue, "cdn.example.net") || !slices.Contains(got.RecordValue, "198.51.100.42") {
		t.Errorf("record_value=%v missing merged values", got.RecordValue)
	}
	if !slices.Contains(got.TaskIDs, task1.ID) || !slices.Contains(got.TaskIDs, task2.ID) {
		t.Errorf("task_ids=%v missing merged tasks %d/%d", got.TaskIDs, task1.ID, task2.ID)
	}
}

func TestSubdomainDedupMigrationMergesDuplicatesAndRepointsFKs(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	root := fmt.Sprintf("w6c-mig-%d.example", stamp)
	domain := "www." + root

	task1, err := d.CreateTask("sub-mig-1", "goal 1", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	task2, err := d.CreateTask("sub-mig-2", "goal 2", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	es1 := d.Exploration(task1.ExplorationID)
	var keepID, dupCNAME, dupA, nodeID, findingID int64
	t.Cleanup(func() {
		if findingID > 0 {
			_, _ = d.DeleteFinding(findingID)
		}
		_, _ = d.Exec(`DELETE FROM assets WHERE domain IN ($1,$2) OR id IN ($3,$4,$5)`, domain, root, keepID, dupCNAME, dupA)
		_ = d.DeleteTask(task1.ID)
		_ = d.DeleteTask(task2.ID)
		// Ensure the canonical index and flag remain healthy even on failure.
		conn, cerr := d.Conn(context.Background())
		if cerr == nil {
			_ = ensureSubdomainDedup(context.Background(), conn)
			_ = conn.Close()
		}
	})

	// Simulate a pre-migration database with legacy (domain, COALESCE(record_type,'')) index.
	if _, err := d.Exec(`DROP INDEX IF EXISTS uq_av2_subdomain`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE UNIQUE INDEX uq_av2_subdomain ON assets(domain, COALESCE(record_type,'')) WHERE type = 'subdomain'`); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`
INSERT INTO assets(type, domain, root_domain, record_type, record_value, task_ids, extra)
VALUES ('subdomain', $1, $2, NULL, '{}'::text[], ARRAY[$3]::bigint[], '{"from_null":true}'::jsonb)
RETURNING id`, domain, root, task1.ID).Scan(&keepID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`
INSERT INTO assets(type, domain, root_domain, record_type, record_value, task_ids, extra)
VALUES ('subdomain', $1, $2, 'CNAME', ARRAY['cdn.legacy.net'], ARRAY[$3]::bigint[], '{"from_cname":true}'::jsonb)
RETURNING id`, domain, root, task2.ID).Scan(&dupCNAME); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`
INSERT INTO assets(type, domain, root_domain, record_type, record_value, ip, c_segment, task_ids, extra)
VALUES ('subdomain', $1, $2, 'A', ARRAY['203.0.113.77'], '203.0.113.77', '203.0.113.0/24'::cidr, ARRAY[$3]::bigint[], '{"from_a":true}'::jsonb)
RETURNING id`, domain, root, task2.ID).Scan(&dupA); err != nil {
		t.Fatal(err)
	}

	// Preserve a custom task_asset_links source on the duplicate row.
	if _, err := d.Exec(`UPDATE task_asset_links SET source='manual', source_summary='operator pinned' WHERE task_id=$1 AND asset_id=$2`, task2.ID, dupCNAME); err != nil {
		t.Fatal(err)
	}

	// Create exploration node, anchor, and finding pointing to duplicate asset IDs.
	nodeID, err = es1.AddNode(KindFact, map[string]any{"summary": "dup fact", "asset_ids": []int64{dupCNAME, dupA}}, 0, "confirmed", "worker", []int64{dupCNAME})
	if err != nil {
		t.Fatal(err)
	}
	findingID, err = d.AddFinding(task1.ID, nodeID, "xss", "dup finding", "high", "summary", "ev", "worker", []int64{dupCNAME, dupA})
	if err != nil {
		t.Fatal(err)
	}

	// Reset migration flag and execute ensureSubdomainDedup.
	if _, err := d.Exec(`DELETE FROM settings WHERE key=$1`, subdomainDedupFlag); err != nil {
		t.Fatal(err)
	}
	conn, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureSubdomainDedup(context.Background(), conn); err != nil {
		_ = conn.Close()
		t.Fatalf("ensureSubdomainDedup failed: %v", err)
	}
	// Second run must be an idempotent no-op.
	if err := ensureSubdomainDedup(context.Background(), conn); err != nil {
		_ = conn.Close()
		t.Fatalf("second ensureSubdomainDedup failed: %v", err)
	}
	_ = conn.Close()

	// Verify only keepID remains with merged metadata.
	var remaining int
	if err := d.QueryRow(`SELECT COUNT(*) FROM assets WHERE type='subdomain' AND domain=$1`, domain).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining subdomain rows=%d, want 1", remaining)
	}
	rows, err := assets.GetByIDs([]int64{keepID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("kept row missing: err=%v len=%d", err, len(rows))
	}
	kept := rows[0]
	if kept.RecordType != "A" || kept.IP != "203.0.113.77" || kept.CSegment != "203.0.113.0/24" {
		t.Fatalf("merged fields=%+v", kept)
	}
	if !slices.Contains(kept.RecordValue, "cdn.legacy.net") || !slices.Contains(kept.RecordValue, "203.0.113.77") {
		t.Errorf("merged record_value=%v", kept.RecordValue)
	}
	if !slices.Contains(kept.TaskIDs, task1.ID) || !slices.Contains(kept.TaskIDs, task2.ID) {
		t.Errorf("merged task_ids=%v", kept.TaskIDs)
	}
	if kept.Extra["from_null"] != true || kept.Extra["from_cname"] != true || kept.Extra["from_a"] != true {
		t.Errorf("merged extra=%v", kept.Extra)
	}

	// Verify exploration_anchors, task_asset_links, findings, and node payload all repointed cleanly.
	var anchorAssetID int64
	if err := d.QueryRow(`SELECT asset_id FROM exploration_anchors WHERE node_id=$1`, nodeID).Scan(&anchorAssetID); err != nil {
		t.Fatalf("anchor missing after dedup: %v", err)
	}
	if anchorAssetID != keepID {
		t.Fatalf("anchor asset_id=%d, want %d", anchorAssetID, keepID)
	}
	var linkSource string
	if err := d.QueryRow(`SELECT source FROM task_asset_links WHERE task_id=$1 AND asset_id=$2`, task2.ID, keepID).Scan(&linkSource); err != nil {
		t.Fatalf("task_asset_links missing for task2: %v", err)
	}
	if linkSource != "manual" {
		t.Errorf("task2 link source=%q, want manual", linkSource)
	}
	finding, err := d.GetFinding(findingID)
	if err != nil || finding == nil {
		t.Fatalf("GetFinding: %v", err)
	}
	if len(finding.AssetIDs) != 1 || finding.AssetIDs[0] != keepID {
		t.Fatalf("finding.AssetIDs=%v, want [%d]", finding.AssetIDs, keepID)
	}
	node, err := es1.GetNode(nodeID)
	if err != nil || node == nil {
		t.Fatalf("GetNode: %v", err)
	}
	var payload struct {
		AssetIDs []int64 `json:"asset_ids"`
	}
	if err := json.Unmarshal(node.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.AssetIDs) != 1 || payload.AssetIDs[0] != keepID {
		t.Fatalf("node payload asset_ids=%v, want [%d]", payload.AssetIDs, keepID)
	}

	// Verify the new unique index is installed on domain alone.
	var indexDef string
	if err := d.QueryRow(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'uq_av2_subdomain'`).Scan(&indexDef); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(indexDef, "record_type") {
		t.Fatalf("uq_av2_subdomain still references record_type: %s", indexDef)
	}
}

func TestLLMUsageSpecificWorkerAttributionAndRoleAggregation(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	task := fmt.Sprintf("w6c-worker-attr-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, task) })

	baseJudge, err := d.JudgeUsageStats(30)
	if err != nil {
		t.Fatal(err)
	}

	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:Worker-67", Model: "m", LatencyMs: 100, InputTokens: 500, OutputTokens: 100})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:Worker-67", Model: "m", LatencyMs: 200, InputTokens: 300, OutputTokens: 50})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:sqli-probe", Model: "m", LatencyMs: 400, InputTokens: 200, OutputTokens: 40})
	// A child worker literally named "judge" is prefixed as "worker:judge" and
	// must NOT pollute JudgeUsageStats (WHERE worker = 'judge').
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:judge", Model: "m", LatencyMs: 120, InputTokens: 50, OutputTokens: 10})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "planner", Model: "m", LatencyMs: 300, InputTokens: 400, OutputTokens: 80})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "judge", Model: "m", LatencyMs: 80, InputTokens: 100, OutputTokens: 20})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "main", Model: "m", LatencyMs: 90, InputTokens: 60, OutputTokens: 15})

	byWorker, err := d.UsageByWorker(task)
	if err != nil {
		t.Fatal(err)
	}
	workerMap := map[string]WorkerUsage{}
	for _, item := range byWorker {
		workerMap[item.Worker] = item
	}
	w67 := workerMap["worker:Worker-67"]
	if w67.Calls != 2 || w67.InputTokens != 800 || w67.OutputTokens != 150 || w67.AvgLatencyMs != 150 || w67.Role != "worker" {
		t.Fatalf("worker:Worker-67=%+v", w67)
	}
	sqli := workerMap["worker:sqli-probe"]
	if sqli.Calls != 1 || sqli.InputTokens != 200 || sqli.Role != "worker" {
		t.Fatalf("worker:sqli-probe=%+v", sqli)
	}

	byRole, err := d.UsageByRole(task)
	if err != nil {
		t.Fatal(err)
	}
	roleMap := map[string]RoleUsage{}
	for _, item := range byRole {
		roleMap[item.Role] = item
	}
	wRole := roleMap["worker"]
	if wRole.Calls != 4 || wRole.InputTokens != 1050 || wRole.OutputTokens != 200 {
		t.Fatalf("worker role=%+v, want calls=4 in=1050 out=200", wRole)
	}
	if roleMap["planner"].Calls != 1 || roleMap["judge"].Calls != 1 || roleMap["mainagent"].Calls != 1 {
		t.Fatalf("role buckets=%+v", roleMap)
	}

	afterJudge, err := d.JudgeUsageStats(30)
	if err != nil {
		t.Fatal(err)
	}
	if afterJudge.Calls-baseJudge.Calls != 1 || afterJudge.InputTokens-baseJudge.InputTokens != 100 {
		t.Fatalf("JudgeUsageStats delta calls=%d in=%d, want 1/100 (worker:judge leaked?)",
			afterJudge.Calls-baseJudge.Calls, afterJudge.InputTokens-baseJudge.InputTokens)
	}
}

func TestDBBuiltinCatalogDigestFastPath(t *testing.T) {
	digest := BuiltinCatalogDigest()
	if len(digest) != 64 || digest != BuiltinCatalogDigest() {
		t.Fatalf("non-deterministic or invalid BuiltinCatalogDigest: %q", digest)
	}
	d := openTest(t)
	stored, ok, err := d.GetSetting(dbBuiltinsDigestSettingKey)
	if err != nil || !ok || stored != digest {
		t.Fatalf("stored %s=%q ok=%v err=%v, want %q", dbBuiltinsDigestSettingKey, stored, ok, err, digest)
	}
	hasAgents, err := d.HasAnyAgent()
	if err != nil || !hasAgents {
		t.Fatalf("HasAnyAgent=%v err=%v", hasAgents, err)
	}
}
