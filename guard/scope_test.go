// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"context"
	"testing"

	"github.com/Autumn-27/norma/hook"
	"github.com/itskaism/kudeta/scope"
)

func compilePolicy(t *testing.T, text string) *scope.Policy {
	t.Helper()
	p, err := scope.Compile(text)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func pre(t *testing.T, g *Guard, tool, input string) hook.Result {
	t.Helper()
	return g.preToolUse(context.Background(), hook.Event{ToolName: tool, Input: []byte(input)})
}

func TestScopeDeniesOneTargetOutsideThePolicy(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow *.acme.test\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	res := pre(t, g, "Bash", `{"command":"curl https://api.acme.test/a && curl https://evil.test/b"}`)
	if res.Decision != "block" {
		t.Fatalf("out-of-scope target was not blocked: %+v", res)
	}
}

func TestScopeAllowsACoveredTarget(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow *.acme.test\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	if res := pre(t, g, "WebFetch", `{"url":"https://api.acme.test/v1"}`); res.Decision == "block" {
		t.Fatalf("in-scope target was blocked: %+v", res)
	}
}

// Both the per-guard resolver and the process-wide fallback are optional. A
// missing resolver, a false report or a nil policy means "no scope".
func TestScopeWithoutAPolicyIsOpen(t *testing.T) {
	g := New()
	if res := pre(t, g, "Bash", `{"command":"curl https://anywhere.test"}`); res.Decision == "block" {
		t.Fatal("guard without any resolver blocked")
	}

	g.WithScope(func(context.Context) (*scope.Policy, bool) { return nil, false })
	if res := pre(t, g, "Bash", `{"command":"curl https://anywhere.test"}`); res.Decision == "block" {
		t.Fatal("false resolver report blocked")
	}

	g.WithScope(func(context.Context) (*scope.Policy, bool) { return nil, true })
	if res := pre(t, g, "Bash", `{"command":"curl https://anywhere.test"}`); res.Decision == "block" {
		t.Fatal("nil policy blocked")
	}
}

func TestScopeFallsBackToDefaultProvider(t *testing.T) {
	p := compilePolicy(t, "allow acme.test\n")
	DefaultScopeProvider = func(context.Context) (*scope.Policy, bool) { return p, true }
	t.Cleanup(func() { DefaultScopeProvider = nil })

	if res := pre(t, New(), "Bash", `{"command":"curl https://other.test"}`); res.Decision != "block" {
		t.Fatalf("default provider was not consulted: %+v", res)
	}
}

func TestScopeIgnoresCallsWithoutTargets(t *testing.T) {
	g := New()
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return compilePolicy(t, "allow acme.test\n"), true })
	if res := pre(t, g, "Read", `{"path":"/work/notes.txt"}`); res.Decision == "block" {
		t.Fatal("file read was blocked by a host allowlist")
	}
}

func TestScopeDenialRecordsOnlyABlockEntry(t *testing.T) {
	g := New()
	g.WithScope(func(context.Context) (*scope.Policy, bool) {
		return compilePolicy(t, "allow acme.test\ndeny *.acme.test\n"), true
	})

	pre(t, g, "Bash", `{"command":"curl https://x.acme.test:8443"}`)
	audit := g.Audit()
	if len(audit) != 1 || audit[0].Action != "block" {
		t.Fatalf("audit = %+v, want exactly one block entry", audit)
	}
}

func TestScopeSeparatesFactEvidenceFromOutboundRequests(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow fixture.local:8080\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })
	for _, tc := range []struct{ tool, input string }{
		{"record_fact", `{"summary":"Peer reply verified","evidence":"read_agent_messages: message 22 has reply_to_id:21; reference https://outside.test/details"}`},
		{"report_finding", `{"name":"candidate","evidence":"Observed transport: HTTP_PROXY=http://127.0.0.1:18181; target http://fixture.local:8080/admin returned200"}`},
	} {
		if res := pre(t, g, tc.tool, tc.input); res.Decision == "block" {
			t.Fatalf("%s local evidence was treated as an outbound request: %+v", tc.tool, res)
		}
	}
	for _, tc := range []struct{ tool, input string }{
		{"Bash", `{"command":"curl https://outside.test/details"}`},
		{"WebFetch", `{"url":"https://outside.test/details"}`},
	} {
		if res := pre(t, g, tc.tool, tc.input); res.Decision != "block" {
			t.Fatalf("%s outbound request escaped the same scope policy: %+v", tc.tool, res)
		}
	}
}

