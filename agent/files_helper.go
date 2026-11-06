// SPDX-License-Identifier: AGPL-3.0-or-later
// Client for the executor file helper.
//
// The workspace guard validates a path in the control-plane process, then the
// actual read/write runs in /usr/local/bin/kudeta-files inside a private
// bubblewrap mount namespace, spawned through the trusted executor shell in
// offline mode. The helper repeats containment with openat2(RESOLVE_BENEATH)
// and hands the tools /proc/self/fd descriptors, so a background shell swapping
// an intermediate symlink cannot race control-plane I/O outside the workspace.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/workspacepath"
)

const (
	defaultFilesHelper = "/usr/local/bin/kudeta-files"
	defaultExecShell   = "/usr/local/opsec/bin/bash"
	maxHelperResponse  = 8 << 20
)

type filesRequest struct {
	Op        string          `json:"op"`
	Workdir   string          `json:"workdir"`
	Input     json.RawMessage `json:"input"`
	MaxOutput int             `json:"max_output"`
	OutputDir string          `json:"output_dir"`
}

type filesResponse struct {
	Content *string `json:"content"`
	Error   *bool   `json:"is_error"`
}

func filesHelperPath() string {
	if p := strings.TrimSpace(os.Getenv("KUDETA_FILES_HELPER")); p != "" {
		return p
	}
	return defaultFilesHelper
}

func executionShellPath() string {
	if p := strings.TrimSpace(os.Getenv("KUDETA_EXECUTOR_SHELL")); p != "" {
		return p
	}
	return defaultExecShell
}

// callFilesHelper runs one allowlisted operation. Both executables are required;
// there is no in-process fallback.
func callFilesHelper(ctx context.Context, op string, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if tc == nil || strings.TrimSpace(tc.WorkingDir) == "" {
		return actool.Errorf("workspace fence: no working directory"), nil
	}
	work, _, err := workspacepath.ResolveWorkspacePath(tc.WorkingDir, tc.WorkingDir)
	if err != nil {
		return actool.Errorf(fmt.Sprintf("workspace fence: working directory %s is unavailable: %v", tc.WorkingDir, err)), nil
	}
	helper := filesHelperPath()
	if abs, err := filepath.Abs(helper); err == nil {
		helper = abs
	}
	if resolved, err := filepath.EvalSymlinks(helper); err == nil {
		helper = resolved
	}
	if info, err := os.Stat(helper); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper %s is unavailable", helper)), nil
	}
	shell := executionShellPath()
	if info, err := os.Stat(shell); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return actool.Errorf(fmt.Sprintf("workspace fence: executor shell %s is unavailable", shell)), nil
	}

	req := filesRequest{Op: op, Workdir: work, Input: input}
	if tc.MaxOutputChars > 0 {
		req.MaxOutput = tc.MaxOutputChars
	}
	if tc.OutputDir != "" {
		req.OutputDir = absoluteFrom(work, tc.OutputDir)
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return actool.Result{}, err
	}

	cmd := exec.CommandContext(ctx, shell, "-c", `exec "$1"`, "kudeta-files", helper)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), tc.Env...)
	cmd.Env = append(cmd.Env,
		"KUDETA_EXECUTOR_OFFLINE=1",
		"KUDETA_FILES_HELPER="+helper,
		"KUDETA_FILES_HELPER_REQUIRED=1",
	)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout cappedBuffer
	stdout.max = maxHelperResponse
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp filesResponse
	if decErr := json.Unmarshal(stdout.Bytes(), &resp); decErr != nil || resp.Content == nil || resp.Error == nil {
		detail := strings.TrimSpace(stderr.String())
		if runErr != nil {
			return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", runErr, detail)), nil
		}
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper returned invalid output: %v: %s", decErr, detail)), nil
	}
	if runErr != nil {
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", runErr, strings.TrimSpace(stderr.String()))), nil
	}
	out := actool.Text(*resp.Content)
	out.IsError = *resp.Error
	return out, nil
}

func absoluteFrom(dir, path string) string {
	if filepath.IsAbs(path) || dir == "" {
		return path
	}
	return filepath.Join(dir, path)
}

// cappedBuffer keeps at most max bytes while always reporting a full write.
type cappedBuffer struct {
	bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remain := b.max - b.Buffer.Len(); remain > 0 {
		if len(p) > remain {
			p = p[:remain]
		}
		_, _ = b.Buffer.Write(p)
	}
	return n, nil
}
