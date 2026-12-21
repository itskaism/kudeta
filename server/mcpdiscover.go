// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/Autumn-27/norma/mcp"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/mcphttp"
)

// mcpClient is the shared surface of a connected MCP server, so listing tools
// and cleanup work the same for every transport.
type mcpClient interface {
	Tools(context.Context) ([]actool.CoreTool, error)
	Close() error
}

func isIsolatedBrowserMCP(m *db.MCPServer) bool {
	return m != nil && m.Transport == "stdio" && (m.Name == "browser" || m.Name == "nodriver")
}

func mcpToolsFromCore(ts []actool.CoreTool) []db.MCPTool {
	tools := make([]db.MCPTool, 0, len(ts))
	for _, t := range ts {
		var rawSchema json.RawMessage
		if schema := t.InputSchema(); len(schema) > 0 {
			if encoded, err := json.Marshal(schema); err == nil {
				rawSchema = encoded
			}
		}
		tools = append(tools, db.MCPTool{
			Name:        t.Name(),
			Description: t.Description(),
			InputSchema: rawSchema,
		})
	}
	return tools
}

func hasCachedToolSchemas(tools []db.MCPTool) bool {
	if len(tools) == 0 {
		return false
	}
	for _, t := range tools {
		if strings.TrimSpace(t.Name) == "" || len(t.InputSchema) == 0 {
			return false
		}
		var obj map[string]any
		if json.Unmarshal(t.InputSchema, &obj) != nil || len(obj) == 0 {
			return false
		}
	}
	return true
}

// connectMCP dials one server. Callers own Close.
func connectMCP(ctx context.Context, m *db.MCPServer) (mcpClient, error) {
	switch m.Transport {
	case "stdio":
		if m.Command == "" {
			return nil, fmt.Errorf("%s", errMCPStdioNoCommand)
		}
		if isIsolatedBrowserMCP(m) {
			return agent.OpenIsolatedBrowserDiscoveryNamed(ctx, m.Name, m.Command, jsonStrSlice(m.Args), jsonStrMap(m.Env))
		}
		return mcp.NewStdioClient(ctx, m.Name, m.Command, jsonStrMap(m.Env), jsonStrSlice(m.Args)...)

	case "http":
		if m.URL == "" {
			return nil, fmt.Errorf("%s", errMCPHTTPNoURL)
		}
		return mcphttp.New(ctx, m.Name, m.URL, jsonStrMap(m.Env), m.Insecure, m.TimeoutSeconds)
	case "sse":
		if m.URL == "" {
			return nil, fmt.Errorf("%s", errMCPSSENoURL)
		}
		return mcphttp.NewSSE(ctx, m.Name, m.URL, jsonStrMap(m.Env), m.Insecure)
	default:
		return nil, fmt.Errorf(errMCPUnknownTransportFmt, m.Transport)
	}
}

// discoverAndCacheMCP lists one server's tools and persists names, descriptions,
// and JSON input schemas so both the UI and session assembly can reuse them
// without spawning a live connection. Health is recorded on both outcomes.
func (s *Server) discoverAndCacheMCP(ctx context.Context, m *db.MCPServer) error {
	cl, err := connectMCP(ctx, m)
	if err != nil {
		_ = s.m.pg.UpdateMCPHealth(m.ID, false, err.Error())
		return err
	}
	defer cl.Close()
	ts, err := cl.Tools(ctx)
	if err != nil {
		_ = s.m.pg.UpdateMCPHealth(m.ID, false, err.Error())
		return err
	}
	_ = s.m.pg.UpdateMCPHealth(m.ID, true, "")
	tools := mcpToolsFromCore(ts)
	if err := s.m.pg.SaveMCPTools(m.ID, tools); err != nil {
		return err
	}
	log.Printf("[mcp] %s discovered %d tools and cached them", m.Name, len(tools))
	return nil
}

// discoverEmptyMCPsOnStartup fills the cache for enabled servers that have none
// yet (or isolated browser MCPs missing persisted schemas). Sequential on
// purpose: spawning many stdio servers at once is expensive. Best effort, never
// blocks startup.
func (s *Server) discoverEmptyMCPsOnStartup() {
	servers, err := s.m.pg.ListMCP()
	if err != nil {
		log.Printf("[mcp] startup auto-discovery: failed to read the list: %v", err)
		return
	}
	for _, m := range servers {
		if !m.Enabled {
			continue
		}
		if len(m.Tools) > 0 && (!isIsolatedBrowserMCP(m) || hasCachedToolSchemas(m.CachedTools)) {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
		if err := s.discoverAndCacheMCP(ctx, m); err != nil {
			log.Printf("[mcp] startup auto-discovery of %s failed: %v", m.Name, err)
		}
		cancel()
	}
}