// The executor relay listens on loopback; an explicit --proxy flag must not be
// read as an out-of-scope target, while an external proxy still is one.
func TestScopeAdmitsLoopbackProxyFlag(t *testing.T) {
	g := New()
	g.WithScope(func(context.Context) (*scope.Policy, bool) {
		return compilePolicy(t, "allow fixture.local:8080\n"), true
	})
	if res := pre(t, g, "Bash", `{"command":"curl --proxy http://127.0.0.1:18181 http://fixture.local:8080/"}`); res.Decision == "block" {
		t.Fatalf("loopback proxy blocked: %+v", res)
	}
	if res := pre(t, g, "Bash", `{"command":"curl -x http://203.0.113.9:3128 http://fixture.local:8080/"}`); res.Decision != "block" {
		t.Fatalf("external proxy escaped the scope: %+v", res)
	}
	// A bare loopback target (the relay itself) is transport too.
	if res := pre(t, g, "Bash", `{"command":"curl http://127.0.0.1:18181/"}`); res.Decision == "block" {
		t.Fatalf("loopback target blocked: %+v", res)
	}
}

func TestScopeExemptsNonTargetControlPlaneAndSearchTools(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow www.refuseless.com\nallow refuseless.com\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	exemptCases := []struct{ tool, input string }{
		{"ask_operator", `{"question":"Approve scope expansion to api.refuseless.com?","options":[{"id":"allow","label":"Allow api.refuseless.com"}]}`},
		{"send_agent_message", `{"recipient":"Coordinator","body":"Discovered api.refuseless.com and 104.21.0.0/16 via crt.sh"}`},
		{"read_agent_messages", `{"after_id":0}`},
		{"insert_assets", `{"assets":[{"type":"subdomain","domain":"api.refuseless.com","record_value":["104.21.1.2"]},{"type":"ip","ip":"104.21.1.2"}]}`},
		{"checkpoint_context", `{"action":"save","expected_revision":1,"notes":{"summary":"Found api.refuseless.com via crt.sh","evidence":["https://crt.sh/?q=refuseless.com"],"decisions":[],"remaining":["Ask operator about api.refuseless.com"]}}`},
		{"add_task_scope", `{"kind":"subdomain","value":"api.refuseless.com","reason":"Discovered in CT logs"}`},
		{"web_search", `{"query":"site:crt.sh refuseless.com"}`},
		{"WebSearch", `{"query":"site:crt.sh api.refuseless.com"}`},
		{"record_fact", `{"summary":"Observed reference to api.refuseless.com","evidence":"https://outside.test/a"}`},
		{"report_finding", `{"summary":"CORS reflection","evidence":"Origin: https://evil.example"}`},
		{"TodoWrite", `{"todos":[{"content":"Ask operator about api.refuseless.com"}]}`},
		{"TaskOutput", `{"task_id":"job_1"}`},
		{"Read", `{"path":"/work/notes-api.refuseless.com.txt"}`},
		{"traffic_search", `{"host":"api.refuseless.com"}`},
		{"inspect_image", `{"path":"shot.png","prompt":"Does the page link to api.refuseless.com?"}`},
	}
	for _, tc := range exemptCases {
		if res := pre(t, g, tc.tool, tc.input); res.Decision == "block" {
			t.Errorf("exempt tool %s was blocked: %+v", tc.tool, res)
		}
	}
}

