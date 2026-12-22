// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// testSetup opens the configured test database and returns both stores.
func testSetup(t *testing.T) (*DB, *AssetStore, *CompanyStore) {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	return d, d.Assets(), d.Companies()
}

func deleteAsset(d *DB, id int64) {
	d.Exec(`DELETE FROM assets WHERE id = $1`, id)
}

func uniqueStamp() int64 { return time.Now().UnixNano() }

func uniqueNetwork(stamp int64) (network, address string) {
	segment := uint64(stamp) & 0xffff
	network = fmt.Sprintf("2001:db8:%x::/64", segment)
	address = fmt.Sprintf("2001:db8:%x::10", segment)
	return
}

// ── root domains ────────────────────────────────────────────────────────────

func TestUpsertRootDomainMergesAndKeepsICP(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	domain := fmt.Sprintf("root-%d.example", uniqueStamp())
	id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: " " + strings.ToUpper(domain) + ". ", ICP: "A12345", TaskID: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)

	again, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: domain, TaskID: 2})
	if err != nil {
		t.Fatal(err)
	}
	if again != id {
		t.Fatalf("root domain dedup: %d != %d", again, id)
	}
	var icp *string
	var taskIDsRaw []byte
	if err := d.QueryRow(`SELECT icp, array_to_json(task_ids)::text FROM assets WHERE id=$1`, id).Scan(&icp, &taskIDsRaw); err != nil {
		t.Fatal(err)
	}
	if icp == nil || *icp != "A12345" {
		t.Fatalf("ICP was not preserved: %v", icp)
	}
	var taskIDs []int64
	if err := json.Unmarshal(taskIDsRaw, &taskIDs); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(taskIDs, int64(1)) || !slices.Contains(taskIDs, int64(2)) {
		t.Fatalf("task ids not merged: %v", taskIDs)
	}
}

func TestUpsertRootDomainRequiresDomain(t *testing.T) {
	_, assets, _ := testSetup(t)
	if _, err := assets.UpsertRootDomain(UpsertRootDomainReq{}); err == nil {
		t.Fatal("empty domain accepted")
	}
}

// ── IP assets ───────────────────────────────────────────────────────────────

