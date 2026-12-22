// SPDX-License-Identifier: AGPL-3.0-or-later

package workspacepath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveWorkspacePathBlocksDanglingSymlinkEscape(t *testing.T) {
	outer := t.TempDir()
	work := filepath.Join(outer, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}

	// Dangling symlink pointing to a non-existent file outside the workspace.
	dangling := filepath.Join(work, "escape.txt")
	if err := os.Symlink(filepath.Join(outer, "outside-new.txt"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveWorkspacePath(work, dangling); err == nil {
		t.Fatal("dangling symlink pointing outside workspace must be rejected")
	}

	// Dangling directory symlink with nested tail path.
	danglingDir := filepath.Join(work, "escape-dir")
	if err := os.Symlink(filepath.Join(outer, "outside-dir"), danglingDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveWorkspacePath(work, filepath.Join(danglingDir, "sub", "file.txt")); err == nil {
		t.Fatal("nested path through dangling directory symlink outside workspace must be rejected")
	}

	// Symlink loop must fail cleanly without hanging.
	loopA := filepath.Join(work, "loop-a")
	loopB := filepath.Join(work, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveWorkspacePath(work, loopA); err == nil {
		t.Fatal("symlink loop must be rejected")
	}

	// Dangling symlink pointing inside the workspace remains allowed.
	insideLink := filepath.Join(work, "alias.txt")
	if err := os.Symlink(filepath.Join(work, "new-inside.txt"), insideLink); err != nil {
		t.Fatal(err)
	}
	_, resolved, err := ResolveWorkspacePath(work, insideLink)
	if err != nil {
		t.Fatalf("in-workspace dangling symlink should resolve cleanly: %v", err)
	}
	want := filepath.Join(work, "new-inside.txt")
	if resolved != want {
		t.Fatalf("resolved = %q, want %q", resolved, want)
	}
}