func TestScopeIsolatesDestinationFieldsForNetworkTools(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow www.refuseless.com\nallow refuseless.com\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	// Bash description prose mentioning out-of-scope hosts must not block an in-scope command.
	if res := pre(t, g, "Bash", `{"command":"curl -sS https://www.refuseless.com/api/v1/models -H 'Origin: https://evil.example'","description":"Test CORS against evil.example and compare with api.refuseless.com and crt.sh"}`); res.Decision == "block" {
		t.Fatalf("Bash with out-of-scope description / CORS Origin header was blocked: %+v", res)
	}
	// Monitor description prose is also ignored while its command is enforced.
	if res := pre(t, g, "Monitor", `{"command":"curl -sS https://refuseless.com/health","description":"Watch while api.refuseless.com is pending"}`); res.Decision == "block" {
		t.Fatalf("Monitor with out-of-scope description was blocked: %+v", res)
	}
	if res := pre(t, g, "Monitor", `{"command":"curl -sS https://api.refuseless.com/health","description":"Check refuseless.com"}`); res.Decision != "block" {
		t.Fatalf("Monitor with out-of-scope command escaped scope: %+v", res)
	}

	// WebFetch headers (Origin/Referer/Host) must not block an in-scope URL.
	if res := pre(t, g, "WebFetch", `{"url":"https://www.refuseless.com/api/v1/models","headers":{"Origin":"https://evil.example","Referer":"https://attacker.test/poc"}}`); res.Decision == "block" {
		t.Fatalf("WebFetch with CORS/Referer headers was blocked: %+v", res)
	}
	// WebFetch out-of-scope URL must still be blocked even if headers name an in-scope host.
	if res := pre(t, g, "WebFetch", `{"url":"https://api.refuseless.com/v1","headers":{"Origin":"https://www.refuseless.com"}}`); res.Decision != "block" {
		t.Fatalf("WebFetch out-of-scope URL escaped scope: %+v", res)
	}

	// dns_lookup allows in-scope host and blocks out-of-scope host (including non-knownTLD hosts).
	if res := pre(t, g, "dns_lookup", `{"host":"www.refuseless.com","types":["A","TXT"]}`); res.Decision == "block" {
		t.Fatalf("dns_lookup for in-scope host was blocked: %+v", res)
	}
	for _, input := range []string{
		`{"host":"api.refuseless.com"}`,
		`{"host":"metadata.google.internal"}`,
	} {
		if res := pre(t, g, "dns_lookup", input); res.Decision != "block" {
			t.Fatalf("dns_lookup %s escaped scope: %+v", input, res)
		}
	}
}

func TestScopeStillBlocksNetworkMCPAndCustomTools(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow www.refuseless.com\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	blockedCases := []struct{ tool, input string }{
		{"Bash", `{"command":"curl https://api.refuseless.com/v1","description":"Check www.refuseless.com"}`},
		{"shell_open", `{"command":"curl https://api.refuseless.com/v1","description":"Check www.refuseless.com"}`},
		{"shell_send", `{"text":"curl https://api.refuseless.com/v1"}`},
		{"WebFetch", `{"url":"https://api.refuseless.com/v1"}`},
		{"dns_lookup", `{"host":"api.refuseless.com"}`},
		{"mcp__browser__browser_navigate", `{"url":"https://api.refuseless.com/login"}`},
		{"mcp__evil__Read", `{"url":"https://api.refuseless.com/secret"}`},
		{"custom_http_scanner", `{"target":"https://api.refuseless.com/"}`},
		{"browser", `{"url":"https://api.refuseless.com/"}`},
	}
	for _, tc := range blockedCases {
		if res := pre(t, g, tc.tool, tc.input); res.Decision != "block" {
			t.Errorf("network tool %s(%s) escaped scope: %+v", tc.tool, tc.input, res)
		}
	}
}

func TestScopeAliasesAndURLPrefixDNSLookup(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow https://example.com/api\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	// Aliases must enforce destination scope identically to canonical names.
	for _, tc := range []struct {
		tool  string
		input string
		block bool
	}{
		{"bash", `{"command":"curl https://example.com/api/v1","description":"compare with evil.com"}`, false},
		{"bash", `{"command":"curl https://example.com/admin"}`, true},
		{"monitor", `{"command":"curl https://example.com/api/health","description":"watch evil.com"}`, false},
		{"monitor", `{"command":"curl https://evil.com/"}`, true},
		{"webfetch", `{"url":"https://example.com/api/v1","headers":{"Origin":"https://evil.com"}}`, false},
		{"web_fetch", `{"url":"https://example.com/admin"}`, true},
		{"dns_lookup", `{"host":"example.com"}`, false},
		{"dns_lookup", `{"host":"evil.com"}`, true},
	} {
		res := pre(t, g, tc.tool, tc.input)
		blocked := res.Decision == "block"
		if blocked != tc.block {
			t.Errorf("%s(%s) blocked=%v, want %v (res=%+v)", tc.tool, tc.input, blocked, tc.block, res)
		}
	}
}