func TestUpsertIPDerivesSegmentAndMergesPorts(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	id, err := assets.UpsertIP(UpsertIPReq{
		IP:        "192.0.2.5",
		OpenPorts: []PortService{{Port: 22, Service: "ssh"}, {Port: 80, Service: "http"}},
		TaskID:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)

	var segment *string
	if err := d.QueryRow(`SELECT c_segment::text FROM assets WHERE id=$1`, id).Scan(&segment); err != nil {
		t.Fatal(err)
	}
	if segment == nil || *segment != "192.0.2.0/24" {
		t.Fatalf("c_segment=%v want 192.0.2.0/24", segment)
	}
	if again, err := assets.UpsertIP(UpsertIPReq{IP: "192.0.2.5", OpenPorts: []PortService{{Port: 443, Service: "https"}}, TaskID: 2}); err != nil || again != id {
		t.Fatalf("dedup id=%d err=%v", again, err)
	}
	var ports int
	if err := d.QueryRow(`SELECT cardinality(open_ports) FROM assets WHERE id=$1`, id).Scan(&ports); err != nil {
		t.Fatal(err)
	}
	if ports != 3 {
		t.Fatalf("open_ports=%d want 3", ports)
	}
}

func TestUpsertIPUnionsBoundDomains(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	id, err := assets.UpsertIP(UpsertIPReq{IP: "192.0.2.44", BoundDomains: []string{"a.example"}})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)
	if _, err := assets.UpsertIP(UpsertIPReq{IP: "192.0.2.44", BoundDomains: []string{"a.example", "b.example"}}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow(`SELECT cardinality(bound_domains) FROM assets WHERE id=$1`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("bound_domains=%d want 2", count)
	}
}

func TestAppendIPPortDeduplicatesByPort(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	id, err := assets.UpsertIP(UpsertIPReq{IP: "192.0.2.77"})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)
	for _, port := range []struct {
		number  int
		service string
	}{{3306, "mysql"}, {22, "ssh"}, {22, ""}} {
		if err := assets.AppendIPPort("192.0.2.77", port.number, port.service); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var bestService string
	if err := d.QueryRow(`SELECT cardinality(open_ports),
		(SELECT elem->>'service' FROM unnest(open_ports) elem WHERE (elem->>'port')::int=22)
		FROM assets WHERE id=$1`, id).Scan(&count, &bestService); err != nil {
		t.Fatal(err)
	}
	if count != 2 || bestService != "ssh" {
		t.Fatalf("ports=%d service=%q, want 2/ssh", count, bestService)
	}
}

// ── subdomains ──────────────────────────────────────────────────────────────

func TestUpsertSubdomainRegistersRootAndAddresses(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	root := fmt.Sprintf("subroot-%d.example", stamp)
	domain := "api." + root
	id, err := assets.UpsertSubdomain(UpsertSubdomainReq{
		Domain: domain, RecordType: "A", RecordValue: []string{"198.51.100.8,198.51.100.9"}, ICP: "B99", TaskID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE domain IN ($1,$2) OR ip IN ('198.51.100.8','198.51.100.9')`, domain, root)

	var storedRoot, ip string
	if err := d.QueryRow(`SELECT root_domain, ip FROM assets WHERE id=$1`, id).Scan(&storedRoot, &ip); err != nil {
		t.Fatal(err)
	}
	if storedRoot != root || ip != "198.51.100.8" {
		t.Fatalf("root=%q ip=%q", storedRoot, ip)
	}
	var roots, addresses int
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE type='root_domain' AND domain=$1`, root).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE type='ip' AND ip IN ('198.51.100.8','198.51.100.9')`).Scan(&addresses); err != nil {
		t.Fatal(err)
	}
	if roots != 1 || addresses != 2 {
		t.Fatalf("root rows=%d address rows=%d", roots, addresses)
	}
}

func TestUpsertSubdomainDedups(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	domain := fmt.Sprintf("dedup-%d.example", uniqueStamp())
	first, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: domain, RecordType: "A", RecordValue: []string{"203.0.113.5"}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE domain=$1 OR ip='203.0.113.5' OR domain=$2`, domain, strings.TrimPrefix(domain, "dedup-"))
	second, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: domain, RecordType: "A", RecordValue: []string{"203.0.113.5"}})
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("subdomain dedup: %d vs %d", second, first)
	}
}

// ── apps ────────────────────────────────────────────────────────────────────

func TestUpsertAppDedupsByBundleAndName(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	bundle := fmt.Sprintf("com.example.%d", uniqueStamp())
	byBundle, err := assets.UpsertApp(UpsertAppReq{Name: "Bundle App", BundleID: bundle, Category: "tools"})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, byBundle)
	if again, err := assets.UpsertApp(UpsertAppReq{Name: "Bundle App Renamed", BundleID: bundle}); err != nil || again != byBundle {
		t.Fatalf("bundle dedup: id=%d err=%v", again, err)
	}

	name := fmt.Sprintf("Named App %d", uniqueStamp())
	byName, err := assets.UpsertApp(UpsertAppReq{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, byName)
	if again, err := assets.UpsertApp(UpsertAppReq{Name: name, Category: "utility"}); err != nil || again != byName {
		t.Fatalf("name dedup: id=%d err=%v", again, err)
	}
}

func TestUpsertAppExplicitCompanyWins(t *testing.T) {
	d, assets, companies := testSetup(t)
	defer d.Close()

	explicit, _, err := companies.UpsertCompany(fmt.Sprintf("Explicit App Co %d", uniqueStamp()), "")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupCompany(d, explicit)
	scopeCompany, _, err := companies.UpsertCompany(fmt.Sprintf("Scope App Co %d", uniqueStamp()), "")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupCompany(d, scopeCompany)
	icp := fmt.Sprintf("ICP-APP-%d", uniqueStamp())
	if _, _, invalid, errs := companies.AddScopeInputs(scopeCompany, []ScopeInput{{Kind: "icp", Value: icp}}, "test"); invalid != 0 {
		t.Fatalf("seed scope: %v", errs)
	}

	id, err := assets.UpsertApp(UpsertAppReq{Name: fmt.Sprintf("Explicit App %d", uniqueStamp()), ICP: icp, CompanyID: &explicit})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)
	var companyID *int64
	var source string
	if err := d.QueryRow(`SELECT company_id, company_source FROM assets WHERE id=$1`, id).Scan(&companyID, &source); err != nil {
		t.Fatal(err)
	}
	if companyID == nil || *companyID != explicit || source != "explicit" {
		t.Fatalf("company=%v source=%q", companyID, source)
	}
}

