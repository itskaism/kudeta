// SPDX-License-Identifier: AGPL-3.0-or-later
package scope

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustCompile(t *testing.T, text string) *Policy {
	t.Helper()
	p, err := Compile(text)
	if err != nil {
		t.Fatalf("Compile(%q): %v", text, err)
	}
	return p
}

func TestCheck_DenyBeatsWildcardAllow(t *testing.T) {
	p := mustCompile(t, "allow *.acme.com\ndeny admin.acme.com\n")
	if v, _ := p.Check("api.acme.com", 443, "/"); v != Allow {
		t.Fatalf("api.acme.com = %v, want allow", v)
	}
	if v, _ := p.Check("admin.acme.com", 443, "/"); v != Deny {
		t.Fatalf("admin.acme.com = %v, want deny", v)
	}
}

func TestCheck_ApexIsNotAWildcardMatch(t *testing.T) {
	p := mustCompile(t, "allow *.acme.com\n")
	if v, _ := p.Check("acme.com", 443, "/"); v != Deny {
		t.Fatalf("apex = %v, want deny (wildcard covers subdomains only)", v)
	}
}

func TestCheck_AllowlistMakesEverythingElseDeny(t *testing.T) {
	p := mustCompile(t, "allow example.com\n")
	if v, why := p.Check("evil.test", 443, "/"); v != Deny || !strings.Contains(why, "not covered") {
		t.Fatalf("out-of-scope = %v (%q), want deny with reason", v, why)
	}
}

func TestCheck_EmptyScopeIsOpen(t *testing.T) {
	p := mustCompile(t, "# nothing yet\n")
	if v, _ := p.Check("anything.test", 80, "/"); v != Allow {
		t.Fatalf("open scope = %v, want allow", v)
	}
}

func TestCheck_PortRestriction(t *testing.T) {
	p := mustCompile(t, "allow example.com:8443\n")
	if v, _ := p.Check("example.com", 8443, "/"); v != Allow {
		t.Fatalf("in-port = %v, want allow", v)
	}
	if v, _ := p.Check("example.com", 443, "/"); v != Deny {
		t.Fatalf("other-port = %v, want deny", v)
	}
	if v, _ := p.Check("example.com", 0, "/"); v != Allow {
		t.Fatalf("unknown port must not fail a port rule = %v, want allow", v)
	}
}

func TestCheck_CIDR(t *testing.T) {
	p := mustCompile(t, "allow 10.20.0.0/16\n")
	if v, _ := p.Check("10.20.5.4", 80, "/"); v != Allow {
		t.Fatalf("in-cidr = %v, want allow", v)
	}
	if v, _ := p.Check("10.21.5.4", 80, "/"); v != Deny {
		t.Fatalf("out-cidr = %v, want deny", v)
	}
}

func TestCheck_URLPrefix(t *testing.T) {
	p := mustCompile(t, "allow https://shop.test/api\n")
	if v, _ := p.Check("shop.test", 443, "/api/v1/items"); v != Allow {
		t.Fatalf("prefix = %v, want allow", v)
	}
	if v, _ := p.Check("shop.test", 443, "/admin"); v != Deny {
		t.Fatalf("outside prefix = %v, want deny", v)
	}
}

func TestCompile_DigestIsStableAndOrderIndependent(t *testing.T) {
	a := mustCompile(t, "allow b.test\nallow a.test\n")
	b := mustCompile(t, "allow a.test\nallow b.test\n")
	if a.Digest() != b.Digest() {
		t.Fatal("digest must depend on the rule set, not line order")
	}
	if mustCompile(t, "allow a.test\n").Digest() == a.Digest() {
		t.Fatal("digest must change with the rule set")
	}
}

func TestCompile_RejectsMalformedLines(t *testing.T) {
	for _, bad := range []string{
		"permit example.com\n",
		"allow\n",
		"allow *.bad.*.test\n",
		"allow example.com:99999\n",
		"allow https://\n",
	} {
		if _, err := Compile(bad); err == nil {
			t.Errorf("Compile(%q) accepted a malformed line", bad)
		}
	}
}

func TestExtractTargets_URLCredentialsAndShell(t *testing.T) {
	in := []byte(`{"url":"https://user:pw@api.acme.com:8443/v1","command":"nmap -sV 10.0.0.5 && curl http://shop.test/x"}`)
	got := ExtractTargets(in)
	byHost := map[string]Target{}
	for _, tg := range got {
		byHost[tg.Host] = tg
	}
	if tg, ok := byHost["api.acme.com"]; !ok || tg.Port != 8443 || tg.Path != "/v1" {
		t.Fatalf("url target = %+v (all %+v)", tg, got)
	}
	if _, ok := byHost["10.0.0.5"]; !ok {
		t.Fatalf("ip target missing: %+v", got)
	}
	if tg, ok := byHost["shop.test"]; !ok || tg.Port != 80 {
		t.Fatalf("shell url target = %+v", tg)
	}
}

