// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// Transport validation errors surface in the MCP settings form, so they stay
// Korean. Every branch returns before dialling.

func TestConnectMCPErrorsLocalized(t *testing.T) {
	for _, c := range []struct{ label, msg string }{
		{"stdio_no_command", errMCPStdioNoCommand},
		{"http_no_url", errMCPHTTPNoURL},
		{"sse_no_url", errMCPSSENoURL},
		{"unknown_transport", errMCPUnknownTransportFmt},
	} {
		assertKoreanError(t, c.label, c.msg)
	}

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
		} else {
			assertKoreanError(t, c.label, err.Error())
		}
	}
}