// ── HTTP services ───────────────────────────────────────────────────────────

func TestUpsertHTTPServiceMergesTechnologies(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	url := fmt.Sprintf("https://www.%d.example/", uniqueStamp())
	status := 200
	length := int64(1024)
	first, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: url, Technologies: []string{"nginx", "vue"}, StatusCode: &status, ContentLength: &length, PageTitle: "Site", TaskID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE url=$1 OR domain IN (SELECT domain FROM assets WHERE id=$2) OR root_domain=(SELECT root_domain FROM assets WHERE id=$2)`, url, first)

	second, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{URL: strings.ToUpper(url), Technologies: []string{"react", "vue"}, TaskID: 2})
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("http dedup: %d vs %d", second, first)
	}
	var techsRaw []byte
	if err := d.QueryRow(`SELECT array_to_json(technologies)::text FROM assets WHERE id=$1`, first).Scan(&techsRaw); err != nil {
		t.Fatal(err)
	}
	var techs []string
	if err := json.Unmarshal(techsRaw, &techs); err != nil {
		t.Fatal(err)
	}
	if len(techs) != 3 {
		t.Fatalf("technologies=%v want 3 unique", techs)
	}
}

func TestUpsertHTTPServiceMergesAuth(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	url := fmt.Sprintf("http://auth-%d.example/", uniqueStamp())
	first, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: url, Auth: []map[string]any{{"type": "basic", "username": "admin"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE url=$1 OR domain IN (SELECT domain FROM assets WHERE id=$2) OR root_domain=(SELECT root_domain FROM assets WHERE id=$2)`, url, first)
	second, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: url, Auth: []map[string]any{{"type": "bearer", "token": "tok"}},
	})
	if err != nil || second != first {
		t.Fatalf("dedup: id=%d err=%v", second, err)
	}
	var count int
	if err := d.QueryRow(`SELECT cardinality(auth) FROM assets WHERE id=$1`, first).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("auth=%d want 2", count)
	}
}

// ── other services and endpoints ────────────────────────────────────────────

func TestUpsertOtherServiceDedupsAndRegistersPort(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	ip := "198.18.0.1"
	first, err := assets.UpsertOtherService(UpsertOtherServiceReq{IP: ip, Port: 22, ServiceName: " SSH ", TaskID: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE (type='service' AND ip=$1) OR (type='ip' AND ip=$1)`, ip)
	second, err := assets.UpsertOtherService(UpsertOtherServiceReq{IP: ip, Port: 22, ServiceName: "ssh"})
	if err != nil || second != first {
		t.Fatalf("dedup: id=%d err=%v", second, err)
	}
	var ports int
	if err := d.QueryRow(`SELECT cardinality(open_ports) FROM assets WHERE type='ip' AND ip=$1`, ip).Scan(&ports); err != nil {
		t.Fatal(err)
	}
	if ports != 1 {
		t.Fatalf("open ports=%d want 1", ports)
	}
}

func TestUpsertOtherServiceMergesAuth(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	ip := "198.18.1.1"
	first, err := assets.UpsertOtherService(UpsertOtherServiceReq{
		IP: ip, Port: 3306, ServiceName: "mysql", Auth: []map[string]any{{"username": "admin"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE (type='service' AND ip=$1) OR (type='ip' AND ip=$1)`, ip)
	second, err := assets.UpsertOtherService(UpsertOtherServiceReq{
		IP: ip, Port: 3306, ServiceName: "mysql", Auth: []map[string]any{{"username": "root"}},
	})
	if err != nil || second != first {
		t.Fatalf("dedup: id=%d err=%v", second, err)
	}
	var count int
	if err := d.QueryRow(`SELECT cardinality(auth) FROM assets WHERE id=$1`, first).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("auth=%d want 2", count)
	}
}

func TestUpsertOtherServiceRequiresFields(t *testing.T) {
	_, assets, _ := testSetup(t)
	cases := []UpsertOtherServiceReq{
		{},
		{IP: "198.18.2.1"},
		{IP: "198.18.2.1", Port: 22},
	}
	for _, req := range cases {
		if _, err := assets.UpsertOtherService(req); err == nil {
			t.Fatalf("accepted incomplete request %+v", req)
		}
	}
}