func TestExtractTargets_NoHost(t *testing.T) {
	if got := ExtractTargets([]byte(`{"path":"notes.txt"}`)); len(got) != 0 {
		t.Fatalf("non-network call produced %+v", got)
	}
}

func TestExtractTargets_IPv6URLBareAndPort(t *testing.T) {
	in := []byte(`{"command":"curl https://[2001:db8::1]:8443/x && ping 2001:db8::2 && curl [::1]:8080/ && nmap 2001:db8::3:9443"}`)
	got := ExtractTargets(in)
	byHost := map[string]Target{}
	for _, tg := range got {
		byHost[tg.Host] = tg
	}
	if tg, ok := byHost["2001:db8::1"]; !ok || tg.Port != 8443 || tg.Path != "/x" {
		t.Fatalf("bracketed URL target = %+v (all %+v)", tg, got)
	}
	if tg, ok := byHost["::1"]; !ok || tg.Port != 8080 {
		t.Fatalf("loopback bracket target = %+v", tg)
	}
	if tg, ok := byHost["2001:db8::2"]; !ok || tg.Port != 0 {
		t.Fatalf("bare IPv6 target = %+v", tg)
	}
	if tg, ok := byHost["2001:db8::3"]; !ok || tg.Port != 9443 {
		t.Fatalf("unbracketed IPv6 port target = %+v", tg)
	}
}

func TestExtractTargets_BareIPv6InField(t *testing.T) {
	got := ExtractTargets([]byte(`{"host":"2001:db8::5"}`))
	if len(got) != 1 || got[0].Host != "2001:db8::5" {
		t.Fatalf("field IPv6 = %+v", got)
	}
}

func TestExtractTargets_SkipsExclusionFlagValues(t *testing.T) {
	in := []byte(`{"command":"nmap 10.0.0.0/24 --exclude 10.0.0.5,10.0.0.6 -exclude 10.0.0.7 --exclude-hosts 10.0.0.8,10.0.0.9 --exclude-file /tmp/excludes -exclude-file=skip.txt --exclude-hosts=10.0.0.10 --exclude-hosts=beta.shop.test --exclude https://skip.test/x 192.0.2.1"}`)
	got := ExtractTargets(in)
	hosts := map[string]bool{}
	for _, tg := range got {
		hosts[tg.Host] = true
	}
	for _, h := range []string{"10.0.0.5", "10.0.0.6", "10.0.0.7", "10.0.0.8", "10.0.0.9", "10.0.0.10", "beta.shop.test", "skip.test"} {
		if hosts[h] {
			t.Errorf("excluded value %s was extracted: %+v", h, got)
		}
	}
	if !hosts["10.0.0.0"] || !hosts["192.0.2.1"] {
		t.Fatalf("in-scope targets missing: %+v", got)
	}
}

func TestExtractTargets_ExclusionDoesNotEatFollowingTarget(t *testing.T) {
	got := ExtractTargets([]byte(`{"command":"nmap --exclude 10.0.0.5 --exclude-file list.txt example.com https://shop.test/x"}`))
	hosts := map[string]bool{}
	for _, tg := range got {
		hosts[tg.Host] = true
	}
	if !hosts["example.com"] || !hosts["shop.test"] {
		t.Fatalf("target after exclusion flags missing: %+v", got)
	}
}

func TestCheck_LoopbackTransportIsAdmitted(t *testing.T) {
	p := mustCompile(t, "allow example.com\n")
	if v, why := p.Check("127.0.0.1", 18181, "/"); v != Allow {
		t.Fatalf("loopback proxy = %v (%q), want allow", v, why)
	}
	if v, _ := p.Check("::1", 1080, "/"); v != Allow {
		t.Fatalf("ipv6 loopback = %v, want allow", v)
	}
}

func TestCheck_LoopbackDenyStillWins(t *testing.T) {
	p := mustCompile(t, "allow example.com\ndeny 127.0.0.1\n")
	if v, _ := p.Check("127.0.0.1", 18181, "/"); v != Deny {
		t.Fatalf("explicit loopback deny = %v, want deny", v)
	}
}

func TestExtractTargets_SkipsUnexpandedShellVariables(t *testing.T) {
	in := []byte(`{"command":"for ip in 10.0.0.1; do curl -sk https://$ip:8080/; curl ${host}/x; done"}`)
	for _, target := range ExtractTargets(in) {
		if strings.ContainsAny(target.Host, "$`{}") {
			t.Fatalf("variable escaped as a host: %+v", target)
		}
	}
	if got := ExtractTargets([]byte(`{"command":"curl https://$ip:8080/"}`)); len(got) != 0 {
		t.Fatalf("variable host produced targets: %+v", got)
	}
}

