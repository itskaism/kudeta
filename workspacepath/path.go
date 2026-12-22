// SPDX-License-Identifier: AGPL-3.0-or-later
// Package workspacepath shares canonical path authorization between the control
// plane and the isolated file helper. Actual I/O still needs a kernel boundary.
package workspacepath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// protectedDataNames are control-plane entries directly below the data root.
// They stay denied when a workspace is the data root itself (or a task/session
// directory, where they are outside the working dir anyway).
var protectedDataNames = map[string]bool{
	"secret.key":    true,
	"jwt.key":       true,
	".env":          true,
	"kudeta.db":     true,
	"kudeta.db-wal": true,
	"kudeta.db-shm": true,
	"config.json":   true,
	".opsec":        true,
	".run":          true,
	"tasks":         true,
	"sessions":      true,
	"transcripts":   true,
	"archives":      true,
}

// ResolveWorkspacePath canonicalizes a workspace and a target, following every
// symlink, and requires the target to stay inside the workspace. It is exported
// for the executor file helper, which repeats the check under openat2.
func ResolveWorkspacePath(work, target string) (resolvedWork, resolvedTarget string, err error) {
	if strings.TrimSpace(work) == "" {
		return "", "", errors.New("a working directory is required")
	}
	workAbs := work
	if !filepath.IsAbs(workAbs) {
		workAbs, err = filepath.Abs(workAbs)
		if err != nil {
			return "", "", fmt.Errorf("working directory %s: %v", work, err)
		}
	}
	resolvedWork, err = resolveExisting(workAbs)
	if err != nil {
		return "", "", fmt.Errorf("working directory %s is unavailable: %v", work, err)
	}
	if info, statErr := os.Stat(resolvedWork); statErr != nil || !info.IsDir() {
		return "", "", fmt.Errorf("working directory %s is unavailable", work)
	}
	if resolvedWork == string(filepath.Separator) {
		return "", "", fmt.Errorf("refusing root working directory")
	}
	resolvedTarget, err = resolveInWorkspace(resolvedWork, target)
	if err != nil {
		return "", "", err
	}
	return resolvedWork, resolvedTarget, nil
}

// resolveInWorkspace canonicalizes target and requires it to be work itself or
// a descendant. Symlinks are followed in every existing component, including a
// symlinked final component, so a link planted inside the workspace cannot
// smuggle an outside file through.
func resolveInWorkspace(work, target string) (string, error) {
	abs := target
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(work, target)
	}
	abs = filepath.Clean(abs)

	resolved, err := resolveExisting(abs)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(work, resolved)
	if err != nil {
		return "", fmt.Errorf("outside workspace %s", work)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("outside workspace %s", work)
	}
	if protectedControlPath(work, resolved) {
		return "", fmt.Errorf("protected control-plane path")
	}
	return resolved, nil
}

// resolveExisting resolves symlinks in every component that exists and appends
// the still-missing tail, so Write can create a new nested file while a
// symlinked ancestor or dangling symlink is still honoured.
func resolveExisting(path string) (string, error) {
	return resolveExistingDepth(path, 0)
}

const maxSymlinkHops = 40

func resolveExistingDepth(path string, depth int) (string, error) {
	if depth > maxSymlinkHops {
		return "", errors.New("too many symbolic link levels")
	}
	cur := filepath.Clean(path)
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			return "", err
		}
		// Detect dangling symlinks: EvalSymlinks reports ErrNotExist when the
		// symlink itself exists but its target does not. Follow it explicitly so
		// Write cannot create a file outside the workspace through a dangling link.
		if fi, lerr := os.Lstat(cur); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			linkTarget, rerr := os.Readlink(cur)
			if rerr != nil {
				return "", rerr
			}
			if !filepath.IsAbs(linkTarget) {
				linkTarget = filepath.Join(filepath.Dir(cur), linkTarget)
			}
			for i := len(tail) - 1; i >= 0; i-- {
				linkTarget = filepath.Join(linkTarget, tail[i])
			}
			return resolveExistingDepth(linkTarget, depth+1)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// protectedControlPath denies the data root's own bookkeeping entries when the
// workspace is the data root (or another shallow path below it). A file the
// agent created inside its own workspace is unaffected.
func protectedControlPath(work, target string) bool {
	root := dataRootOf(work)
	if root == "" || !within(root, target) {
		return false
	}
	if within(work, target) {
		// Inside the workspace: only a workspace that *is* the data root has
		// protected children (secret.key, tasks/, transcripts/, ...).
		if work != root {
			return false
		}
		rel, _ := filepath.Rel(root, target)
		if rel == "." {
			return false
		}
		return protectedDataNames[strings.SplitN(rel, string(filepath.Separator), 2)[0]]
	}
	// Another task/session/control subtree below the same data root.
	return true
}

// dataRootOf finds the data directory above a task or session workspace.
func dataRootOf(work string) string {
	clean := filepath.Clean(work)
	for _, marker := range []string{"/tasks/", "/sessions/"} {
		if i := strings.Index(clean, marker); i > 0 {
			return clean[:i]
		}
	}
	if clean == "/app/data" || strings.HasPrefix(clean, "/app/data"+string(filepath.Separator)) {
		return "/app/data"
	}
	// A data root is recognised by its child trees even when the workspace is
	// the root itself.
	for _, child := range []string{"tasks", "sessions"} {
		if info, err := os.Stat(filepath.Join(clean, child)); err == nil && info.IsDir() {
			return clean
		}
	}
	return ""
}

func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
