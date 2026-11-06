// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCompanyScopeMutationLockBlocksAssetUpsert(t *testing.T) {
	d, assets, companies := testSetup(t)
	defer d.Close()

	stamp := uniqueStamp()
	domain := fmt.Sprintf("scope-lock-%d.example", stamp)
	oldCompany, _ := newCompany(t, companies)
	newCompanyID, _ := newCompany(t, companies)
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE domain=$1`, domain)
		_, _ = d.Exec(`DELETE FROM companies WHERE id IN ($1,$2)`, oldCompany, newCompanyID)
	})
	if added, _, invalid, errs := companies.AddScopeInputs(oldCompany, []ScopeInput{
		{Kind: "domain", Value: domain},
	}, "test"); added != 1 || invalid != 0 {
		t.Fatalf("seed added=%d invalid=%d errors=%v", added, invalid, errs)
	}

	// Hold the lock while swapping the rule to another company.
	mutation, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer mutation.Rollback() //nolint:errcheck
	if err := lockCompanyScopeMutation(mutation); err != nil {
		t.Fatal(err)
	}
	if _, err := mutation.Exec(`DELETE FROM company_scope WHERE company_id=$1 AND kind='domain' AND domain=$2`, oldCompany, domain); err != nil {
		t.Fatal(err)
	}
	if _, err := insertScopeRuleTx(mutation, newCompanyID, ParsedScope{
		Kind: "domain", Domain: domain, Raw: domain,
	}, "test"); err != nil {
		t.Fatal(err)
	}

	type result struct {
		id  int64
		err error
	}
	started := make(chan struct{})
	results := make(chan result, 1)
	go func() {
		close(started)
		id, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: domain})
		results <- result{id, err}
	}()
	<-started
	select {
	case got := <-results:
		t.Fatalf("upsert escaped the lock: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	if err := mutation.Commit(); err != nil {
		t.Fatal(err)
	}
	var got result
	select {
	case got = <-results:
	case <-time.After(3 * time.Second):
		t.Fatal("upsert did not resume after commit")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	companyID, _ := assetCompany(d, got.id)
	if companyID == nil || *companyID != newCompanyID {
		t.Fatalf("asset kept stale company: %v want %d", companyID, newCompanyID)
	}
}

func TestCompanyScopeLimitsAndCheckedErrors(t *testing.T) {
	boundary := strings.Repeat("é", MaxCompanyScopeRawRunes)
	if err := ValidateCompanyScopeInputBounds([]ScopeInput{{Kind: "keyword", Value: boundary}}); err != nil {
		t.Fatalf("boundary rejected: %v", err)
	}
	var validationErr *CompanyScopeValidationError
	if err := ValidateCompanyScopeInputBounds([]ScopeInput{{Kind: "keyword", Value: boundary + "é"}}); !errors.As(err, &validationErr) {
		t.Fatalf("oversized error=%v", err)
	}

	d, _, companies := testSetup(t)
	defer d.Close()
	companyID, _ := newCompany(t, companies)
	defer cleanupCompany(d, companyID)

	const bulk = 300
	rules := make([]ScopeInput, bulk)
	for i := range rules {
		rules[i] = ScopeInput{Kind: "keyword", Value: fmt.Sprintf("limit-%d-%d", uniqueStamp(), i)}
	}
	if added, _, _, _, err := companies.AddScopeInputsChecked(companyID, rules, "test"); err != nil || added != bulk {
		t.Fatalf("bulk added=%d err=%v", added, err)
	}
	if added, _, _, _, err := companies.AddScopeInputsChecked(companyID, []ScopeInput{{Kind: "keyword", Value: "extra-limit"}}, "test"); err != nil || added != 1 {
		t.Fatalf("append added=%d err=%v", added, err)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM company_scope WHERE company_id=$1`, companyID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != bulk+1 {
		t.Fatalf("scope count=%d want %d", count, bulk+1)
	}

	missing := companyID + 1_000_000_000
	if _, _, _, _, err := companies.AddScopeInputsChecked(missing, nil, "test"); !errors.Is(err, ErrCompanyNotFound) {
		t.Fatalf("missing add error=%v", err)
	}
	if _, _, _, err := companies.UpdateScopeInputsChecked(missing, nil, "test"); !errors.Is(err, ErrCompanyNotFound) {
		t.Fatalf("missing update error=%v", err)
	}
	if _, err := companies.DeleteCompanyWithAssets(missing, true); !errors.Is(err, ErrCompanyNotFound) {
		t.Fatalf("missing delete error=%v", err)
	}
}

func TestCompanyScopeCheckedSeparatesSystemError(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	companies := d.Companies()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, _, validationErrors, err := companies.AddScopeInputsChecked(1, nil, "test")
	if err == nil {
		t.Fatal("closed database returned no error")
	}
	if len(validationErrors) != 0 {
		t.Fatalf("system error leaked into validation: %v", validationErrors)
	}
	var validationErr *CompanyScopeValidationError
	if errors.As(err, &validationErr) || errors.Is(err, ErrCompanyNotFound) {
		t.Fatalf("system error misclassified: %v", err)
	}
}