func targetHosts(targets []Target) []string {
	hosts := make([]string, 0, len(targets))
	for _, tg := range targets {
		hosts = append(hosts, tg.Host)
	}
	return hosts
}

func TestExtractTargets_SkipsHTTPHeaderFlagsAndEchoBanners(t *testing.T) {
	cases := []struct {
		name      string
		cmd       string
		wantHosts []string
	}{
		{
			name:      "curl single-quoted Origin CORS header",
			cmd:       `curl https://www.refuseless.com/api/v1/models -H 'Origin: https://evil.example'`,
			wantHosts: []string{"www.refuseless.com"},
		},
		{
			name:      "curl double-quoted Referer and Host headers",
			cmd:       `curl https://www.refuseless.com/ -H "Referer: https://attacker.example" -H "Host: admin.other.com"`,
			wantHosts: []string{"www.refuseless.com"},
		},
		{
			name:      "curl --header= syntax",
			cmd:       `curl --header='X-Forwarded-Host: evil.test' https://www.refuseless.com/`,
			wantHosts: []string{"www.refuseless.com"},
		},
		{
			name:      "echo literal banner followed by curl",
			cmd:       `echo "--- sitemap.com ---"; curl -sS https://refuseless.com/sitemap.xml`,
			wantHosts: []string{"refuseless.com"},
		},
		{
			name:      "printf literal banner followed by curl",
			cmd:       `printf '--- %s ---\n' 'test.example.com' && curl -sS https://refuseless.com/`,
			wantHosts: []string{"refuseless.com"},
		},
		{
			name:      "echo banner inside loop",
			cmd:       `for p in a b; do echo "--- sitemap.com ---"; curl -sS https://refuseless.com/$p; done`,
			wantHosts: []string{"refuseless.com"},
		},
		{
			name:      "curl Origin header does not hide outside destination",
			cmd:       `curl -H 'Origin: https://evil.example' https://outside.example`,
			wantHosts: []string{"outside.example"},
		},
		{
			name:      "command substitution inside header is still scanned",
			cmd:       `curl -H "Origin: $(curl https://outside.example)" https://refuseless.com`,
			wantHosts: []string{"outside.example", "refuseless.com"},
		},
		{
			name:      "backtick substitution inside header is still scanned",
			cmd:       "curl -H \"Origin: `curl https://outside.example`\" https://refuseless.com",
			wantHosts: []string{"outside.example", "refuseless.com"},
		},
		{
			name:      "piped echo is still scanned",
			cmd:       `echo "https://outside.example" | xargs curl`,
			wantHosts: []string{"outside.example"},
		},
		{
			name:      "file-redirected echo is still scanned",
			cmd:       `echo "https://outside.example" > urls.txt; curl https://refuseless.com/`,
			wantHosts: []string{"outside.example", "refuseless.com"},
		},
		{
			name:      "command substitution inside echo is still scanned",
			cmd:       `echo "--- $(curl https://outside.example) ---"; curl https://refuseless.com/`,
			wantHosts: []string{"outside.example", "refuseless.com"},
		},
		{
			name:      "non-HTTP-header -H URL stays scanned",
			cmd:       `ldapsearch -H 'ldap://outside.com'`,
			wantHosts: []string{"outside.com"},
		},
		{
			name:      "proxy flag -x is never blanked",
			cmd:       `curl -x http://203.0.113.9:3128 https://refuseless.com`,
			wantHosts: []string{"203.0.113.9", "refuseless.com"},
		},
		{
			name:      "resolve flag is never blanked",
			cmd:       `curl --resolve refuseless.com:443:203.0.113.9 https://refuseless.com`,
			wantHosts: []string{"refuseless.com", "203.0.113.9"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, err := json.Marshal(map[string]string{"command": tc.cmd})
			if err != nil {
				t.Fatal(err)
			}
			got := ExtractTargets(in)
			hosts := targetHosts(got)
			if len(hosts) != len(tc.wantHosts) {
				t.Fatalf("ExtractTargets(%q) hosts = %v (%+v), want %v", tc.cmd, hosts, got, tc.wantHosts)
			}
			have := map[string]bool{}
			for _, h := range hosts {
				have[h] = true
			}
			for _, want := range tc.wantHosts {
				if !have[want] {
					t.Fatalf("ExtractTargets(%q) missing %q in %v", tc.cmd, want, hosts)
				}
			}
		})
	}

	// Verify proxy port is preserved on -x.
	in, _ := json.Marshal(map[string]string{"command": `curl -x http://203.0.113.9:3128 https://refuseless.com`})
	foundProxy := false
	for _, tg := range ExtractTargets(in) {
		if tg.Host == "203.0.113.9" && tg.Port == 3128 {
			foundProxy = true
		}
	}
	if !foundProxy {
		t.Fatalf("proxy host:port 203.0.113.9:3128 not preserved: %+v", ExtractTargets(in))
	}
}
