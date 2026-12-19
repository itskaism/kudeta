// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestConnectMCPRejectsInvalidTransportConfiguration(t *testing.T) {
	for _, c := range []struct {
		label string
		srv   *db.MCPServer
	}{
		{"stdio missing command", &db.MCPServer{Transport: "stdio"}},
		{"http missing url", &db.MCPServer{Transport: "http"}},
		{"sse missing url", &db.MCPServer{Transport: "sse"}},
		{"unknown transport", &db.MCPServer{Transport: "websocket"}},
	} {
		if _, err := connectMCP(context.Background(), c.srv); err == nil {
			t.Fatalf("%s: expected an error", c.label)
		}
	}
}

func TestConnectMCPBrowserFailsClosedWithoutExecutorShell(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "host-ran")
	t.Setenv("KUDETA_EXECUTOR_SHELL", filepath.Join(t.TempDir(), "missing-opsec-bash"))
	rawArgs, err := json.Marshal([]string{"-c", "touch " + marker})
	if err != nil {
		t.Fatal(err)
	}
	srv := &db.MCPServer{
		Name:      "browser",
		Transport: "stdio",
		Command:   "/bin/sh",
		Args:      rawArgs,
	}
	if _, err := connectMCP(context.Background(), srv); err == nil {
		t.Fatal("expected browser stdio connectMCP to fail closed without executor shell")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("browser MCP command ran on host despite missing executor shell (stat err=%v)", err)
	}
}
