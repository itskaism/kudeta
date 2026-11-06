// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestCompanyScopeParseLine(t *testing.T) {
	cases := []struct {
		input   string
		kind    string
		wantErr bool
	}{
		{"example.com", "domain", false},
		{"https://sub.example.com/path", "domain", false},
		{"1.2.3.4", "ip", false},
		{"10.0.0.0/8", "", true},
		{"198.51.100.0/24", "cidr", false},
		{"co.uk", "", true},
		{"not a host", "", true},
		{"1.2.3.1-1.2.3.9", "", true},
		{"2001:db8::10", "ip", false},
		{"2001:db8::/16", "", true},
	}
	for _, tc := range cases {
		rule, err := ParseScopeLine(tc.input)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ParseScopeLine(%q)=%+v want error", tc.input, rule)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ParseScopeLine(%q): %v", tc.input, err)
		}
		if rule.Kind != tc.kind {
			t.Fatalf("ParseScopeLine(%q) kind=%q want %q", tc.input, rule.Kind, tc.kind)
		}
	}
}

func TestCompanyScopeAutoClassification(t *testing.T) {
	cases := []struct {
		name       string
		input      string
		kind       string
		normalized string
		wantErr    bool
	}{
		{"domain", "example.com", "domain", "example.com", false},
		{"url", "https://sub.example.com/path", "domain", "sub.example.com", false},
		{"url query", "https://example.com/p?source=x", "domain", "example.com", false},
		{"url credentials", "https://user:pass@example.com/p", "domain", "example.com", false},
		{"url ip", "http://203.0.113.10/path", "ip", "203.0.113.10/32", false},
		{"ipv4", "203.0.113.10", "ip", "203.0.113.10/32", false},
		{"ipv6", "2001:db8::10", "ip", "2001:db8::10/128", false},
		{"cidr", "198.51.100.0/24", "cidr", "198.51.100.0/24", false},
		{"icp", "Bei Jing ICP filing 123", "icp", "beijingicpfiling123", false},
		{"icp uppercase", "Shanghai Filing 9988", "icp", "shanghaifiling9988", false},
		{"icp domain", "icp.example.com", "domain", "icp.example.com", false},
		{"icp dot text", "ICP filing www.example.com", "keyword", "icp filing www.example.com", false},
		{"icp version text", "ACME Corp ICP v1.0", "keyword", "acme corp icp v1.0", false},
		{"keyword", "  ACME   Security  ", "keyword", "acme security", false},
		{"colon keyword", "ACME: Cloud: Security", "keyword", "acme: cloud: security", false},
		{"empty", "  ", "", "", true},
		{"invalid cidr", "10.0.0.0/not-a-prefix", "", "", true},
		{"invalid ipv4", "999.0.0.1", "", "", true},
		{"invalid ipv6", "2001:db8::zz", "", "", true},
		{"invalid ipv6 cidr", "2001:db8::zz/64", "", "", true},
		{"overbroad cidr", "10.0.0.0/8", "", "", true},
		{"bare suffix", "co.uk", "", "", true},
		{"empty label", "foo..example.com", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, err := ParseAutoScopeLine(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("got %+v want error", rule)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if rule.Kind != tc.kind {
				t.Fatalf("kind=%q want %q", rule.Kind, tc.kind)
			}
			got := rule.Value
			if rule.Kind == "domain" {
				got = rule.Domain
			} else if rule.Kind == "ip" || rule.Kind == "cidr" {
				got = rule.Net
			}
			if got != tc.normalized {
				t.Fatalf("normalized=%q want %q", got, tc.normalized)
			}
		})
	}
}

