// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"
	"path/filepath"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestFenceWorkspaceInputCaseInsensitiveAndFailClosed(t *testing.T) {
	work := t.TempDir()
	tc := &actool.ToolContext{WorkingDir: work}

	// Mixed-case key pointing outside workspace must be caught and rejected.
	if _, err := fenceWorkspaceInput("Read", json.RawMessage(`{"File_Path":"/etc/passwd"}`), tc, workspaceFileTools["Read"]); err == nil {
		t.Fatal("mixed-case File_Path escaping workspace was admitted")
	}
	if _, err := fenceWorkspaceInput("LS", json.RawMessage(`{"PATH":"/etc"}`), tc, workspaceFileTools["LS"]); err == nil {
		t.Fatal("uppercase PATH escaping workspace was admitted")
	}

	// Duplicate case variants must fail closed.
	if _, err := fenceWorkspaceInput("Read", json.RawMessage(`{"file_path":"ok.txt","File_Path":"/etc/passwd"}`), tc, workspaceFileTools["Read"]); err == nil {
		t.Fatal("duplicate case-variant path keys were admitted")
	}

	// Non-string path argument must fail closed.
	if _, err := fenceWorkspaceInput("Read", json.RawMessage(`{"file_path":123}`), tc, workspaceFileTools["Read"]); err == nil {
		t.Fatal("non-string file_path was admitted")
	}

	// Mixed-case valid in-workspace path is canonicalized to lowercase key.
	out, err := fenceWorkspaceInput("Write", json.RawMessage(`{"File_Path":"notes.txt","content":"hi"}`), tc, workspaceFileTools["Write"])
	if err != nil {
		t.Fatalf("valid mixed-case in-workspace Write failed: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	if _, hasOld := fields["File_Path"]; hasOld {
		t.Fatalf("non-canonical File_Path key remained in output: %v", fields)
	}
	want := filepath.Join(work, "notes.txt")
	if got, _ := fields["file_path"].(string); got != want {
		t.Fatalf("file_path = %q, want %q", got, want)
	}
}
