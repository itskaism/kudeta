// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"testing"
)

func TestStripHostPort(t *testing.T) {
	cases := []struct{ in, want string }{
		{"10.0.188.136:3000", "10.0.188.136"},
		{"10.0.188.136", "10.0.188.136"},
		{"[2001:db8::1]:8080", "2001:db8::1"},
		{"2001:db8::1", "2001:db8::1"},
		{" 1.2.3.4:80 ", "1.2.3.4"},
		{"example.com:443", "example.com"},
		{"api.example.com:8080", "api.example.com"},
		{"example.com", "example.com"},
	}
	for _, tc := range cases {
		if got := stripHostPort(tc.in); got != tc.want {
			t.Errorf("stripHostPort(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestIPToHostCIDR(t *testing.T) {
	if got := ipToHostCIDR("10.1.2.3"); got != "10.1.2.3/32" {
		t.Fatalf("ipv4 = %q", got)
	}
	if got := ipToHostCIDR("2001:db8::1"); got != "2001:db8::1/128" {
		t.Fatalf("ipv6 = %q", got)
	}
	if got := ipToHostCIDR("nope"); got != "" {
		t.Fatalf("invalid = %q", got)
	}
}

func TestAddAgentScopeNormalizesAndDeletes(t *testing.T) {
	d := openTest(t)
	task, err := d.CreateTask("scope editing", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	store := d.Assets()

	root, err := store.AddAgentScope(task.ID, "root_domain", "Example.COM:8443", "root", "")
	if err != nil {
		t.Fatal(err)
	}
	if root.Domain != "example.com" || root.Source != "agent" || root.Kind != "root_domain" {
		t.Fatalf("root scope = %+v", root)
	}
	ip, err := store.AddAgentScope(task.ID, "ip", "10.0.188.136:3000", "host", "manual")
	if err != nil {
		t.Fatal(err)
	}
	if ip.Kind != "ip" || ip.Net != "10.0.188.136/32" || ip.Source != "manual" {
		t.Fatalf("ip scope = %+v", ip)
	}
	if _, err := store.AddAgentScope(task.ID, "cidr", "10.0.0.0/8", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAgentScope(task.ID, "bogus", "x", "", ""); err == nil {
		t.Fatal("unsupported kind accepted")
	}
	if _, err := store.AddAgentScope(0, "ip", "10.0.0.1", "", ""); err == nil {
		t.Fatal("missing task accepted")
	}

	scopes, err := store.ListTaskScope(task.ID)
	if err != nil || len(scopes) != 3 {
		t.Fatalf("scopes = %+v, %v", scopes, err)
	}
	deleted, err := store.DeleteTaskScope(task.ID, scopes[0].ID)
	if err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	if deleted, err := store.DeleteTaskScope(task.ID+1, scopes[1].ID); err != nil || deleted {
		t.Fatal("delete leaked across tasks")
	}
	if scopes, err := store.ListTaskScope(task.ID); err != nil || len(scopes) != 2 {
		t.Fatalf("remaining scopes = %+v, %v", scopes, err)
	}

	if !store.CoverageEnabled(task.ID) {
		t.Fatal("fresh task should default coverage on")
	}
}

func TestAddAutoScopeFollowsAssetType(t *testing.T) {
	d := openTest(t)
	task, err := d.CreateTask("auto scope", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	store := d.Assets()

	if err := store.AddAutoScope(task.ID, "root_domain", "Auto.Example.COM:443", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.AddAutoScope(task.ID, "service", "", "https://api.auto.example.com:8443/x", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.AddAutoScope(task.ID, "ip", "", "", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if err := store.AddAutoScope(0, "ip", "", "", "192.0.2.11"); err != nil {
		t.Fatal(err)
	}
	scopes, err := store.ListTaskScope(task.ID)
	if err != nil || len(scopes) != 3 {
		t.Fatalf("scopes = %+v, %v", scopes, err)
	}
	if scopes[0].Kind != "root_domain" || scopes[0].Domain != "auto.example.com:443" {
		t.Fatalf("root scope = %+v", scopes[0])
	}
	if scopes[1].Kind != "subdomain" || scopes[1].Domain != "api.auto.example.com" {
		t.Fatalf("service scope = %+v", scopes[1])
	}
	if scopes[2].Kind != "ip" || scopes[2].Net != "192.0.2.10/32" {
		t.Fatalf("ip scope = %+v", scopes[2])
	}
}
