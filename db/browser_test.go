// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultBrowserArgsOmitsStaleUserAgent(t *testing.T) {
	var args []string
	if err := json.Unmarshal([]byte(defaultBrowserArgs), &args); err != nil {
		t.Fatal(err)
	}
	for _, arg := range args {
		if arg == "--user-agent" || strings.Contains(arg, "Chrome/140.0.0.0") {
			t.Fatalf("defaultBrowserArgs must not pin stale user-agent: %v", args)
		}
	}
}

func TestBrowserMigrationPreservesOperatorConfiguration(t *testing.T) {
	d := openTest(t)
	var savedCommand, savedTransport string
	var savedArgs, savedEnv json.RawMessage
	var savedEnabled bool
	if err := d.QueryRow(`SELECT command, transport, args, env, enabled FROM mcp_servers WHERE name='browser'`).Scan(&savedCommand, &savedTransport, &savedArgs, &savedEnv, &savedEnabled); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := d.Exec(`UPDATE mcp_servers SET command=$1,transport=$2,args=$3,env=$4,enabled=$5 WHERE name='browser'`, savedCommand, savedTransport, string(savedArgs), string(savedEnv), savedEnabled); err != nil {
			t.Error(err)
		}
	})
	var legacyWithProxy []string
	if err := json.Unmarshal([]byte(invalidBrowserArgs), &legacyWithProxy); err != nil {
		t.Fatal(err)
	}
	legacyWithProxy = append(legacyWithProxy, "--proxy-server", "http://operator-proxy:8080")
	proxyJSON, _ := json.Marshal(legacyWithProxy)

	var staleUAWithProxy []string
	if err := json.Unmarshal([]byte(staleUABrowserArgs), &staleUAWithProxy); err != nil {
		t.Fatal(err)
	}
	staleUAWithProxy = append(staleUAWithProxy, "--proxy-server", "http://operator-proxy:8080")
	staleUAProxyJSON, _ := json.Marshal(staleUAWithProxy)

	const customOperatorUA = `["--headless","--isolated","--executable-path","/opt/kudeta-browser/chrome","--user-agent","OperatorCustomAgent/1.0","--viewport-size","1366x768"]`

	for _, test := range []struct {
		name, command, args string
		enabled, migrate    bool
		keepRoute           bool
	}{
		{name: "minimal-disabled", command: "npx", args: `["@playwright/mcp","--headless"]`, migrate: true},
		{name: "invalid-enabled", command: "npx", args: invalidBrowserArgs, enabled: true, migrate: true},
		{name: "legacy-with-route", command: "npx", args: string(proxyJSON), enabled: true, migrate: true, keepRoute: true},
		{name: "stale-ua-default", command: "playwright-mcp", args: staleUABrowserArgs, enabled: true, migrate: true},
		{name: "stale-ua-with-route", command: "playwright-mcp", args: string(staleUAProxyJSON), enabled: true, migrate: true, keepRoute: true},
		{name: "custom-ua-preserved", command: "playwright-mcp", args: customOperatorUA, enabled: true},
		{name: "custom-arguments", command: "npx", args: `["@playwright/mcp","--channel","chrome"]`, enabled: true},
		{name: "custom-launcher", command: "operator-browser", args: invalidBrowserArgs},
	} {
		t.Run(test.name, func(t *testing.T) {
			const env = `{"TZ":"Etc/UTC","CUSTOM_BROWSER_OPTION":"preserve-me"}`
			if _, err := d.Exec(`UPDATE mcp_servers SET command=$1,transport='stdio',args=$2,env=$3,enabled=$4 WHERE name='browser'`, test.command, test.args, env, test.enabled); err != nil {
				t.Fatal(err)
			}
			if err := d.seedBrowserMCP(); err != nil {
				t.Fatal(err)
			}
			var command string
			var args, actualEnv json.RawMessage
			var enabled bool
			if err := d.QueryRow(`SELECT command,args,env,enabled FROM mcp_servers WHERE name='browser'`).Scan(&command, &args, &actualEnv, &enabled); err != nil {
				t.Fatal(err)
			}
			var gotArgs, wantArgs []string
			var gotEnv, wantEnv map[string]string
			_ = json.Unmarshal(args, &gotArgs)
			_ = json.Unmarshal(actualEnv, &gotEnv)
			_ = json.Unmarshal([]byte(env), &wantEnv)
			wantCommand := test.command
			if test.migrate {
				wantCommand = "playwright-mcp"
				_ = json.Unmarshal([]byte(defaultBrowserArgs), &wantArgs)
				if test.keepRoute {
					wantArgs = append(wantArgs, "--proxy-server", "http://operator-proxy:8080")
				}
			} else {
				_ = json.Unmarshal([]byte(test.args), &wantArgs)
			}
			if command != wantCommand || !reflect.DeepEqual(gotArgs, wantArgs) {
				t.Fatalf("migration changed the wrong configuration: %s %v", command, gotArgs)
			}
			if enabled != test.enabled || !reflect.DeepEqual(gotEnv, wantEnv) {
				t.Fatal("migration overwrote operator enablement or environment")
			}
			if err := d.seedBrowserMCP(); err != nil {
				t.Fatal(err)
			}
			var secondCommand string
			var secondArgs json.RawMessage
			if err := d.QueryRow(`SELECT command,args FROM mcp_servers WHERE name='browser'`).Scan(&secondCommand, &secondArgs); err != nil {
				t.Fatal(err)
			}
			if secondCommand != command || string(secondArgs) != string(args) {
				t.Fatal("second startup changed the migrated browser")
			}
		})
	}
}
