// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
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
