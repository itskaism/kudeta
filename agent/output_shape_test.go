// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

func TestOutputShape_SpillsAndPreservesHeadSignalTailAndFence(t *testing.T) {
	workDir := t.TempDir()
	var lines []string
	lines = append(lines, "START-HEADER-LINE-1")
	for range 400 {
		lines = append(lines, "routine noise payload line "+strings.Repeat("x", 80))
	}
	lines = append(lines, "HTTP/1.1 500 Internal Server Error: SQL syntax near 'admin'")
	for range 400 {
		lines = append(lines, "trailing routine line "+strings.Repeat("y", 80))
	}

	lines = append(lines, "FINAL-SUMMARY-EXIT-LINE")
	raw := strings.Join(lines, "\n")

	tool := fenceUntrusted(stubTool{name: "WebFetch", res: actool.Result{Content: []llm.ContentBlock{llm.TextBlock(raw)}}})
	res, err := tool.Call(t.Context(), nil, &actool.ToolContext{WorkingDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	got := res.Content[0].Text
	if len(got) >= 30000 {
		t.Fatalf("shaped fenced output exceeded Norma 30KB cliff: %d bytes", len(got))
	}
	if !strings.HasPrefix(got, untrustedOpen) || !strings.HasSuffix(got, untrustedClose) {
		t.Fatalf("missing untrusted fence boundaries: len=%d", len(got))
	}
	for _, want := range []string{
		"START-HEADER-LINE-1",
		"[L402] HTTP/1.1 500 Internal Server Error: SQL syntax near 'admin'",
		"FINAL-SUMMARY-EXIT-LINE",
		".kudeta-artifacts/",
		"truncated",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("shaped output missing %q\n---\n%s", want, got)
		}
	}

	entries, err := os.ReadDir(filepath.Join(workDir, artifactDirName))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 spilled artifact, got err=%v entries=%d", err, len(entries))
	}
	spilled, err := os.ReadFile(filepath.Join(workDir, artifactDirName, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if string(spilled) != raw {
		t.Fatalf("spilled artifact mismatch: got %d bytes want %d", len(spilled), len(raw))
	}
	sum := sha256.Sum256(spilled)
	if !strings.Contains(got, hex.EncodeToString(sum[:])[:16]) {
		t.Fatalf("shaped output missing artifact sha256 prefix")
	}
}

func TestOutputShape_PreservesStructuredJobJSON(t *testing.T) {
	payload := `{"job_id":"job-1","status":"completed","output":"` + strings.Repeat("a", 22000) + `"}`
	tool := fenceUntrusted(stubTool{name: "Bash", res: actool.Result{Content: []llm.ContentBlock{llm.TextBlock(payload)}}})
	res, err := tool.Call(t.Context(), nil, &actool.ToolContext{WorkingDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	got := res.Content[0].Text
	if !strings.Contains(got, payload) {
		t.Fatalf("structured execution job JSON was modified by text shaper")
	}
}

func TestOutputShape_RefusesSymlinkArtifactDir(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workDir, artifactDirName)); err != nil {
		t.Fatal(err)
	}
	raw := strings.Repeat("noise line\n", 4000)
	tool := fenceUntrusted(stubTool{name: "WebFetch", res: actool.Result{Content: []llm.ContentBlock{llm.TextBlock(raw)}}})
	res, err := tool.Call(t.Context(), nil, &actool.ToolContext{WorkingDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content[0].Text) >= 30000 {
		t.Fatalf("output not bounded on symlink rejection: %d", len(res.Content[0].Text))
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("artifact leaked through symlink into outside directory: %d files", len(entries))
	}
}

func TestUntrusted_ClassifiesRegisteredExternalTool(t *testing.T) {
	RegisterExternalTool("custom_http_probe", "http")
	t.Cleanup(func() { externalToolKinds.Delete(executionName("custom_http_probe")) })
	if !isUntrustedTool("custom_http_probe") {
		t.Fatal("registered external tool was not classified as untrusted")
	}
	out := callFenced(t, stubTool{name: "custom_http_probe", res: actool.Result{Content: []llm.ContentBlock{llm.TextBlock("target body")}}})
	if !strings.Contains(out.Content[0].Text, untrustedOpen) {
		t.Fatalf("registered external tool output not fenced: %q", out.Content[0].Text)
	}
}
