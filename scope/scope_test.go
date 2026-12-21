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

func TestExtractTargets_ShellScriptsAndCodeFilesAreNotDomains(t *testing.T) {
	for _, cmd := range []string{
		"bash enum.sh",
		"./probe.sh --fast",
		"chmod +x scan.sh && ./scan.sh",
		"sh recon.sh",
		"perl nikto.pl -h localhost",
		"g++ main.cc -o main",
	} {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		for _, tg := range ExtractTargets(in) {
			if strings.HasSuffix(tg.Host, ".sh") || strings.HasSuffix(tg.Host, ".pl") || strings.HasSuffix(tg.Host, ".cc") {
				t.Errorf("command %q false-positived filename as target: %+v", cmd, tg)
			}
		}
	}

	// Explicit URLs and host:port pairs on .sh domains still extract cleanly.
	in, _ := json.Marshal(map[string]string{"command": "curl https://example.sh/api && nc api.example.sh:8443"})
	got := ExtractTargets(in)
	byHost := map[string]Target{}
	for _, tg := range got {
		byHost[tg.Host] = tg
	}
	if tg, ok := byHost["example.sh"]; !ok || tg.Port != 443 || tg.Path != "/api" {
		t.Fatalf("https://example.sh/api missing or wrong: %+v (all %+v)", tg, got)
	}
	if tg, ok := byHost["api.example.sh"]; !ok || tg.Port != 8443 {
		t.Fatalf("api.example.sh:8443 missing or wrong: %+v (all %+v)", tg, got)
	}
}

func TestExtractTargets_ExpandedKnownTLDs(t *testing.T) {
	hosts := []string{
		"agency.gov", "uni.edu", "base.mil", "shop.co.uk", "app.de", "site.fr",
		"portal.jp", "service.cn", "bank.au", "api.ca", "node.nl", "portal.in",
		"edge.sg", "gw.eu", "app.br", "mail.ru", "portal.kr", "api.tw", "node.se",
		"bank.ch", "shop.it", "site.es", "app.cz", "stream.tv", "play.gg",
		"metadata.google.internal", "intranet.corp", "router.lan",
	}
	in, _ := json.Marshal(map[string]string{"command": "nmap " + strings.Join(hosts, " ")})
	got := map[string]bool{}
	for _, tg := range ExtractTargets(in) {
		got[tg.Host] = true
	}
	for _, h := range hosts {
		if !got[h] {
			t.Errorf("expected knownTLD host %q to be extracted", h)
		}
	}
}