func TestUpsertEndpointDedupsAndMergesParams(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	url := fmt.Sprintf("https://api.%d.example/users?id=1", uniqueStamp())
	first, err := assets.UpsertEndpoint(UpsertEndpointReq{
		URL: url, Method: "get", Params: []map[string]any{{"location": "query", "name": "id", "value": "1"}}, TaskID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE url=$1 OR domain IN (SELECT domain FROM assets WHERE id=$2) OR root_domain=(SELECT root_domain FROM assets WHERE id=$2)`, url, first)
	second, err := assets.UpsertEndpoint(UpsertEndpointReq{
		URL: url, Method: "GET", Params: []map[string]any{{"location": "query", "name": "filter", "value": "active"}}, TaskID: 2,
	})
	if err != nil || second != first {
		t.Fatalf("dedup: id=%d err=%v", second, err)
	}
	var method string
	var params int
	if err := d.QueryRow(`SELECT method, cardinality(params) FROM assets WHERE id=$1`, first).Scan(&method, &params); err != nil {
		t.Fatal(err)
	}
	if method != "GET" || params != 2 {
		t.Fatalf("method=%q params=%d", method, params)
	}
}

func TestUpsertEndpointRequiresFields(t *testing.T) {
	_, assets, _ := testSetup(t)
	if _, err := assets.UpsertEndpoint(UpsertEndpointReq{Method: "GET"}); err == nil {
		t.Fatal("empty URL accepted")
	}
	if _, err := assets.UpsertEndpoint(UpsertEndpointReq{URL: "https://e.example/"}); err == nil {
		t.Fatal("empty method accepted")
	}
}

// ── IP guard ────────────────────────────────────────────────────────────────

func TestAssetIPRejectsHostname(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	hostname := fmt.Sprintf("cdn-%d.example", uniqueStamp())
	calls := map[string]func() (int64, error){
		"ip": func() (int64, error) { return assets.UpsertIP(UpsertIPReq{IP: hostname}) },
		"http service": func() (int64, error) {
			return assets.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://example.com/", IP: hostname})
		},
		"other service": func() (int64, error) {
			return assets.UpsertOtherService(UpsertOtherServiceReq{IP: hostname, Port: 22, ServiceName: "ssh"})
		},
		"endpoint": func() (int64, error) {
			return assets.UpsertEndpoint(UpsertEndpointReq{URL: "https://example.com/a", Method: "GET", IP: hostname})
		},
	}
	for name, call := range calls {
		_, err := call()
		if !errors.Is(err, ErrAssetIPInvalid) || !strings.Contains(err.Error(), hostname) || !strings.Contains(err.Error(), "type=subdomain") {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
	id, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{URL: fmt.Sprintf("https://empty-%d.example/", uniqueStamp())})
	if err != nil {
		t.Fatalf("empty ip rejected: %v", err)
	}
	deleteAsset(d, id)
	id, err = assets.UpsertIP(UpsertIPReq{IP: "203.0.113.7"})
	if err != nil {
		t.Fatalf("valid ip rejected: %v", err)
	}
	deleteAsset(d, id)
}

// ── queries and deletes ─────────────────────────────────────────────────────

func TestAssetQueryByTypeAndCount(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	domain := fmt.Sprintf("bytype-%d.example", uniqueStamp())
	id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)

	rows, err := assets.QueryByType("root_domain", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(asset *Asset) bool { return asset.ID == id }) {
		t.Fatal("row missing from QueryByType")
	}
	if count, err := assets.CountByType("root_domain"); err != nil || count < 1 {
		t.Fatalf("CountByType=%d err=%v", count, err)
	}
}

func TestAssetQueryByTaskPagingAndDelete(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	taskID := uniqueStamp()
	const total = 7
	ids := make([]int64, 0, total)
	for i := range total {
		id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: fmt.Sprintf("page-%d-%d.example", taskID, i), TaskID: taskID})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	defer d.Exec(`DELETE FROM assets WHERE id=ANY($1::bigint[])`, ids)

	seen := map[int64]bool{}
	for offset := 0; offset < total; offset += 3 {
		page, err := assets.QueryByTask(taskID, "root_domain", 3, offset)
		if err != nil {
			t.Fatal(err)
		}
		for _, asset := range page {
			if seen[asset.ID] {
				t.Fatalf("asset %d returned twice", asset.ID)
			}
			seen[asset.ID] = true
		}
	}
	if len(seen) != total {
		t.Fatalf("saw %d assets want %d", len(seen), total)
	}
	count, err := assets.CountByTask(taskID, "")
	if err != nil || count != total {
		t.Fatalf("CountByTask=%d err=%v", count, err)
	}
	// offset past the end stays empty
	if rest, err := assets.QueryByTask(taskID, "", 10, count); err != nil || len(rest) != 0 {
		t.Fatalf("past-end page=%d err=%v", len(rest), err)
	}

	// share one asset with a second task, then delete: exclusive rows go, the
	// shared row only loses the deleted task id.
	sharedID := ids[0]
	if _, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: fmt.Sprintf("page-%d-0.example", taskID), TaskID: taskID + 1}); err != nil {
		t.Fatal(err)
	}
	deleted, err := assets.DeleteByTaskID(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != total-1 {
		t.Fatalf("deleted=%d want %d", deleted, total-1)
	}
	remaining, err := assets.GetByIDs([]int64{sharedID})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || slices.Contains(remaining[0].TaskIDs, taskID) || !slices.Contains(remaining[0].TaskIDs, taskID+1) {
		t.Fatalf("shared row after delete: %+v", remaining)
	}
}

func TestAssetPaginationUsesStableIDTieBreaker(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	domainPrefix := fmt.Sprintf("stable-%d", stamp)
	seen := time.Date(2026, time.August, 21, 9, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, 5)
	for i := range 5 {
		var id int64
		if err := d.QueryRow(`INSERT INTO assets(type,domain,root_domain,task_ids,last_seen)
			VALUES ('root_domain',$1,$1,ARRAY[$2]::bigint[],$3) RETURNING id`,
			fmt.Sprintf("%s-%d.invalid", domainPrefix, i), stamp, seen).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	defer d.Exec(`DELETE FROM assets WHERE id=ANY($1::bigint[])`, ids)

	want := slices.Clone(ids)
	slices.Reverse(want)
	collect := func(query func(limit, offset int) ([]*Asset, error)) []int64 {
		t.Helper()
		var got []int64
		for offset := 0; offset < len(ids); offset += 2 {
			page, err := query(2, offset)
			if err != nil {
				t.Fatal(err)
			}
			for _, asset := range page {
				got = append(got, asset.ID)
			}
		}
		return got
	}
	if got := collect(func(limit, offset int) ([]*Asset, error) {
		return assets.QueryByTask(stamp, "root_domain", limit, offset)
	}); !slices.Equal(got, want) {
		t.Fatalf("task order=%v want=%v", got, want)
	}
	if got := collect(func(limit, offset int) ([]*Asset, error) {
		return assets.QueryDSL(domainPrefix, "root_domain", 0, limit, offset)
	}); !slices.Equal(got, want) {
		t.Fatalf("DSL order=%v want=%v", got, want)
	}
}

func TestAssetQueryByCompany(t *testing.T) {
	d, assets, companies := testSetup(t)
	defer d.Close()

	companyID, _, err := companies.UpsertCompany(fmt.Sprintf("Asset Query Co %d", uniqueStamp()), "")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupCompany(d, companyID)
	domain := fmt.Sprintf("bycompany-%d.example", uniqueStamp())
	if _, _, invalid, errs := companies.AddScope(companyID, []string{domain}, "test"); invalid != 0 {
		t.Fatalf("scope: %v", errs)
	}
	id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)

	rows, err := assets.QueryByCompany(companyID, "root_domain", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(asset *Asset) bool { return asset.ID == id }) {
		t.Fatal("attributed row missing")
	}
	if count, err := assets.CountByCompany(companyID, "root_domain"); err != nil || count < 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestAssetHostsByTask(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	taskID := uniqueStamp()
	domain := fmt.Sprintf("hosts-%d.example", uniqueStamp())
	id, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://" + domain + "/path", TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE task_ids @> ARRAY[$1]::bigint[]`, taskID)

	hosts, err := assets.HostsByTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(hosts, domain) || !slices.IsSorted(hosts) {
		t.Fatalf("hosts=%v", hosts)
	}
	if len(hosts) != len(slices.Compact(slices.Clone(hosts))) {
		t.Fatalf("duplicate hosts: %v", hosts)
	}
	_ = id
}

func TestAssetDeleteByHostAndIDs(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	root := fmt.Sprintf("delhost-%d.example", stamp)
	sub := "api." + root
	if _, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: sub}); err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE domain IN ($1,$2)`, root, sub)

	counts, err := assets.DeleteByHost(" " + strings.ToUpper(sub) + " ")
	if err != nil {
		t.Fatal(err)
	}
	if counts["subdomain"] != 1 {
		t.Fatalf("counts=%v", counts)
	}
	rest, err := assets.GetByIDs([]int64{})
	if err != nil || rest != nil {
		t.Fatalf("empty GetByIDs=%v err=%v", rest, err)
	}
	if deleted, err := assets.DeleteByIDs(nil); err != nil || deleted != 0 {
		t.Fatalf("empty DeleteByIDs=%d err=%v", deleted, err)
	}
}

func TestAssetCountsByType(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: fmt.Sprintf("counts-%d.example", uniqueStamp())})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, id)
	counts, err := assets.CountsByType()
	if err != nil {
		t.Fatal(err)
	}
	if counts["root_domain"] == 0 {
		t.Fatal("root_domain count is zero")
	}
}

// ── helpers ─────────────────────────────────────────────────────────────────

func TestAssetCalcCSegment(t *testing.T) {
	cases := map[string]string{
		"192.168.1.5": "192.168.1.0/24",
		"10.0.0.255":  "10.0.0.0/24",
		"2001:db8::9": "2001:db8::/48",
		"":            "",
		"notanip":     "",
	}
	for input, want := range cases {
		if got := calcCSegment(input); got != want {
			t.Fatalf("calcCSegment(%q)=%q want %q", input, got, want)
		}
	}
}

func TestAssetMarshalStringArray(t *testing.T) {
	if got := marshalStringArray([]string{"a", "b"}); got != `{"a","b"}` {
		t.Fatalf("got %q", got)
	}
	if got := marshalStringArray(nil); got != "{}" {
		t.Fatalf("empty got %q", got)
	}
	if got := marshalStringArray([]string{`a"b`}); got != `{"a\"b"}` {
		t.Fatalf("quote got %q", got)
	}
}

func TestAssetNormalizeURL(t *testing.T) {
	cases := map[string]string{
		"HTTPS://Example.COM/path": "https://example.com/path",
		"http://example.com/":      "http://example.com",
		"http://example.com/page":  "http://example.com/page",
	}
	for input, want := range cases {
		if got := normalizeURL(input); got != want {
			t.Fatalf("normalizeURL(%q)=%q want %q", input, got, want)
		}
	}
}

// ── DSL ─────────────────────────────────────────────────────────────────────

func TestAssetDSLPrecedenceAndQuoting(t *testing.T) {
	node, err := ParseDSL(`alpha OR beta AND "two words"`)
	if err != nil {
		t.Fatal(err)
	}
	if node.kind != astOr || len(node.children) != 2 || node.children[1].kind != astAnd {
		t.Fatalf("tree=%+v", node)
	}
	if node.children[0].expr.Value != "alpha" || node.children[1].children[1].expr.Value != "two words" {
		t.Fatalf("values not parsed")
	}
	node, err = ParseDSL(`(alpha OR beta) AND gamma`)
	if err != nil {
		t.Fatal(err)
	}
	if node.kind != astAnd || node.children[0].kind != astOr {
		t.Fatalf("tree=%+v", node)
	}
	if node, err := ParseDSL("  "); err != nil || node != nil {
		t.Fatalf("empty=%+v err=%v", node, err)
	}
}

func TestAssetDSLCompileOperators(t *testing.T) {
	cases := []struct {
		query string
		where string
		arg   any
	}{
		{"domain=foo", `domain ILIKE $1 ESCAPE '\'`, "%foo%"},
		{"domain==foo", "domain = $1", "foo"},
		{"domain!=foo", `domain NOT ILIKE $1 ESCAPE '\'`, "%foo%"},
		{"port>8080", "port > $1", 8080},
		{"status_code<=200", "status_code <= $1", 200},
		{"task_id=7", "$1 = ANY(task_ids)", int64(7)},
		{"company_id=9", "company_id = $1", int64(9)},
		{"technology==nginx", "$1 = ANY(technologies)", "nginx"},
		{"tech!=nginx", `NOT EXISTS (SELECT 1 FROM unnest(technologies) t(v) WHERE v ILIKE $1 ESCAPE '\')`, "%nginx%"},
		{"technologies=ng", `EXISTS (SELECT 1 FROM unnest(technologies) t(v) WHERE v ILIKE $1 ESCAPE '\')`, "%ng%"},
		{"domain=50%_test", `domain ILIKE $1 ESCAPE '\'`, `%50\%\_test%`},
	}
	for _, tc := range cases {
		node, err := ParseDSL(tc.query)
		if err != nil {
			t.Fatalf("%s: %v", tc.query, err)
		}
		where, args, err := buildDSLWhere(node)
		if err != nil {
			t.Fatalf("%s: %v", tc.query, err)
		}
		if where != tc.where || len(args) != 1 || args[0] != tc.arg {
			t.Fatalf("%s => %q %v want %q %v", tc.query, where, args, tc.where, tc.arg)
		}
	}
	node, _ := ParseDSL("domain=foo")
	where, args, err := buildDSLWhereBase(node, 1)
	if err != nil || where != `domain ILIKE $2 ESCAPE '\'` || args[0] != "%foo%" {
		t.Fatalf("base => %q %v err=%v", where, args, err)
	}
}

