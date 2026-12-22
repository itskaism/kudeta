// SPDX-License-Identifier: AGPL-3.0-or-later
// Workspace fence for the built-in file tools.
//
// The shell is boxed into a mount namespace that exposes one engagement
// workspace, but the SDK file tools would otherwise run in the control-plane
// process and could reach /app/data (secret.key, jwt.key, .env), another task's
// files or any absolute path. Every file tool is therefore wrapped: the path is
// resolved against ToolContext.WorkingDir with symlinks canonicalized, then the
// actual I/O runs in the kudeta-files helper inside a private namespace and is
// refused unless it stays inside that workspace.
//
// Bash is deliberately not wrapped; it carries its own namespace fence and a
// working directory that need not exist on the host side.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/workspacepath"
)

// workspacePathArg classifies a file tool's path parameter.
type workspacePathArg struct {
	op       string
	key      string
	required bool
	glob     bool
}

// workspaceFileTools maps canonical SDK file-tool names to their path argument.
// Aliases are expanded at init so a drifted lowercase call is fenced too.
var workspaceFileTools = func() map[string]workspacePathArg {
	canonical := map[string]workspacePathArg{
		"Read":      {op: "Read", key: "file_path", required: true},
		"Write":     {op: "Write", key: "file_path", required: true},
		"Edit":      {op: "Edit", key: "file_path", required: true},
		"MultiEdit": {op: "MultiEdit", key: "file_path", required: true},
		"LS":        {op: "LS", key: "path"},
		"Glob":      {op: "Glob", key: "path", glob: true},
		"Grep":      {op: "Grep", key: "path"},
	}
	out := make(map[string]workspacePathArg, len(canonical)*3)
	for name, arg := range canonical {
		out[name] = arg
		for _, alias := range toolAliasNames(name) {
			out[alias] = arg
		}
	}
	return out
}()

// guardWorkspace fences one tool when it is a built-in file tool.
func guardWorkspace(t actool.CoreTool) actool.CoreTool {
	arg, ok := workspaceFileTools[t.Name()]
	if !ok {
		return t
	}
	return &workspaceGuardTool{CoreTool: t, arg: arg}
}

type workspaceGuardTool struct {
	actool.CoreTool
	arg workspacePathArg
}

func (g *workspaceGuardTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	fixed, err := fenceWorkspaceInput(g.Name(), in, tc, g.arg)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return callFilesHelper(ctx, g.arg.op, fixed, tc)
}

// fenceWorkspaceInput validates and rewrites the path argument of one call.
// The returned JSON always carries an absolute canonical path, so the helper
// cannot re-interpret it relative to an ambient cwd.
func fenceWorkspaceInput(tool string, in json.RawMessage, tc *actool.ToolContext, arg workspacePathArg) (json.RawMessage, error) {
	if tc == nil || strings.TrimSpace(tc.WorkingDir) == "" {
		return nil, fmt.Errorf("workspace fence: %s needs a working directory, but none is set", tool)
	}
	work, _, err := workspacepath.ResolveWorkspacePath(tc.WorkingDir, tc.WorkingDir)
	if err != nil {
		return nil, fmt.Errorf("workspace fence: working directory %s is unavailable: %v", tc.WorkingDir, err)
	}

	fields := map[string]json.RawMessage{}
	if len(in) > 0 && string(in) != "null" {
		if err := json.Unmarshal(in, &fields); err != nil {
			return nil, fmt.Errorf("workspace fence: %s arguments: %v", tool, err)
		}
	}

	raw, err := extractCanonicalStringField(fields, arg.key, arg.required)
	if err != nil {
		return nil, fmt.Errorf("workspace fence: %s: %v", tool, err)
	}

	// Glob takes a pattern as its primary argument. An absolute pattern carries
	// its own search root; split the non-meta prefix off so the walk starts there
	// and the containment check sees the real directory.
	if arg.glob {
		pattern, perr := extractCanonicalStringField(fields, "pattern", false)
		if perr != nil {
			return nil, fmt.Errorf("workspace fence: %s: %v", tool, perr)
		}
		if filepath.IsAbs(pattern) {
			root, rest := splitAbsGlob(pattern)
			if rest != "" {
				raw = root
				fields["pattern"], _ = json.Marshal(rest)
			}
		}
	}

	if raw == "" {
		if arg.required {
			return nil, fmt.Errorf("workspace fence: %s needs %s", tool, arg.key)
		}
		raw = work
	}

	_, target, err := workspacepath.ResolveWorkspacePath(work, raw)
	if err != nil {
		return nil, fmt.Errorf("workspace fence: %s %q: %v", tool, raw, err)
	}
	fields[arg.key], _ = json.Marshal(target)
	return json.Marshal(fields)
}

// extractCanonicalStringField looks up key case-insensitively so Go's
// case-insensitive struct unmarshaling cannot be abused via "File_Path"/"PATH".
// Duplicate case variants or non-string values fail closed, and any matched
// non-canonical key is removed so the caller rewrites only the canonical key.
func extractCanonicalStringField(fields map[string]json.RawMessage, canonical string, required bool) (string, error) {
	var matchedKey string
	var matchedVal json.RawMessage
	for k, v := range fields {
		if !strings.EqualFold(k, canonical) {
			continue
		}
		if matchedKey != "" {
			return "", fmt.Errorf("duplicate %s argument (%q and %q)", canonical, matchedKey, k)
		}
		matchedKey = k
		matchedVal = v
	}
	if matchedKey == "" {
		return "", nil
	}
	if matchedKey != canonical {
		delete(fields, matchedKey)
	}
	trimmed := strings.TrimSpace(string(matchedVal))
	if trimmed == "" || trimmed == "null" {
		if required {
			return "", fmt.Errorf("%s must be a non-empty string", canonical)
		}
		return "", nil
	}
	var out string
	if err := json.Unmarshal(matchedVal, &out); err != nil {
		return "", fmt.Errorf("%s must be a string", canonical)
	}
	return strings.TrimSpace(out), nil
}

// splitAbsGlob separates an absolute glob into its deepest non-meta directory
// prefix and the remaining pattern. Without a usable prefix the original
// pattern is returned as the pattern and the root stays ".".
func splitAbsGlob(pattern string) (root, rest string) {
	parts := strings.Split(filepath.ToSlash(pattern), "/")
	const meta = "*?["
	cut := 0
	for cut < len(parts) && !strings.ContainsAny(parts[cut], meta) {
		cut++
	}
	if cut == 0 {
		return "", pattern
	}
	root = filepath.Clean("/" + strings.TrimPrefix(strings.Join(parts[:cut], "/"), "/"))
	if cut == len(parts) {
		return filepath.Dir(root), filepath.Base(root)
	}
	rest = strings.Join(parts[cut:], "/")
	return root, rest
}
