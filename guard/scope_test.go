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