func TestAssetDSLBareTextSearchesArrays(t *testing.T) {
	node, err := ParseDSL("nginx")
	if err != nil {
		t.Fatal(err)
	}
	where, args, err := buildDSLWhere(node)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"domain ILIKE", "ip ILIKE", "unnest(technologies)", "unnest(bound_domains)", "page_title ILIKE"} {
		if !strings.Contains(where, fragment) {
			t.Fatalf("bare where missing %q: %s", fragment, where)
		}
	}
	if len(args) != 1 || args[0] != "%nginx%" {
		t.Fatalf("args=%v", args)
	}
}

func TestAssetDSLErrors(t *testing.T) {
	for _, query := range []string{
		"(alpha AND",
		"alpha)",
		"alpha AND",
		"task_id=nope",
		"company_id=nope",
		"port=nope",
		"domain>value",
		"tech>=value",
	} {
		if err := ValidateDSL(query); err == nil {
			t.Fatalf("ValidateDSL(%q) accepted", query)
		}
	}
	if err := ValidateDSL(`domain=ok AND (port>=1 OR tech==x)`); err != nil {
		t.Fatalf("valid DSL rejected: %v", err)
	}
}

func TestAssetDSLQueryAndCount(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	task, err := d.CreateTask("dsl query", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	taskID := task.ID
	marker := fmt.Sprintf("dslmark%d", stamp)
	ids := make([]int64, 0, 2)
	for i := 0; i < 2; i++ {
		id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: fmt.Sprintf("%s-%d.example", marker, i), TaskID: taskID})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	defer d.Exec(`DELETE FROM assets WHERE id=ANY($1::bigint[])`, ids)
	for _, id := range ids {
		if err := assets.SetTaskAssetSource(taskID, id, "test", "summary", nil); err != nil {
			t.Fatal(err)
		}
	}

	total, err := assets.CountDSL(marker, "root_domain", 0)
	if err != nil || total != 2 {
		t.Fatalf("count=%d err=%v", total, err)
	}
	rows, err := assets.QueryDSL(fmt.Sprintf("domain=%s AND task_id=%d", marker, taskID), "root_domain", taskID, 1, 0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if rows[0].TaskSource == "" {
		t.Fatal("task query did not hydrate task source")
	}
	if outside, err := assets.QueryDSL(marker, "root_domain", taskID+1, 10, 0); err != nil || len(outside) != 0 {
		t.Fatalf("wrong-task rows=%d err=%v", len(outside), err)
	}
	if counted, err := assets.CountDSL(marker, "", taskID); err != nil || counted != 2 {
		t.Fatalf("task count=%d err=%v", counted, err)
	}
}
