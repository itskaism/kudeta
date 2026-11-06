// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// testDB opens the configured database and skips when Postgres is absent.
func testDB(t *testing.T) *db.DB {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	return d
}

func callInsertAssets(t *testing.T, ts *ToolSet, payload any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(payload)
	result, err := ts.insertAssets().Call(context.Background(), raw, nil)
	if err != nil {
		t.Fatalf("insert_assets transport error: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(result.Flatten()), &out); err != nil {
		t.Fatalf("decode result: %v\nraw=%s", err, result.Flatten())
	}
	return out
}

func insertFixture(t *testing.T) (*db.DB, *ToolSet) {
	t.Helper()
	d := testDB(t)
	ts := NewToolSet(nil, "")
	ts.SetAssetStore(d.Assets(), d.Companies())
	return d, ts
}

func assertNoInsertErrors(t *testing.T, out map[string]any) {
	t.Helper()
	if errs, _ := out["errors"].([]any); len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
}

func TestInsertSubdomainCreatesRootAndIP(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE domain IN ('ia-sub.sideeffect-test.com','sideeffect-test.com') OR ip='7.8.9.10'`)

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []any{map[string]any{
			"type": "subdomain", "domain": "ia-sub.sideeffect-test.com",
			"record_type": "A", "record_value": []string{"7.8.9.10"},
		}},
		"task_id": 999,
	})
	assertNoInsertErrors(t, out)
	results, _ := out["results"].([]any)
	if len(results) == 0 {
		t.Fatal("no result returned")
	}

	var rootCount int
	d.QueryRow(`SELECT count(*) FROM assets WHERE type='root_domain' AND domain='sideeffect-test.com'`).Scan(&rootCount)
	if rootCount != 1 {
		t.Errorf("root domain side effect missing: %d", rootCount)
	}
	var ipID int64
	var boundRaw []byte
	d.QueryRow(`SELECT id, array_to_json(bound_domains)::text FROM assets WHERE type='ip' AND ip='7.8.9.10'`).Scan(&ipID, &boundRaw)
	if ipID == 0 {
		t.Error("IP side effect missing")
	}
	var domains []string
	json.Unmarshal(boundRaw, &domains)
	if !contains(domains, "ia-sub.sideeffect-test.com") {
		t.Errorf("bound_domains=%v, want the subdomain", domains)
	}
	var recordRaw []byte
	d.QueryRow(`SELECT array_to_json(record_value)::text FROM assets WHERE type='subdomain' AND domain='ia-sub.sideeffect-test.com'`).Scan(&recordRaw)
	var records []string
	json.Unmarshal(recordRaw, &records)
	if len(records) == 0 || records[0] != "7.8.9.10" {
		t.Errorf("record_value=%v", records)
	}
}

func TestInsertSubdomainWithSeveralIPs(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE domain IN ('multi.multiip-test.io','multiip-test.io') OR ip IN ('1.1.1.1','2.2.2.2')`)

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []any{map[string]any{
			"type": "subdomain", "domain": "multi.multiip-test.io",
			"record_type": "A", "record_value": []string{"1.1.1.1", "2.2.2.2"},
		}},
	})
	assertNoInsertErrors(t, out)

	for _, ip := range []string{"1.1.1.1", "2.2.2.2"} {
		var count int
		d.QueryRow(`SELECT count(*) FROM assets WHERE type='ip' AND ip=$1`, ip).Scan(&count)
		if count != 1 {
			t.Errorf("IP %s asset not created", ip)
		}
	}
	var recordRaw []byte
	d.QueryRow(`SELECT array_to_json(record_value)::text FROM assets WHERE type='subdomain' AND domain='multi.multiip-test.io'`).Scan(&recordRaw)
	var records []string
	json.Unmarshal(recordRaw, &records)
	if len(records) != 2 {
		t.Errorf("record_value=%v, want both IPs", records)
	}
}