func TestCheckHost(t *testing.T) {
	var nilPolicy *Policy
	if v, _ := nilPolicy.CheckHost("example.com"); v != Allow {
		t.Fatalf("nil policy CheckHost = %v, want allow", v)
	}
	openPolicy := mustCompile(t, "")
	if v, _ := openPolicy.CheckHost("anything.example"); v != Allow {
		t.Fatalf("open policy CheckHost = %v, want allow", v)
	}

	urlOnly := mustCompile(t, "allow https://example.com/api\n")
	if v, why := urlOnly.CheckHost("example.com"); v != Allow {
		t.Fatalf("URL-prefix host = %v (%q), want allow", v, why)
	}
	if v, why := urlOnly.CheckHost("EXAMPLE.COM."); v != Allow {
		t.Fatalf("uppercase trailing-dot URL-prefix host = %v (%q), want allow", v, why)
	}
	if v, why := urlOnly.CheckHost("other.com"); v != Deny || !strings.Contains(why, "not covered") {
		t.Fatalf("other host = %v (%q), want deny", v, why)
	}
	if v, _ := urlOnly.CheckHost("sub.example.com"); v != Deny {
		t.Fatalf("subdomain on exact URL-prefix host = %v, want deny", v)
	}

	// Host-level deny overrides URL-prefix allow.
	deniedHost := mustCompile(t, "allow https://example.com/api\ndeny example.com\n")
	if v, why := deniedHost.CheckHost("example.com"); v != Deny || !strings.Contains(why, "excluded by rule") {
		t.Fatalf("denied URL-prefix host = %v (%q), want deny", v, why)
	}

	// Path-only deny does not block host-level checks.
	pathDeny := mustCompile(t, "allow https://example.com/api\ndeny https://example.com/api/admin\n")
	if v, why := pathDeny.CheckHost("example.com"); v != Allow {
		t.Fatalf("path-only deny blocked host = %v (%q), want allow", v, why)
	}

	// Wildcard + host deny.
	wild := mustCompile(t, "allow *.example.com\ndeny admin.example.com\n")
	if v, _ := wild.CheckHost("api.example.com"); v != Allow {
		t.Fatalf("wildcard match = %v, want allow", v)
	}
	if v, why := wild.CheckHost("admin.example.com"); v != Deny || !strings.Contains(why, "excluded by rule") {
		t.Fatalf("wildcard denied subdomain = %v (%q), want deny", v, why)
	}
	if v, _ := wild.CheckHost("example.com"); v != Deny {
		t.Fatalf("wildcard apex = %v, want deny", v)
	}

	// Port-specific deny only blocks when it covers all allowed ports.
	portPartial := mustCompile(t, "allow example.com\ndeny example.com:8443\n")
	if v, why := portPartial.CheckHost("example.com"); v != Allow {
		t.Fatalf("partial port deny = %v (%q), want allow", v, why)
	}
	portExact := mustCompile(t, "allow example.com:8443\ndeny example.com:8443\n")
	if v, why := portExact.CheckHost("example.com"); v != Deny || !strings.Contains(why, "excluded by rule") {
		t.Fatalf("exact port deny = %v (%q), want deny", v, why)
	}
}

func TestHasPathRestrictions(t *testing.T) {
	var nilPolicy *Policy
	if nilPolicy.HasPathRestrictions("example.com") {
		t.Fatal("nil policy reported path restrictions")
	}

	hostWide := mustCompile(t, "allow example.com\nallow *.sub.example\nallow 10.0.0.0/8\n")
	for _, h := range []string{"example.com", "a.sub.example", "10.0.0.1"} {
		if hostWide.HasPathRestrictions(h) {
			t.Errorf("host-wide policy reported path restrictions for %q", h)
		}
	}

	urlAllow := mustCompile(t, "allow https://example.com/api\nallow other.com\n")
	if !urlAllow.HasPathRestrictions("example.com") || !urlAllow.HasPathRestrictions("EXAMPLE.COM.") {
		t.Fatal("URL-prefix allow host did not report path restrictions")
	}
	if urlAllow.HasPathRestrictions("other.com") {
		t.Fatal("unrelated host reported path restrictions")
	}

	urlDeny := mustCompile(t, "allow example.com\ndeny https://example.com/admin\n")
	if !urlDeny.HasPathRestrictions("example.com") {
		t.Fatal("URL-prefix deny host did not report path restrictions")
	}
	if urlDeny.HasPathRestrictions("other.com") {
		t.Fatal("unrelated host reported path restrictions for deny rule")
	}
}