func TestCompanyScopeParseStructured(t *testing.T) {
	icp, err := ParseScopeInput(ScopeInput{Kind: "ICP", Value: " Beijing ICP filing 123-1\t"})
	if err != nil || icp.Kind != "icp" || icp.Value != "beijingicpfiling123-1" {
		t.Fatalf("icp=%+v err=%v", icp, err)
	}
	keyword, err := ParseScopeInput(ScopeInput{Kind: "keyword", Value: "  ACME   Security  "})
	if err != nil || keyword.Value != "acme security" {
		t.Fatalf("keyword=%+v err=%v", keyword, err)
	}
	if _, err := ParseScopeInput(ScopeInput{Kind: "ip", Value: "example.com"}); err == nil {
		t.Fatal("typed IP accepted a domain")
	}
	if _, err := ParseScopeInput(ScopeInput{Kind: "icp", Value: "   "}); err == nil {
		t.Fatal("empty ICP accepted")
	}
	if _, err := ParseScopeInput(ScopeInput{Kind: "bogus", Value: "x"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	// Empty kind defers to the automatic classifier.
	if rule, err := ParseScopeInput(ScopeInput{Value: "auto.example"}); err != nil || rule.Kind != "domain" {
		t.Fatalf("auto rule=%+v err=%v", rule, err)
	}
}

func TestCompanyScopeBounds(t *testing.T) {
	boundary := strings.Repeat("é", MaxCompanyScopeRawRunes)
	if err := ValidateCompanyScopeInputBounds([]ScopeInput{{Kind: "keyword", Value: boundary}}); err != nil {
		t.Fatalf("boundary rejected: %v", err)
	}
	if err := ValidateCompanyScopeInputBounds([]ScopeInput{{Kind: "keyword", Value: boundary + "é"}}); err == nil {
		t.Fatal("oversized value accepted")
	}
	if err := ValidateCompanyScopeInputBounds(make([]ScopeInput, 1000)); err != nil {
		t.Fatalf("rule count bounded: %v", err)
	}
}

func TestCompanyExplicitAttributionSurvivesScopeRebuild(t *testing.T) {
	d, assets, companies := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	explicitCompany, _ := newCompany(t, companies)
	defer cleanupCompany(d, explicitCompany)
	autoCompany, _ := newCompany(t, companies)
	defer cleanupCompany(d, autoCompany)

	domain := fmt.Sprintf("explicit-%d.invalid", stamp)
	icp := fmt.Sprintf("ICP-%d", stamp)
	network, address := uniqueNetwork(stamp)

	var assetID int64
	if err := d.QueryRow(`INSERT INTO assets(type,domain,root_domain,company_id)
		VALUES ('root_domain',$1,$1,$2) RETURNING id`, domain, explicitCompany).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, assetID)
	appID, err := assets.UpsertApp(UpsertAppReq{Name: fmt.Sprintf("explicit-app-%d", stamp), ICP: icp, CompanyID: &explicitCompany})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, appID)
	autoID, err := assets.UpsertIP(UpsertIPReq{IP: address})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, autoID)

	rules := []ScopeInput{
		{Kind: "domain", Value: domain},
		{Kind: "icp", Value: icp},
		{Kind: "cidr", Value: network},
	}
	if added, _, invalid, errs := companies.AddScopeInputs(autoCompany, rules, "test"); added != len(rules) || invalid != 0 {
		t.Fatalf("seed added=%d invalid=%d errors=%v", added, invalid, errs)
	}
	assert := func(id, want int64, source string) {
		t.Helper()
		got, gotSource := assetCompany(d, id)
		if got == nil || *got != want || gotSource != source {
			t.Fatalf("asset %d company=%v source=%q want %d/%q", id, got, gotSource, want, source)
		}
	}
	assert(assetID, explicitCompany, "explicit")
	assert(appID, explicitCompany, "explicit")
	assert(autoID, autoCompany, "scope")

	if _, invalid, errs := companies.UpdateScopeInputs(autoCompany, []ScopeInput{
		{Kind: "domain", Value: fmt.Sprintf("replacement-%d.invalid", stamp)},
	}, "test"); invalid != 0 || len(errs) != 0 {
		t.Fatalf("replace: invalid=%d errors=%v", invalid, errs)
	}
	assert(assetID, explicitCompany, "explicit")
	assert(appID, explicitCompany, "explicit")
	if got, source := assetCompany(d, autoID); got != nil || source != "scope" {
		t.Fatalf("auto asset not detached: company=%v source=%q", got, source)
	}

	// Deleting the explicitly selected company detaches through the FK, then the
	// transactional rebuild may adopt the assets into a still-valid scope.
	if _, invalid, errs := companies.UpdateScopeInputs(autoCompany, []ScopeInput{
		{Kind: "domain", Value: domain},
		{Kind: "icp", Value: icp},
	}, "test"); invalid != 0 || len(errs) != 0 {
		t.Fatalf("restore: invalid=%d errors=%v", invalid, errs)
	}
	if err := companies.DeleteCompany(explicitCompany); err != nil {
		t.Fatal(err)
	}
	assert(assetID, autoCompany, "scope")
	assert(appID, autoCompany, "scope")
}