func TestInsertHTTPServiceStoresTechAndLinksIP(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE url='https://tech-test.example.com' OR domain IN ('tech-test.example.com','example.com') OR ip='3.4.5.6'`)

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []any{map[string]any{
			"type": "service", "url": "https://tech-test.example.com",
			"service_ip": "3.4.5.6", "technologies": []string{"Nginx", "Vue.js", "Cloudflare"},
			"status_code": 200, "page_title": "Tech Test Site",
		}},
		"task_id": 888,
	})
	assertNoInsertErrors(t, out)

	var techCount int
	d.QueryRow(`SELECT array_length(technologies,1) FROM assets WHERE url='https://tech-test.example.com'`).Scan(&techCount)
	if techCount != 3 {
		t.Errorf("technologies=%d, want 3", techCount)
	}
	assets, err := d.Assets().QueryByType("service", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found *db.Asset
	for _, asset := range assets {
		if asset.URL == "https://tech-test.example.com" {
			found = asset
			break
		}
	}
	if found == nil || len(found.Technologies) != 3 {
		t.Fatalf("technology roundtrip failed: %+v", found)
	}

	var ipID int64
	var boundRaw []byte
	var portCount int
	d.QueryRow(`SELECT id, array_to_json(bound_domains)::text FROM assets WHERE type='ip' AND ip='3.4.5.6'`).Scan(&ipID, &boundRaw)
	if ipID == 0 {
		t.Fatal("IP side effect missing")
	}
	var bound []string
	json.Unmarshal(boundRaw, &bound)
	if !contains(bound, "tech-test.example.com") {
		t.Errorf("bound_domains=%v, want the service host", bound)
	}
	d.QueryRow(`SELECT cardinality(open_ports) FROM assets WHERE type='ip' AND ip='3.4.5.6'`).Scan(&portCount)
	if portCount == 0 {
		t.Error("open_ports side effect missing")
	}
}

func TestInsertOtherServiceDerivesSegmentAndPort(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE (type='service' AND ip='10.20.30.40') OR (type='ip' AND ip='10.20.30.40') OR domain IN ('db.othersvc-test.com','othersvc-test.com')`)

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []any{map[string]any{
			"type": "service", "ip": "10.20.30.40", "domain": "db.othersvc-test.com",
			"port": 3306, "service_name": "mysql",
		}},
	})
	assertNoInsertErrors(t, out)

	var segment *string
	d.QueryRow(`SELECT c_segment::text FROM assets WHERE type='service' AND ip='10.20.30.40'`).Scan(&segment)
	if segment == nil || *segment != "10.20.30.0/24" {
		t.Errorf("c_segment=%v, want 10.20.30.0/24", segment)
	}
	var portCount int
	d.QueryRow(`SELECT cardinality(open_ports) FROM assets WHERE type='ip' AND ip='10.20.30.40'`).Scan(&portCount)
	if portCount == 0 {
		t.Error("open_ports side effect missing")
	}
	var boundRaw []byte
	d.QueryRow(`SELECT array_to_json(bound_domains)::text FROM assets WHERE type='ip' AND ip='10.20.30.40'`).Scan(&boundRaw)
	var bound []string
	json.Unmarshal(boundRaw, &bound)
	if !contains(bound, "db.othersvc-test.com") {
		t.Errorf("bound_domains=%v, want the service domain", bound)
	}
}

func TestInsertMixedBatch(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE domain IN ('batch-sub.batch-test.org','batch-test.org') OR ip='55.66.77.88' OR url IN ('https://batch-test.org/api','https://batch-test.org/api/users')`)

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []any{
			map[string]any{"type": "root_domain", "domain": "batch-test.org"},
			map[string]any{"type": "subdomain", "domain": "batch-sub.batch-test.org", "record_type": "A", "record_value": []string{"55.66.77.88"}},
			map[string]any{"type": "service", "url": "https://batch-test.org/api", "technologies": []string{"Go", "PostgreSQL"}, "status_code": 200},
			map[string]any{"type": "endpoint", "url": "https://batch-test.org/api/users", "method": "GET"},
		},
		"task_id": 777,
	})
	assertNoInsertErrors(t, out)
	if results, _ := out["results"].([]any); len(results) != 4 {
		t.Errorf("results=%d, want 4", len(results))
	}
	for _, check := range []struct{ query, value string }{
		{`SELECT count(*) FROM assets WHERE type='root_domain' AND domain=$1`, "batch-test.org"},
		{`SELECT count(*) FROM assets WHERE type='subdomain' AND domain=$1`, "batch-sub.batch-test.org"},
		{`SELECT count(*) FROM assets WHERE type='service' AND url=$1`, "https://batch-test.org/api"},
		{`SELECT count(*) FROM assets WHERE type='endpoint' AND url=$1`, "https://batch-test.org/api/users"},
	} {
		var count int
		d.QueryRow(check.query, check.value).Scan(&count)
		if count != 1 {
			t.Errorf("%s not stored", check.value)
		}
	}
}

func TestInsertAssetsIsIdempotent(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE domain IN ('dedup-ia.deduptest.net','deduptest.net')`)

	payload := map[string]any{"assets": []any{map[string]any{"type": "root_domain", "domain": "deduptest.net"}}}
	idOf := func(out map[string]any) float64 {
		results, _ := out["results"].([]any)
		if len(results) == 0 {
			return 0
		}
		result, _ := results[0].(map[string]any)
		id, _ := result["id"].(float64)
		return id
	}
	first, second := idOf(callInsertAssets(t, ts, payload)), idOf(callInsertAssets(t, ts, payload))
	if first == 0 || first != second {
		t.Errorf("dedup returned %v then %v", first, second)
	}
}

func TestInsertRejectsHostnameIPPerItem(t *testing.T) {
	d, ts := insertFixture(t)
	defer d.Close()
	defer d.Exec(`DELETE FROM assets WHERE ip IN ('198.51.100.23','cdn.badip-test.com') OR domain='badip-test.com'`)

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []any{
			map[string]any{"type": "root_domain", "domain": "badip-test.com"},
			map[string]any{"type": "ip", "ip": "cdn.badip-test.com"},
			map[string]any{"type": "ip", "ip": "198.51.100.23"},
		},
	})
	results, _ := out["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("results=%v, want the two valid entries", out["results"])
	}
	errs, _ := out["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("errors=%v, want exactly the invalid entry", out["errors"])
	}
	entry, _ := errs[0].(map[string]any)
	if index, _ := entry["index"].(float64); int(index) != 1 {
		t.Errorf("error index=%v, want 1", entry["index"])
	}
	message, _ := entry["error"].(string)
	for _, want := range []string{"cdn.badip-test.com", "type=subdomain", "A/AAAA"} {
		if !strings.Contains(message, want) {
			t.Errorf("message %q lacks %q", message, want)
		}
	}
	var stored int
	d.QueryRow(`SELECT count(*) FROM assets WHERE ip='cdn.badip-test.com'`).Scan(&stored)
	if stored != 0 {
		t.Errorf("hostname stored as ip: %d rows", stored)
	}
}
