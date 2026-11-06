// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import "testing"

func TestAssetInterceptRuleValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule assetInterceptRuleReq
	}{
		{"empty-pattern", assetInterceptRuleReq{Kind: "exact_ip", Pattern: " \t "}},
		{"bad-ip", assetInterceptRuleReq{Kind: "exact_ip", Pattern: "999.1.2.3"}},
		{"bad-cidr", assetInterceptRuleReq{Kind: "cidr", Pattern: "10.0.0.0/33"}},
		{"bad-kind", assetInterceptRuleReq{Kind: "regex", Pattern: "^example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := tc.rule
			err := validateAssetInterceptRuleReq(&rule)
			if err == nil {
				t.Fatal("validator accepted an invalid rule")
			}
		})
	}

	valid := assetInterceptRuleReq{Kind: "fuzzy_domain", Pattern: "  example.com  "}
	if err := validateAssetInterceptRuleReq(&valid); err != nil {
		t.Fatalf("free-form rule rejected: %v", err)
	}
	if valid.Pattern != "example.com" {
		t.Fatalf("pattern not trimmed: %q", valid.Pattern)
	}
}

func TestTaskInterceptActionValidation(t *testing.T) {
	bad := taskInterceptRuleReq{Action: "drop", Kind: "exact_domain", Pattern: "example.com"}
	err := validateTaskInterceptRuleReq(&bad)
	if err == nil {
		t.Fatal("unknown action accepted")
	}

	blank := taskInterceptRuleReq{Kind: "exact_domain", Pattern: "example.com"}
	if err := validateTaskInterceptRuleReq(&blank); err != nil {
		t.Fatalf("blank action should default: %v", err)
	}
	if blank.Action != "block" {
		t.Fatalf("action=%q, want block", blank.Action)
	}

	allow := taskInterceptRuleReq{Action: "allow", Kind: "exact_ip", Pattern: "198.51.100.4"}
	if err := validateTaskInterceptRuleReq(&allow); err != nil {
		t.Fatalf("valid allow rule rejected: %v", err)
	}
}

func TestBuildTaskInterceptRules(t *testing.T) {
	if rules, err := buildTaskInterceptRules(nil); err != nil || rules != nil {
		t.Fatalf("empty input: rules=%v err=%v", rules, err)
	}
	rules, err := buildTaskInterceptRules([]taskInterceptRuleReq{
		{Enabled: true, Action: "allow", Kind: "exact_domain", Pattern: " api.example.com ", Note: "api"},
		{Kind: "cidr", Pattern: "203.0.113.0/24"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("rules=%d, want 2", len(rules))
	}
	if rules[0].Action != "allow" || rules[0].Pattern != "api.example.com" {
		t.Fatalf("first rule not normalized: %+v", rules[0])
	}
	if rules[1].Action != "block" {
		t.Fatalf("default action missing: %+v", rules[1])
	}
	if _, err := buildTaskInterceptRules([]taskInterceptRuleReq{{Kind: "cidr", Pattern: "nope"}}); err == nil {
		t.Fatal("invalid entry accepted")
	}
}