func TestCompanyICPAttribution(t *testing.T) {
	d, assets, companies := testSetup(t)
	t.Cleanup(func() { d.Close() })

	stamp := uniqueStamp()
	companyID, _ := newCompany(t, companies)
	t.Cleanup(func() { cleanupCompany(d, companyID) })
	icp := fmt.Sprintf("Beijing ICP filing %d", stamp)
	if added, _, invalid, errs := companies.AddScopeInputs(companyID, []ScopeInput{
		{Kind: "icp", Value: icp},
		{Kind: "keyword", Value: "ICP Scope"},
	}, "test"); added != 2 || invalid != 0 {
		t.Fatalf("add added=%d invalid=%d errors=%v", added, invalid, errs)
	}
	rootID, err := assets.UpsertRootDomain(UpsertRootDomainReq{
		Domain: fmt.Sprintf("icp-%d.example", stamp), ICP: NormalizeICP(icp),
	})
	if err != nil {
		t.Fatal(err)
	}
	appID, err := assets.UpsertApp(UpsertAppReq{Name: fmt.Sprintf("ICP keyword app %d", stamp)})
	if err != nil {
		t.Fatal(err)
	}
	icpAppID, err := assets.UpsertApp(UpsertAppReq{Name: fmt.Sprintf("ICP matched app %d", stamp), ICP: " " + strings.ToUpper(icp) + " "})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{rootID, appID, icpAppID} {
		id := id
		t.Cleanup(func() { deleteAsset(d, id) })
	}
	if got, _ := assetCompany(d, rootID); got == nil || *got != companyID {
		t.Fatalf("ICP asset company=%v want %d", got, companyID)
	}
	if got, _ := assetCompany(d, appID); got != nil {
		t.Fatalf("keyword attributed asset: %v", got)
	}
	if got, _ := assetCompany(d, icpAppID); got == nil || *got != companyID {
		t.Fatalf("ICP app company=%v want %d", got, companyID)
	}
}

func TestCompanyScopeAttribution(t *testing.T) {
	d, assets, companies := testSetup(t)
	t.Cleanup(func() { d.Close() })

	stamp := uniqueStamp()
	root := fmt.Sprintf("scopetest%d.example", stamp)
	sub := "api." + root
	network, inside := uniqueNetwork(stamp)
	outside := fmt.Sprintf("198.18.%d.%d", (stamp>>8)&0xff, stamp&0xff)
	outDomain := fmt.Sprintf("other%d.example", stamp)
	companyID, _ := newCompany(t, companies)
	t.Cleanup(func() { cleanupCompany(d, companyID) })
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE domain IN ($1,$2,$3) OR ip IN ($4,$5)`, root, sub, outDomain, inside, outside)
	})

	preID, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: sub})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := assetCompany(d, preID); got != nil {
		t.Fatalf("asset attributed before scope: %v", got)
	}
	if added, _, invalid, errs := companies.AddScope(companyID, []string{root, network}, "test"); added != 2 || invalid != 0 || len(errs) != 0 {
		t.Fatalf("scope added=%d invalid=%d errors=%v", added, invalid, errs)
	}

	assertCompany := func(id int64, want *int64, label string) {
		t.Helper()
		got, _ := assetCompany(d, id)
		if want == nil {
			if got != nil {
				t.Fatalf("%s company=%d want none", label, *got)
			}
			return
		}
		if got == nil || *got != *want {
			t.Fatalf("%s company=%v want %d", label, got, *want)
		}
	}
	assertCompany(preID, &companyID, "backfilled subdomain")
	insideID, err := assets.UpsertIP(UpsertIPReq{IP: inside})
	if err != nil {
		t.Fatal(err)
	}
	assertCompany(insideID, &companyID, "in-CIDR ip")
	subID, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: "www." + root})
	if err != nil {
		t.Fatal(err)
	}
	assertCompany(subID, &companyID, "new subdomain")
	outID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: outDomain})
	if err != nil {
		t.Fatal(err)
	}
	assertCompany(outID, nil, "out-of-scope domain")
	outIPID, err := assets.UpsertIP(UpsertIPReq{IP: outside})
	if err != nil {
		t.Fatal(err)
	}
	assertCompany(outIPID, nil, "out-of-CIDR ip")
}

func TestCompanyDeleteByHostCascadesSubdomains(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	root := fmt.Sprintf("cascade-%d.example", stamp)
	sub := "api." + root
	if _, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: sub}); err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE domain IN ($1,$2)`, root, sub)

	counts, err := assets.DeleteByHost(root)
	if err != nil {
		t.Fatal(err)
	}
	if counts["root_domain"] != 1 || counts["subdomain"] != 1 {
		t.Fatalf("counts=%v", counts)
	}
	remaining, err := assets.GetByIDs([]int64{})
	if err != nil || remaining != nil {
		t.Fatalf("remaining=%v err=%v", remaining, err)
	}
	if deleted, err := assets.DeleteByIDs(nil); err != nil || deleted != 0 {
		t.Fatalf("empty delete=%d err=%v", deleted, err)
	}
	if _, err := assets.DeleteByHost("  "); err == nil {
		t.Fatal("empty host accepted")
	}
}