func TestExtractTargets_Task9FalseBlockCases(t *testing.T) {
	t.Run("JS key:number pairs, version strings, and e.id are ignored", func(t *testing.T) {
		inputs := []string{
			`{"code":"await page.setViewportSize({width:1366, height:768}); await page.goto('https://refuseless.com/signup', {waitUntil:'domcontentloaded', timeout:45000});"}`,
			`{"code":"newContext({userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36'}); await p.goto('https://refuseless.com/signup')"}`,
			`{"code":"const inputs = [...document.querySelectorAll('input')].map(e => ({tag: e.tagName, id: e.id, targetId: e.target.id})); await p.goto('https://refuseless.com/signup');"}`,
			`{"text":"invalid octet 999.0.0.1 and HeadlessChrome/148.0.0.0 and app.js:42 and status:200"}`,
		}
		for _, raw := range inputs {
			got := ExtractTargets([]byte(raw))
			for _, tg := range got {
				if tg.Host != "refuseless.com" {
					t.Errorf("ExtractTargets(%s) false-positived target %+v (all %+v)", raw, tg, got)
				}
			}
		}
	})

	t.Run("valid IPv4, explicit e.id URL/port, and multi-label hosts stay extracted", func(t *testing.T) {
		in, _ := json.Marshal(map[string]string{
			"command": "curl https://e.id/api && nc e.id:443 && nmap a.example.com 10.0.0.5 //192.0.2.10/x",
		})
		got := ExtractTargets(in)
		hosts := map[string]bool{}
		for _, tg := range got {
			hosts[tg.Host] = true
		}
		for _, want := range []string{"e.id", "a.example.com", "10.0.0.5", "192.0.2.10"} {
			if !hosts[want] {
				t.Errorf("expected target %q missing from %+v", want, got)
			}
		}
	})

	t.Run("curl payload/form/user-agent flags and redirect query params do not false-block", func(t *testing.T) {
		cases := []struct {
			name      string
			cmd       string
			wantHosts []string
		}{
			{
				name:      "curl -F signup email (Task 9 i53)",
				cmd:       `curl -s -i -X POST https://refuseless.com/signup -H 'Next-Action: abc' -F '$ACTION_1:0={"id":"abc"}' -F 'email=probeintent53@mailinator.com' -F 'password=secret'`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "curl --form and --form-string",
				cmd:       `curl --form='email=test@mailinator.com' --form-string 'cb=https://evil.example' https://refuseless.com/signup`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "curl -d and --data* JSON/form payloads",
				cmd:       `curl -X POST https://refuseless.com/api -d '{"email":"test@mailinator.com","next":"https://evil.example"}' --data-raw '{"u":"https://other.evil"}' --data-urlencode 'redirect_uri=https://third.evil'`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "curl -A and --user-agent",
				cmd:       `curl -A 'Mozilla/5.0 Chrome/131.0.0.0 (compatible; evil.example)' --user-agent='Scanner/1.0 (+https://evil.example)' https://refuseless.com/`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "shell loop redirect_uri query params (Task 9 i62)",
				cmd:       `for q in "?redirect_uri=https://evil.example" "?next=https://evil.example" "?returnTo=https://evil.example"; do echo "=== /auth/google$q"; curl -sS -D- -o /dev/null "https://refuseless.com/auth/google$q"; done`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "direct URL with external redirect_uri query parameter",
				cmd:       `curl -sS "https://refuseless.com/auth/google?redirect_uri=https://evil.example&next=https://attacker.test"`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "relative path with query parameter",
				cmd:       `p="/auth/google?redirect_uri=https://evil.example"; curl "https://refuseless.com/login" && curl "https://refuseless.com$p"`,
				wantHosts: []string{"refuseless.com"},
			},
			{
				name:      "real out-of-scope host before query parameter is still extracted",
				cmd:       `curl -sS "https://evil.example/auth/google?redirect_uri=https://refuseless.com"`,
				wantHosts: []string{"evil.example"},
			},
			{
				name:      "out-of-scope destination with -F and -d is still extracted",
				cmd:       `curl -F 'email=test@mailinator.com' -d '{"a":"b"}' https://evil.example/signup`,
				wantHosts: []string{"evil.example"},
			},
			{
				name:      "command substitution inside -d is still scanned",
				cmd:       `curl -d "$(curl https://evil.example)" https://refuseless.com/api`,
				wantHosts: []string{"evil.example", "refuseless.com"},
			},
			{
				name:      "command substitution inside query fragment is still scanned",
				cmd:       `curl "?redirect_uri=$(curl https://evil.example)" https://refuseless.com/api`,
				wantHosts: []string{"evil.example", "refuseless.com"},
			},
			{
				name:      "nmap -A target is NOT blanked as user-agent",
				cmd:       `nmap -A "evil.example"`,
				wantHosts: []string{"evil.example"},
			},
			{
				name:      "subfinder -d target is NOT blanked as curl data",
				cmd:       `subfinder -d "evil.example"`,
				wantHosts: []string{"evil.example"},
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
					t.Fatalf("ExtractTargets(%q) hosts=%v (%+v), want %v", tc.cmd, hosts, got, tc.wantHosts)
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
	})
}
