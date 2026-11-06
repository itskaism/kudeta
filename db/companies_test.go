// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// cleanupCompany removes a company's rules and row.
func cleanupCompany(d *DB, id int64) {
	d.Exec(`DELETE FROM company_scope WHERE company_id = $1`, id)
	d.Exec(`DELETE FROM companies WHERE id = $1`, id)
}

func newCompany(t *testing.T, companies *CompanyStore) (int64, string) {
	t.Helper()
	name := fmt.Sprintf("Test Company %d", uniqueStamp())
	id, created, err := companies.UpsertCompany(name, "")
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatalf("company %q already existed", name)
	}
	return id, name
}

func TestCompanyUpsertAndGet(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, name := newCompany(t, companies)
	defer cleanupCompany(d, id)

	again, created, err := companies.UpsertCompany("  "+strings.ToUpper(name)+"  ", "")
	if err != nil {
		t.Fatal(err)
	}
	if again != id || created {
		t.Fatalf("dedup id=%d created=%v", again, created)
	}
	company, err := companies.GetCompany(id)
	if err != nil || company == nil || company.NKey != strings.ToLower(name) {
		t.Fatalf("GetCompany=%+v err=%v", company, err)
	}
	byName, err := companies.GetCompanyByName(strings.ToLower(name))
	if err != nil || byName == nil || byName.ID != id {
		t.Fatalf("GetCompanyByName=%+v err=%v", byName, err)
	}
	if missing, err := companies.GetCompany(-1); err != nil || missing != nil {
		t.Fatalf("missing company=%+v err=%v", missing, err)
	}
}

func TestCompanyUpsertKeepsExistingLogo(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, name := newCompany(t, companies)
	defer cleanupCompany(d, id)
	if _, _, err := companies.UpsertCompany(name, "https://logo.example/a.png"); err != nil {
		t.Fatal(err)
	}
	company, err := companies.GetCompany(id)
	if err != nil || company == nil || company.Logo == nil || *company.Logo != "https://logo.example/a.png" {
		t.Fatalf("logo=%v err=%v", company, err)
	}
	if _, _, err := companies.UpsertCompany(name, ""); err != nil {
		t.Fatal(err)
	}
	company, err = companies.GetCompany(id)
	if err != nil || company.Logo == nil || *company.Logo != "https://logo.example/a.png" {
		t.Fatalf("logo overwritten: %v err=%v", company, err)
	}
}