func TestCompanyScopeMembershipQuery(t *testing.T) {
	d, assets, _ := testSetup(t)
	defer d.Close()

	task, err := d.CreateTask("scope membership", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	source, err := d.CreateTask("scope source", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID); _ = d.DeleteTask(source.ID) })
	if _, err := d.Exec(`INSERT INTO task_relations(task_id, source_task_id) VALUES ($1,$2)`, task.ID, source.ID); err != nil {
		t.Fatal(err)
	}
	stamp := uniqueStamp()
	root := fmt.Sprintf("sc%d.invalid", stamp)
	sourceRoot := fmt.Sprintf("src%d.invalid", stamp)
	outRoot := fmt.Sprintf("out%d.invalid", stamp)
	marker := fmt.Sprintf("mk%d", stamp)
	foreignTask := stamp + 777
	for _, rule := range []TaskScope{
		{TaskID: task.ID, Kind: "root_domain", Domain: root},
		{TaskID: source.ID, Kind: "root_domain", Domain: sourceRoot},
		{TaskID: task.ID, Kind: "ip", Net: "198.51.100.0/24"},
	} {
		if err := assets.upsertTaskScope(rule); err != nil {
			t.Fatal(err)
		}
	}
	type row struct{ typ, domain, rootDomain, url, method, ip string }
	rows := []row{
		{"subdomain", "api." + root, root, "", "", ""},
		{"service", "www." + root, root, "https://www." + root + "/", "", ""},
		{"subdomain", "dev." + sourceRoot, sourceRoot, "", "", ""},
		{"endpoint", "198.51.100.9", "198.51.100.9", "http://198.51.100.9:8080/" + marker, "GET", ""},
		{"subdomain", "x." + outRoot, outRoot, "", "", ""},
	}
	var insideIDs, outsideIDs []int64
	for _, r := range rows {
		var id int64
		if err := d.QueryRow(`INSERT INTO assets(type,domain,root_domain,url,method,ip,page_title,task_ids)
			VALUES ($1,NULLIF($2,''),NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7,ARRAY[$8]::bigint[]) RETURNING id`,
			r.typ, r.domain, r.rootDomain, r.url, r.method, r.ip, marker, foreignTask).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if r.rootDomain == outRoot {
			outsideIDs = append(outsideIDs, id)
		} else {
			insideIDs = append(insideIDs, id)
		}
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE id=ANY($1::bigint[]) OR id=ANY($2::bigint[])`, insideIDs, outsideIDs)
	})

	got, err := assets.QueryDSLInScope(marker, "", task.ID, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := map[int64]bool{}
	for _, asset := range got {
		gotIDs[asset.ID] = true
	}
	for _, id := range insideIDs {
		if !gotIDs[id] {
			t.Fatalf("in-scope asset %d missing", id)
		}
	}
	for _, id := range outsideIDs {
		if gotIDs[id] {
			t.Fatalf("out-of-scope asset %d leaked", id)
		}
	}
	byID, err := assets.GetByIDsInScope(task.ID, []int64{insideIDs[0], outsideIDs[0]})
	if err != nil || len(byID) != 1 || byID[0].ID != insideIDs[0] {
		t.Fatalf("scoped ids=%+v err=%v", byID, err)
	}
	global, err := assets.QueryDSLInScope(marker, "", 0, 50, 0)
	if err != nil || !slices.ContainsFunc(global, func(asset *Asset) bool { return asset.ID == outsideIDs[0] }) {
		t.Fatalf("global fallback missing out-of-scope row, err=%v", err)
	}
}
