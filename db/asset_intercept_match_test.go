// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "testing"

func testRule(kind, pattern string, enabled bool) AssetInterceptRule {
	return AssetInterceptRule{Kind: kind, Pattern: pattern, Enabled: enabled}
}

func TestMatchAssetInterceptRules(t *testing.T) {
	cases := []struct {
		name    string
		rules   []AssetInterceptRule
		domains []string
		ips     []string
		urls    []string
		hit     bool
		value   string
	}{
		{"fuzzy government domain", []AssetInterceptRule{testRule("fuzzy_domain", ".gov.cn", true)},
			[]string{"www.beijing.gov.cn"}, nil, nil, true, "www.beijing.gov.cn"},
		{"fuzzy education domain", []AssetInterceptRule{testRule("fuzzy_domain", ".edu", true)},
			[]string{"mit.edu"}, nil, nil, true, "mit.edu"},
		{"exact domain ignores case", []AssetInterceptRule{testRule("exact_domain", "Example.com", true)},
			[]string{"example.com"}, nil, nil, true, "example.com"},
		{"exact domain leaves subdomain alone", []AssetInterceptRule{testRule("exact_domain", "example.com", true)},
			[]string{"a.example.com"}, nil, nil, false, ""},
		{"exact ip", []AssetInterceptRule{testRule("exact_ip", "203.0.113.5", true)},
			nil, []string{"203.0.113.5"}, nil, true, "203.0.113.5"},
		{"fuzzy ip prefix", []AssetInterceptRule{testRule("fuzzy_ip", "203.0.113.", true)},
			nil, []string{"203.0.113.99"}, nil, true, "203.0.113.99"},
		{"cidr inside", []AssetInterceptRule{testRule("cidr", "192.168.0.0/16", true)},
			nil, []string{"192.168.5.20"}, nil, true, "192.168.5.20"},
		{"cidr outside", []AssetInterceptRule{testRule("cidr", "192.168.0.0/16", true)},
			nil, []string{"10.0.0.1"}, nil, false, ""},
		{"exact url", []AssetInterceptRule{testRule("exact_url", "https://a.gov.cn/login", true)},
			nil, nil, []string{"https://a.gov.cn/login"}, true, "https://a.gov.cn/login"},
		{"fuzzy url path", []AssetInterceptRule{testRule("fuzzy_url", "/admin", true)},
			nil, nil, []string{"https://x.com/admin/panel"}, true, "https://x.com/admin/panel"},
		{"disabled rule", []AssetInterceptRule{testRule("fuzzy_domain", ".gov.cn", false)},
			[]string{"www.gov.cn"}, nil, nil, false, ""},
		{"no rules", nil, []string{"www.gov.cn"}, nil, nil, false, ""},
		{"blank pattern", []AssetInterceptRule{testRule("fuzzy_domain", "  ", true)},
			[]string{"www.gov.cn"}, nil, nil, false, ""},
		{"unknown kind", []AssetInterceptRule{testRule("other", ".gov.cn", true)},
			[]string{"www.gov.cn"}, nil, nil, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, value, hit := MatchAssetInterceptRules(tc.rules, tc.domains, tc.ips, tc.urls)
			if hit != tc.hit {
				t.Fatalf("hit = %v, want %v (rule=%+v)", hit, tc.hit, rule)
			}
			if hit && value != tc.value {
				t.Fatalf("value = %q, want %q", value, tc.value)
			}
		})
	}
}

func TestEvaluateAssetGate(t *testing.T) {
	block := []AssetInterceptRule{testRule("fuzzy_domain", ".gov.cn", true)}
	allow := []AssetInterceptRule{testRule("fuzzy_domain", "example.com", true)}

	if decision := EvaluateAssetGate(block, allow, []string{"www.gov.cn"}, nil, nil); decision.Allowed {
		t.Fatal("block hit must reject")
	}
	decision := EvaluateAssetGate(block, allow, []string{"foo.other.com"}, nil, nil)
	if decision.Allowed || decision.Reason == "" {
		t.Fatalf("allow list without hit must reject with a reason: %+v", decision)
	}
	if decision := EvaluateAssetGate(block, allow, []string{"api.example.com"}, nil, nil); !decision.Allowed {
		t.Fatal("allow hit must pass")
	}
	if decision := EvaluateAssetGate(block, nil, []string{"foo.other.com"}, nil, nil); !decision.Allowed {
		t.Fatal("without an allow list, a block miss must pass")
	}
	if decision := EvaluateAssetGate(nil, []AssetInterceptRule{testRule("fuzzy_domain", "example.com", false)},
		[]string{"foo.other.com"}, nil, nil); !decision.Allowed {
		t.Fatal("a fully disabled allow list is inert")
	}
	if decision := EvaluateAssetGate(block, block, []string{"www.gov.cn"}, nil, nil); decision.Allowed {
		t.Fatal("block must win over allow")
	}
}

func TestAssetInterceptLabelsAndCandidates(t *testing.T) {
	rule := AssetInterceptRule{Kind: "fuzzy_domain", Pattern: " .gov.cn ", Note: "  state sites  "}
	if got := rule.Reason(); got != "Matched asset interception rule [Domain (fuzzy): .gov.cn] (state sites)" {
		t.Fatalf("reason = %q", got)
	}
	if got := AssetInterceptKindLabel("cidr"); got != "CIDR range" {
		t.Fatalf("label = %q", got)
	}
	if got := AssetInterceptKindLabel("made_up"); got != "made_up" {
		t.Fatalf("unknown label = %q", got)
	}

	// A URL-only service still yields its host as a candidate, classified by shape.
	service := &Asset{ID: 7, Type: "service", URL: "https://portal.beijing.gov.cn:8443/app"}
	domains, _, urls := service.interceptCandidates()
	if len(urls) != 1 || urls[0] != service.URL {
		t.Fatalf("urls = %v", urls)
	}
	found := false
	for _, domain := range domains {
		if domain == "portal.beijing.gov.cn" {
			found = true
		}
	}
	if !found {
		t.Fatalf("URL host missing from domains: %v", domains)
	}
	if _, _, hit := MatchAssetInterceptRules([]AssetInterceptRule{testRule("fuzzy_domain", ".gov.cn", true)}, domains, nil, urls); !hit {
		t.Fatal("URL-only service must hit a domain rule")
	}

	byIP := &Asset{ID: 8, Type: "service", URL: "http://10.1.2.3/x"}
	_, ips, _ := byIP.interceptCandidates()
	if _, _, hit := MatchAssetInterceptRules([]AssetInterceptRule{testRule("cidr", "10.0.0.0/8", true)}, nil, ips, nil); !hit {
		t.Fatal("URL IP host must hit a CIDR rule")
	}
	if got := byIP.InterceptLabel(); got != "Asset #8[service] http://10.1.2.3/x" {
		t.Fatalf("label = %q", got)
	}
	hit := AssetInterceptHit{Asset: byIP, Reason: "because"}
	if got := hit.Describe(); got != "Asset #8[service] http://10.1.2.3/x → because" {
		t.Fatalf("describe = %q", got)
	}
}
