// SPDX-License-Identifier: AGPL-3.0-or-later
// Platform skill tools write spec-shaped files and reject unsafe paths.

package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

// The skill tools need only a skill directory, so they run without a database.
func TestSkillToolWritesAndRejectsUnsafePaths(t *testing.T) {
	root := t.TempDir()
	s := &Server{skillDir: root}

	create, _ := json.Marshal(map[string]any{
		"name": "recon-skill", "description": "maps hosts", "instructions": "## steps\n1. one",
	})
	res, err := s.toolCreateSkill().Call(context.Background(), create, nil)
	if err != nil || res.IsError {
		t.Fatalf("create: err=%v result=%+v", err, res)
	}
	md, err := os.ReadFile(filepath.Join(root, "recon-skill", "SKILL.md"))
	if err != nil {
		t.Fatalf("SKILL.md missing: %v", err)
	}
	for _, want := range []string{"name: recon-skill", "description: maps hosts", "1. one"} {
		if !strings.Contains(string(md), want) {
			t.Fatalf("missing %q in:\n%s", want, md)
		}
	}

	if r, _ := s.toolCreateSkill().Call(context.Background(), create, nil); !r.IsError {
		t.Fatal("duplicate create accepted")
	}
	badName, _ := json.Marshal(map[string]any{"name": "Bad Name", "description": "x"})
	if r, _ := s.toolCreateSkill().Call(context.Background(), badName, nil); !r.IsError {
		t.Fatal("uppercase/space name accepted")
	}

	update, _ := json.Marshal(map[string]any{"name": "recon-skill", "file": "scripts/go.py", "content": "print(1)"})
	if r, err := s.toolUpdateSkillFile().Call(context.Background(), update, nil); err != nil || r.IsError {
		t.Fatalf("update: err=%v result=%+v", err, r)
	}
	got, err := os.ReadFile(filepath.Join(root, "recon-skill", "scripts", "go.py"))
	if err != nil || string(got) != "print(1)" {
		t.Fatalf("nested file not written: %v %q", err, got)
	}
	escape, _ := json.Marshal(map[string]any{"name": "recon-skill", "file": "../out.txt", "content": "x"})
	if r, _ := s.toolUpdateSkillFile().Call(context.Background(), escape, nil); !r.IsError {
		t.Fatal("parent traversal accepted")
	}

	missing, _ := json.Marshal(map[string]any{"name": "recon-skill", "file": "notes.txt", "content": "x", "extra": 1})
	if r, _ := s.toolUpdateSkillFile().Call(context.Background(), missing, nil); r.IsError {
		t.Fatalf("default-name update failed: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(root, "recon-skill", "notes.txt")); err != nil {
		t.Fatalf("file not created: %v", err)
	}
}

// Without an asset store the delete tool answers a tool error.
func TestDeleteAssetsByHostWithoutStore(t *testing.T) {
	s := &Server{m: &Manager{}}
	in, _ := json.Marshal(map[string]any{"host": "example.com"})
	if r, err := s.toolDeleteAssetsByHost().Call(context.Background(), in, nil); err != nil || !r.IsError {
		t.Fatalf("expected tool error, err=%v result=%+v", err, r)
	}
}

// The platform catalog keeps the writer keys in bindable order and does not
// accidentally list the read/operator tools among them.
func TestPlatformToolKeys(t *testing.T) {
	want := map[string]bool{
		"create_skill": true, "update_skill_file": true,
		"create_custom_tool": true, "update_custom_tool": true,
		"create_mcp": true, "update_mcp": true, "delete_assets_by_host": true,
	}
	if len(platformToolKeys) != len(want) {
		t.Fatalf("keys=%v", platformToolKeys)
	}
	for _, k := range platformToolKeys {
		if !want[k] {
			t.Fatalf("unexpected key %q", k)
		}
	}
}

func platformProbeServer(t *testing.T) (*Server, *Manager) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return &Server{m: m}, m
}

func callPlatform(t *testing.T, tool interface {
	Call(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error)
}, payload map[string]any) actool.Result {
	t.Helper()
	raw, _ := json.Marshal(payload)
	res, err := tool.Call(context.Background(), raw, nil)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	return res
}

func TestCustomToolCRUD(t *testing.T) {
	s, m := platformProbeServer(t)
	const key = "zplatform_probe"
	t.Cleanup(func() { _ = m.pg.DeleteCustomTool(key) })

	created := map[string]any{
		"key": key, "description": "probe", "kind": "command",
		"exec": map[string]any{"command": "true"}, "agents": []string{"auto"},
	}
	if res := callPlatform(t, s.toolCreateCustomTool(), created); res.IsError {
		t.Fatalf("create: %+v", res)
	}
	if res := callPlatform(t, s.toolCreateCustomTool(), created); !res.IsError {
		t.Fatal("duplicate key accepted")
	}
	bad := map[string]any{"key": "zplatform_bad", "kind": "nonsense"}
	if res := callPlatform(t, s.toolCreateCustomTool(), bad); !res.IsError {
		t.Fatal("invalid kind accepted")
	}
	httpNoSchema := map[string]any{"key": "zplatform_http", "kind": "http"}
	if res := callPlatform(t, s.toolCreateCustomTool(), httpNoSchema); !res.IsError {
		t.Fatal("http without schema accepted")
	}

	updated := map[string]any{
		"key": key, "description": "probe v2", "kind": "command",
		"exec": map[string]any{"command": "false"}, "agents": []string{"auto"},
	}
	if res := callPlatform(t, s.toolUpdateCustomTool(), updated); res.IsError {
		t.Fatalf("update: %+v", res)
	}
	row, err := m.pg.GetTool(key)
	if err != nil || row == nil || row.Description != "probe v2" {
		t.Fatalf("row not updated: %+v %v", row, err)
	}
	if res := callPlatform(t, s.toolUpdateCustomTool(), map[string]any{"key": "Bash", "kind": "command"}); !res.IsError {
		t.Fatal("builtin updated as custom")
	}
}

func TestMCPLifecycleAndStatus(t *testing.T) {
	s, m := platformProbeServer(t)
	res := callPlatform(t, s.toolCreateMCP(), map[string]any{"name": "zplatform-mcp", "transport": "stdio", "command": "true"})
	if res.IsError {
		t.Fatalf("create mcp: %+v", res)
	}
	var id int64
	for _, part := range strings.Fields(strings.ReplaceAll(res.Flatten(), "=", " ")) {
		if n, err := strconv.ParseInt(part, 10, 64); err == nil {
			id = n
		}
	}
	if id == 0 {
		t.Fatalf("no id in %q", res.Flatten())
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM mcp_servers WHERE id=$1`, id) })

	if res := callPlatform(t, s.toolUpdateMCP(), map[string]any{"id": id, "name": "zplatform-mcp", "transport": "stdio", "command": "false"}); res.IsError {
		t.Fatalf("update mcp: %+v", res)
	}
	mcpStatusTool := s.toolMCPStatus()
	if !mcpStatusTool.IsReadOnly(nil) || !mcpStatusTool.IsConcurrencySafe(nil) {
		t.Fatal("mcp_status must be read-only and concurrency-safe")
	}
	status := callPlatform(t, mcpStatusTool, map[string]any{})
	if status.IsError || !strings.Contains(status.Flatten(), "zplatform-mcp") {
		t.Fatalf("status: %+v", status)
	}
	if res := callPlatform(t, s.toolUpdateMCP(), map[string]any{"name": "x", "transport": "stdio"}); !res.IsError {
		t.Fatal("update without id accepted")
	}
}