func TestCompanyCreateWithScopeRejectsDuplicateName(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	name := fmt.Sprintf("Strict Company %d", stamp)
	id, added, _, _, validationErrors, err := companies.CreateCompanyWithScope(name, "", []ScopeInput{
		{Kind: "domain", Value: fmt.Sprintf("strict-%d.example", stamp)},
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupCompany(d, id)
	if added != 1 || len(validationErrors) != 0 {
		t.Fatalf("scope added=%d errors=%v", added, validationErrors)
	}

	_, _, _, _, _, err = companies.CreateCompanyWithScope(
		"  "+strings.ToUpper(strings.ReplaceAll(name, " ", "   "))+"  ", "",
		[]ScopeInput{{Kind: "domain", Value: fmt.Sprintf("replacement-%d.example", stamp)}}, "test",
	)
	if !errors.Is(err, ErrCompanyNameConflict) {
		t.Fatalf("duplicate error=%v", err)
	}
	scope, err := companies.GetScope(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope) != 1 || scope[0].Domain != fmt.Sprintf("strict-%d.example", stamp) {
		t.Fatalf("duplicate changed scope: %+v", scope)
	}
}

func TestCompanyCreateWithScopeRollsBackOnScopeFailure(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	name := fmt.Sprintf("Atomic Create %d", uniqueStamp())
	_, _, _, _, _, err := companies.CreateCompanyWithScope(name, "", []ScopeInput{
		{Kind: "keyword", Value: "invalid\x00postgres-text"},
	}, "test")
	if err == nil {
		t.Fatal("scope write did not fail")
	}
	company, err := companies.GetCompanyByName(name)
	if err != nil {
		t.Fatal(err)
	}
	if company != nil {
		defer cleanupCompany(d, company.ID)
		t.Fatalf("company survived failed transaction: %+v", company)
	}
}

func TestCompanyCreateWithScopeKeepsValidRules(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	id, added, skipped, invalid, validationErrors, err := companies.CreateCompanyWithScope(
		fmt.Sprintf("Partial Company %d", stamp), "",
		[]ScopeInput{
			{Kind: "domain", Value: fmt.Sprintf("partial-%d.example", stamp)},
			{Kind: "domain", Value: "com"},
			{Kind: "domain", Value: fmt.Sprintf("partial-%d.example", stamp)},
		}, "test",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupCompany(d, id)
	if added != 1 || skipped != 1 || invalid != 1 || len(validationErrors) != 1 {
		t.Fatalf("added=%d skipped=%d invalid=%d errors=%v", added, skipped, invalid, validationErrors)
	}
}

func TestCompanyAddScopeDeduplicates(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	defer cleanupCompany(d, id)
	lines := []string{fmt.Sprintf("scope-%d.example", uniqueStamp()), "192.0.2.0/24", "192.0.2.9"}
	added, skipped, invalid, errs := companies.AddScope(id, lines, "test")
	if added != 3 || skipped != 0 || invalid != 0 {
		t.Fatalf("added=%d skipped=%d invalid=%d errors=%v", added, skipped, invalid, errs)
	}
	again, duplicates, invalidAgain, _ := companies.AddScope(id, lines, "test")
	if again != 0 || duplicates != 3 || invalidAgain != 0 {
		t.Fatalf("second add=%d skipped=%d invalid=%d", again, duplicates, invalidAgain)
	}
}

func TestCompanyAddScopeReportsInvalidRules(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	defer cleanupCompany(d, id)
	added, _, invalid, errs := companies.AddScopeInputs(id, []ScopeInput{
		{Kind: "domain", Value: "com"},
		{Kind: "cidr", Value: "1.2.3.4/8"},
	}, "test")
	if added != 0 || invalid != 2 || len(errs) != 2 {
		t.Fatalf("added=%d invalid=%d errors=%v", added, invalid, errs)
	}
}

func TestCompanyResolvePrecedence(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	domainCompany, _ := newCompany(t, companies)
	defer cleanupCompany(d, domainCompany)
	networkCompany, _ := newCompany(t, companies)
	defer cleanupCompany(d, networkCompany)
	icpCompany, _ := newCompany(t, companies)
	defer cleanupCompany(d, icpCompany)

	stamp := uniqueStamp()
	network, address := uniqueNetwork(stamp)
	domain := fmt.Sprintf("resolve-%d.example", stamp)
	icp := fmt.Sprintf("ICP-RESOLVE-%d", stamp)
	for companyID, rule := range map[int64]ScopeInput{
		domainCompany:  {Kind: "domain", Value: domain},
		networkCompany: {Kind: "cidr", Value: network},
		icpCompany:     {Kind: "icp", Value: icp},
	} {
		if _, _, invalid, errs := companies.AddScopeInputs(companyID, []ScopeInput{rule}, "test"); invalid != 0 {
			t.Fatalf("seed company %d: %v", companyID, errs)
		}
	}

	if got, err := companies.ResolveCompany(domain, address); err != nil || got == nil || *got != domainCompany {
		t.Fatalf("domain precedence: %v err=%v", got, err)
	}
	if got, err := companies.ResolveCompany("", address); err != nil || got == nil || *got != networkCompany {
		t.Fatalf("network: %v err=%v", got, err)
	}
	if got, err := companies.ResolveCompanyWithICP("", "", " "+strings.ToUpper(icp)+" "); err != nil || got == nil || *got != icpCompany {
		t.Fatalf("icp: %v err=%v", got, err)
	}
	if got, err := companies.ResolveCompany("outside.example", "203.0.113.1"); err != nil || got != nil {
		t.Fatalf("no match: %v err=%v", got, err)
	}
}

func TestCompanyUpdateScopeReplaces(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	defer cleanupCompany(d, id)
	if _, _, invalid, errs := companies.AddScope(id, []string{"old-domain.example"}, "initial"); invalid != 0 {
		t.Fatalf("seed: %v", errs)
	}
	added, invalid, errs := companies.UpdateScope(id, []string{"new-domain.example"}, "replacement")
	if added != 1 || invalid != 0 || len(errs) != 0 {
		t.Fatalf("update added=%d invalid=%d errors=%v", added, invalid, errs)
	}
	scope, err := companies.GetScope(id)
	if err != nil || len(scope) != 1 || scope[0].Domain != "new-domain.example" {
		t.Fatalf("scope=%+v err=%v", scope, err)
	}

	added, invalid, validationErrors, err := companies.UpdateScopeInputsChecked(id, []ScopeInput{
		{Kind: "domain", Value: "co.uk"},
	}, "invalid")
	var validationErr *CompanyScopeValidationError
	if added != 0 || invalid != 1 || len(validationErrors) != 1 || !errors.As(err, &validationErr) {
		t.Fatalf("invalid update added=%d invalid=%d validation=%v err=%v", added, invalid, validationErrors, err)
	}
	scope, err = companies.GetScope(id)
	if err != nil || len(scope) != 1 || scope[0].Domain != "new-domain.example" {
		t.Fatalf("invalid update changed scope: %+v err=%v", scope, err)
	}
}

func TestCompanyUpdateScopeRollsBackOnInsertFailure(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	defer cleanupCompany(d, id)
	oldDomain := fmt.Sprintf("old-%d.example", uniqueStamp())
	if added, _, invalid, errs := companies.AddScopeInputs(id, []ScopeInput{{Kind: "domain", Value: oldDomain}}, "initial"); added != 1 || invalid != 0 {
		t.Fatalf("seed added=%d invalid=%d errors=%v", added, invalid, errs)
	}
	added, invalid, errs := companies.UpdateScopeInputs(id, []ScopeInput{
		{Kind: "keyword", Value: "invalid\x00postgres-text"},
	}, "replacement")
	if added != 0 || invalid != 0 || len(errs) == 0 {
		t.Fatalf("failed update added=%d invalid=%d errors=%v", added, invalid, errs)
	}
	scope, err := companies.GetScope(id)
	if err != nil || len(scope) != 1 || scope[0].Domain != oldDomain {
		t.Fatalf("failed update changed scope: %+v err=%v", scope, err)
	}
}

func TestCompanyDelete(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	if _, _, invalid, errs := companies.AddScope(id, []string{fmt.Sprintf("delete-%d.example", uniqueStamp())}, "test"); invalid != 0 {
		t.Fatalf("seed: %v", errs)
	}
	if err := companies.DeleteCompany(id); err != nil {
		t.Fatal(err)
	}
	company, err := companies.GetCompany(id)
	if err != nil || company != nil {
		t.Fatalf("company survived: %+v err=%v", company, err)
	}
	if scope, _ := companies.GetScope(id); len(scope) != 0 {
		t.Fatalf("scope survived: %+v", scope)
	}
	if err := companies.DeleteCompany(id); !errors.Is(err, ErrCompanyNotFound) {
		t.Fatalf("second delete error=%v", err)
	}
}

func TestCompanyDeleteWithAssets(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	defer cleanupCompany(d, id)
	domain := fmt.Sprintf("delete-assets-%d.example", uniqueStamp())
	var assetID int64
	if err := d.QueryRow(`
INSERT INTO assets(type, domain, root_domain, company_id, company_source)
VALUES ('root_domain', $1, $1, $2, 'explicit') RETURNING id`, domain, id).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	deleted, err := companies.DeleteCompanyWithAssets(id, true)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("assets deleted=%d want 1", deleted)
	}
	var remaining int
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE id=$1`, assetID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatal("asset survived company deletion")
	}
}

func TestCompanyRecomputeAttribution(t *testing.T) {
	d, assets, companies := testSetup(t)
	defer d.Close()

	id, _ := newCompany(t, companies)
	defer cleanupCompany(d, id)
	domain := fmt.Sprintf("attr-%d.example", uniqueStamp())
	assetID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	defer deleteAsset(d, assetID)
	if companyID, _ := assetCompany(d, assetID); companyID != nil {
		t.Fatalf("attributed before scope: %v", companyID)
	}
	if _, _, invalid, errs := companies.AddScope(id, []string{domain}, "test"); invalid != 0 {
		t.Fatalf("scope: %v", errs)
	}
	if err := companies.RecomputeAttribution(); err != nil {
		t.Fatal(err)
	}
	companyID, source := assetCompany(d, assetID)
	if companyID == nil || *companyID != id || source != "scope" {
		t.Fatalf("company=%v source=%q", companyID, source)
	}
}

func TestCompanyList(t *testing.T) {
	d, _, companies := testSetup(t)
	defer d.Close()

	id, name := newCompany(t, companies)
	defer cleanupCompany(d, id)
	if scope, err := companies.GetScope(id); err != nil || len(scope) != 0 {
		t.Fatalf("new company scope=%v err=%v", scope, err)
	}
	list, err := companies.ListCompanies()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, company := range list {
		if company.ID == id {
			found = true
			if company.Name != name {
				t.Fatalf("name=%q", company.Name)
			}
		}
	}
	if !found {
		t.Fatal("company missing from list")
	}
}

func TestCompanyResolveAndRecomputeTieBreak(t *testing.T) {
	d, assets, companies := testSetup(t)
	defer d.Close()

	first, _, err := companies.UpsertCompany(fmt.Sprintf("Tie First %d", uniqueStamp()), "")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := companies.UpsertCompany(fmt.Sprintf("Tie Second %d", uniqueStamp()), "")
	if err != nil {
		t.Fatal(err)
	}
	want := min(first, second)
	stamp := uniqueStamp()
	domain := fmt.Sprintf("tie-%d.example", stamp)
	network, address := uniqueNetwork(stamp)
	icp := fmt.Sprintf("ICP-TIE-%d", stamp)
	appName := fmt.Sprintf("Tie App %d", stamp)
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE domain=$1 OR ip=$2 OR app_name=$3`, domain, address, appName)
		_, _ = d.Exec(`DELETE FROM companies WHERE id IN ($1,$2)`, first, second)
	})
	rules := []ScopeInput{
		{Kind: "domain", Value: domain},
		{Kind: "cidr", Value: network},
		{Kind: "icp", Value: icp},
	}
	for _, companyID := range []int64{second, first} {
		if added, _, invalid, errs := companies.AddScopeInputs(companyID, rules, "test"); added != len(rules) || invalid != 0 {
			t.Fatalf("seed %d added=%d invalid=%d errors=%v", companyID, added, invalid, errs)
		}
	}
	for label, got := range map[string]*int64{
		"domain":  mustResolve(t, companies, domain, ""),
		"network": mustResolve(t, companies, "", address),
		"icp":     mustResolveICP(t, companies, icp),
	} {
		if got == nil || *got != want {
			t.Fatalf("%s=%v want %d", label, got, want)
		}
	}

	rootID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: domain})
	if err != nil {
		t.Fatal(err)
	}
	ipID, err := assets.UpsertIP(UpsertIPReq{IP: address})
	if err != nil {
		t.Fatal(err)
	}
	appID, err := assets.UpsertApp(UpsertAppReq{Name: appName, ICP: icp})
	if err != nil {
		t.Fatal(err)
	}
	assert := func(stage string) {
		t.Helper()
		for _, id := range []int64{rootID, ipID, appID} {
			if got, _ := assetCompany(d, id); got == nil || *got != want {
				t.Fatalf("%s asset %d company=%v want %d", stage, id, got, want)
			}
		}
	}
	assert("live")
	if err := companies.RecomputeAttribution(); err != nil {
		t.Fatal(err)
	}
	assert("recomputed")
}

func assetCompany(d *DB, id int64) (*int64, string) {
	var companyID *int64
	var source string
	_ = d.QueryRow(`SELECT company_id, company_source FROM assets WHERE id=$1`, id).Scan(&companyID, &source)
	return companyID, source
}

func mustResolve(t *testing.T, companies *CompanyStore, domain, ip string) *int64 {
	t.Helper()
	got, err := companies.ResolveCompany(domain, ip)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustResolveICP(t *testing.T, companies *CompanyStore, icp string) *int64 {
	t.Helper()
	got, err := companies.ResolveCompanyWithICP("", "", icp)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
