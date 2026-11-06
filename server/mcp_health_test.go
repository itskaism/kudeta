// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// Health columns must record every connect attempt and clear on recovery so
// the UI badge and mcp_status can explain missing tools.

func TestMCPHealthStateTransitions(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg

	row, err := pg.SaveMCP(&db.MCPServer{Name: "health-test", Transport: "http", URL: "http://127.0.0.1:1/mcp", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteMCP(row) })

	found := mcpByName(t, pg, "health-test")
	if found.LastConnectAt != nil || found.LastConnectOK != nil || found.LastConnectErr != nil {
		t.Fatalf("fresh server carries health state: %+v", found)
	}

	if err := pg.UpdateMCPHealth(row, false, "connect: no route to host"); err != nil {
		t.Fatal(err)
	}
	found = mcpByName(t, pg, "health-test")
	if found.LastConnectOK == nil || *found.LastConnectOK {
		t.Fatal("expected last_connect_ok=false")
	}
	if found.LastConnectErr == nil || !strings.Contains(*found.LastConnectErr, "no route") {
		t.Fatalf("failure reason missing: %+v", found.LastConnectErr)
	}

	if err := pg.UpdateMCPHealth(row, true, ""); err != nil {
		t.Fatal(err)
	}
	found = mcpByName(t, pg, "health-test")
	if found.LastConnectOK == nil || !*found.LastConnectOK {
		t.Fatal("expected last_connect_ok=true")
	}
	if found.LastConnectErr != nil {
		t.Fatalf("error should clear on success, got %q", *found.LastConnectErr)
	}
}

func mcpByName(t *testing.T, pg *db.DB, name string) *db.MCPServer {
	t.Helper()
	rows, err := pg.ListMCP()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("server %s not found", name)
	return nil
}