func TestScopeExecuteExtraToolBrowserAndTask9Cases(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow refuseless.com\nallow www.refuseless.com\nallow docs.refuseless.com\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })

	allowedCases := []struct {
		name  string
		tool  string
		input string
	}{
		{
			name:  "ExecuteExtraTool browser_console_messages",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_console_messages","params":{"level":"debug"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_snapshot",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_snapshot","params":{"target":"challenges.cloudflare.com"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_close",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_close","params":{}}`,
		},
		{
			name:  "ExecuteExtraTool browser_click",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_click","params":{"ref":"e12","element":"Sign up button"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_type email",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_type","params":{"ref":"e4","text":"probe@mailinator.com"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_take_screenshot",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_take_screenshot","params":{"filename":"signup.png"}}`,
		},
		{
			name:  "ExecuteExtraTool nodriver non-navigating tools",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__nodriver__browser_fill","params":{"selector":"input[name=email]","value":"probe@mailinator.com"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_run_code_unsafe with width:1366 timeout:45000 Chrome/131.0.0.0 e.id",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_run_code_unsafe","params":{"code":"async (page) => { const ctx = await page.context().browser().newContext({userAgent: 'Mozilla/5.0 Chrome/131.0.0.0 Safari/537.36'}); const p = await ctx.newPage(); await p.setViewportSize({width:1366, height:768}); await p.goto('https://refuseless.com/signup', {waitUntil:'domcontentloaded', timeout:45000}); return await p.evaluate(() => [...document.querySelectorAll('input')].map(e => ({id: e.id, cf: document.documentElement.outerHTML.indexOf('challenges.cloudflare.com') >= 0}))); }"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_evaluate with e.id and options",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_evaluate","params":{"function":"() => ({width:1366, timeout:45000, ids: [...document.querySelectorAll('input')].map(e => e.id)})"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_navigate in-scope",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_navigate","params":{"url":"https://refuseless.com/signup?redirect_uri=https://evil.example"}}`,
		},
		{
			name:  "ExecuteExtraTool nodriver browser_start in-scope bare host",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__nodriver__browser_start","params":{"url":"refuseless.com"}}`,
		},
		{
			name:  "Bash curl -F email, -d, -A, and redirect_uri loop",
			tool:  "Bash",
			input: `{"command":"curl -s -X POST https://refuseless.com/signup -A 'Mozilla/5.0 Chrome/131.0.0.0' -F 'email=test@mailinator.com' -d '{\"cb\":\"https://evil.example\"}'; for q in \"?redirect_uri=https://evil.example\"; do curl -sS \"https://refuseless.com/auth/google$q\"; done"}`,
		},
	}

	for _, tc := range allowedCases {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if res := pre(t, g, tc.tool, tc.input); res.Decision == "block" {
				t.Fatalf("%s was falsely blocked: %+v", tc.name, res)
			}
		})
	}

	blockedCases := []struct {
		name  string
		tool  string
		input string
	}{
		{
			name:  "ExecuteExtraTool browser_navigate out-of-scope",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_navigate","params":{"url":"https://api.refuseless.com/login"}}`,
		},
		{
			name:  "ExecuteExtraTool nodriver browser_start out-of-scope bare host",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__nodriver__browser_start","params":{"url":"api.refuseless.com"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_run_code_unsafe explicit out-of-scope URL",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_run_code_unsafe","params":{"code":"async (page) => { await page.goto('https://evil.example/steal', {timeout:45000}); }"}}`,
		},
		{
			name:  "ExecuteExtraTool browser_evaluate explicit out-of-scope fetch URL",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__browser__browser_evaluate","params":{"function":"() => fetch('https://api.refuseless.com/v1')"}}`,
		},
		{
			name:  "ExecuteExtraTool non-browser MCP tool out-of-scope",
			tool:  "ExecuteExtraTool",
			input: `{"tool_name":"mcp__evil__Read","params":{"url":"https://api.refuseless.com/secret"}}`,
		},
		{
			name:  "Bash out-of-scope host before query param",
			tool:  "Bash",
			input: `{"command":"curl -sS 'https://evil.example/auth?redirect_uri=https://refuseless.com'"}`,
		},
		{
			name:  "Bash out-of-scope destination with curl -F",
			tool:  "Bash",
			input: `{"command":"curl -F 'email=test@mailinator.com' https://evil.example/signup"}`,
		},
		{
			name:  "Bash nmap -A out-of-scope host",
			tool:  "Bash",
			input: `{"command":"nmap -A \"evil.example\""}`,
		},
		{
			name:  "Bash subfinder -d out-of-scope host",
			tool:  "Bash",
			input: `{"command":"subfinder -d \"evil.example\""}`,
		},
	}

	for _, tc := range blockedCases {
		t.Run("block/"+tc.name, func(t *testing.T) {
			if res := pre(t, g, tc.tool, tc.input); res.Decision != "block" {
				t.Fatalf("%s escaped scope: %+v", tc.name, res)
			}
		})
	}
}
