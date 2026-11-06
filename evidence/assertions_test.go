// SPDX-License-Identifier: AGPL-3.0-or-later
package evidence

import (
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestCheckAssertionsBoundary(t *testing.T) {
	head := "HTTP 500\nX-Backend: db-1\nContent-Type: text/plain\n"
	body := []byte("SQL syntax error near 'x'")
	pass := []db.RetestAssertions{
		{Status: []int{500}},
		{StatusNot: []int{200}},
		{BodyContains: []string{"SYNTAX ERROR"}},
		{BodyNotContains: []string{"healthy"}},
		{HeaderContains: []db.HeaderAssertion{{Name: "x-backend", Value: "db-"}}},
		{HeaderContains: []db.HeaderAssertion{{Name: "Content-Type"}}},
		{HeaderNotContains: []db.HeaderAssertion{{Name: "X-Missing"}}},
	}
	for i, a := range pass {
		if err := checkAssertions(a, 500, head, body); err != nil {
			t.Fatalf("case %d rejected: %v", i, err)
		}
	}
	fail := []db.RetestAssertions{
		{Status: []int{200}},
		{StatusNot: []int{500}},
		{BodyContains: []string{"healthy"}},
		{BodyNotContains: []string{"error"}},
		{HeaderContains: []db.HeaderAssertion{{Name: "X-Backend", Value: "cache"}}},
		{HeaderNotContains: []db.HeaderAssertion{{Name: "x-backend", Value: "db"}}},
	}
	for i, a := range fail {
		if err := checkAssertions(a, 500, head, body); err == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
}

func TestAssertionsValidate(t *testing.T) {
	if err := (db.RetestAssertions{}).Validate(); err == nil {
		t.Fatal("empty accepted")
	}
	if err := (db.RetestAssertions{Status: []int{99}}).Validate(); err == nil {
		t.Fatal("bad status accepted")
	}
	negative := db.RetestAssertions{StatusNot: []int{500}}
	if !negative.HasNegative() || (db.RetestAssertions{Status: []int{500}}).HasNegative() {
		t.Fatal("negative detection wrong")
	}
}
