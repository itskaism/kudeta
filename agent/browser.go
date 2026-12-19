// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/mcp"
	actool "github.com/Autumn-27/norma/tool"
)

const browserSandboxPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// BrowserDiscoveryClient inspects a browser stdio MCP server inside an offline
// bubblewrap executor namespace with a cleared environment. Callers must Close.
type BrowserDiscoveryClient struct {
	client *mcp.Client
	dir    string
}

func (c *BrowserDiscoveryClient) Tools(ctx context.Context) ([]actool.CoreTool, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("browser discovery client is closed")
	}
	return c.client.Tools(ctx)
}

func (c *BrowserDiscoveryClient) Close() error {
	if c == nil {
		return nil
	}
	var err error
	if c.client != nil {
		err = c.client.Close()
		c.client = nil
	}
	if c.dir != "" {
		_ = os.RemoveAll(c.dir)
		c.dir = ""
	}
	return err
}

// OpenIsolatedBrowserDiscovery starts a browser stdio MCP server strictly
// inside the offline bubblewrap executor shell with host environment variables
// stripped via `env -i`. It fails closed if the executor shell is missing.
func OpenIsolatedBrowserDiscovery(ctx context.Context, command string, args []string, env map[string]string) (*BrowserDiscoveryClient, error) {
	if strings.TrimSpace(command) == "" {
		return nil, errors.New("browser discovery requires an MCP command")
	}
	shell := executionShellPath()
	info, err := os.Stat(shell)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return nil, errors.New("isolated browser discovery requires the trusted executor shell")
	}
	tmpDir, err := os.MkdirTemp("", "kudeta-browser-discover-")
	if err != nil {
		return nil, errors.New("cannot create isolated browser discovery directory")
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, errors.New("cannot secure isolated browser discovery directory")
	}
	output := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(output, 0o700); err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, errors.New("cannot create browser discovery output directory")
	}
	sandboxEnv := map[string]string{
		"KUDETA_EXECUTOR_OFFLINE": "1",
		"KUDETA_EXECUTOR_BROWSER": "1",
		"HOME":                    filepath.Join(tmpDir, "home"),
		"OPSEC_HOME":              filepath.Join(tmpDir, "opsec"),
		"TMPDIR":                  filepath.Join(tmpDir, "tmp"),
	}
	envArgs := isolatedEnvArgs(tmpDir, sandboxEnv, env)
	envArgs = append(envArgs, shell, "-c", browserDiscoverLaunch, "kudeta-browser-discover", command)
	envArgs = append(envArgs, browserArguments(args)...)
	envArgs = append(envArgs, "--isolated", "--sandbox", "--output-dir", output, "--block-service-workers", "--no-webmcp", "--image-responses", "omit")

	discoverCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		discoverCtx, cancel = context.WithTimeout(ctx, 45*time.Second)
	}
	if cancel != nil {
		defer cancel()
	}
	client, err := mcp.NewStdioClient(discoverCtx, "browser", "/usr/bin/env", nil, envArgs...)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, errors.New("isolated browser discovery startup failed")
	}
	return &BrowserDiscoveryClient{client: client, dir: tmpDir}, nil
}

// DiscoverBrowserTools fetches tool schemas from an isolated offline browser
// MCP process and closes the sandbox before returning.
func DiscoverBrowserTools(ctx context.Context, command string, args []string, env map[string]string) ([]actool.CoreTool, error) {
	cl, err := OpenIsolatedBrowserDiscovery(ctx, command, args, env)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	return cl.Tools(ctx)
}

func isolatedEnvArgs(workDir string, sandboxEnv, browserEnv map[string]string) []string {
	merged := map[string]string{"PATH": browserSandboxPATH}
	for k, v := range sandboxEnv {
		if v != "" {
			merged[k] = v
		}
	}
	for _, key := range []string{"LANG", "LC_ALL", "TZ"} {
		if value := browserEnv[key]; value != "" {
			merged[key] = value
		}
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, 3+len(keys))
	out = append(out, "-i", "-C", workDir)
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

type browserSession struct {
	mu      sync.Mutex
	state   *executionState
	command string
	args    []string
	env     map[string]string
	client  *mcp.Client
	tools   map[string]actool.CoreTool
	closed  bool
}

type isolatedBrowserTool struct {
	actool.CoreTool
	browser *browserSession
}

// IsolateBrowserTools retains discovered schemas but never calls their host
// handlers. The first action opens a separate, scoped executor and MCP process;
// all tools and tabs from this run share it until assembly cleanup.
func IsolateBrowserTools(ctx context.Context, tools []actool.CoreTool, command string, args []string, env map[string]string) []actool.CoreTool {
	browser := &browserSession{
		state:   &executionState{ctx: ctx, info: RunInfoFrom(ctx)},
		command: command, args: append([]string(nil), args...), env: env,
	}
	out := make([]actool.CoreTool, len(tools))
	for i, tool := range tools {
		out[i] = &isolatedBrowserTool{CoreTool: tool, browser: browser}
	}
	return out
}

func (t *isolatedBrowserTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	b := t.browser
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return actool.Errorf("browser session is closed"), nil
	}
	session, err := b.state.get(tc)
	if err != nil {
		return actool.Errorf("KUDETA browser: " + err.Error()), nil
	}
	if b.client == nil {
		if err := b.start(tc, session); err != nil {
			b.closeLocked()
			return actool.Errorf("KUDETA browser: " + err.Error()), nil
		}
	}
	tool, ok := b.tools[t.CoreTool.Name()]
	if !ok {
		return actool.Errorf("the isolated browser does not provide this tool"), nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	result, err := tool.Call(callCtx, in, tc)
	if callCtx.Err() != nil {
		b.closeLocked()
		return actool.Errorf("browser action was cancelled or timed out; this run's browser and tabs have been closed"), nil
	}
	return result, err
}

func (t *isolatedBrowserTool) closeNetwork() {
	t.browser.mu.Lock()
	defer t.browser.mu.Unlock()
	t.browser.closeLocked()
}

func (b *browserSession) closeLocked() {
	if b.closed {
		return
	}
	b.closed = true
	if b.client != nil {
		_ = b.client.Close()
	}
	b.state.close()
}

func (b *browserSession) start(tc *actool.ToolContext, session *ExecutionSession) error {
	copyTC := *tc
	copyTC.Env = append(append([]string(nil), tc.Env...), session.Environment()...)
	if err := RequireExecutorShell(&copyTC); err != nil {
		return err
	}
	if b.command == "" || session.CACert == "" || session.ProxyURL == "" {
		return errors.New("the browser command and approved gateway are required")
	}
	// Keep evidence outside the ephemeral profile, which is deleted on close.
	output := filepath.Join(tc.WorkingDir, "browser-"+strings.TrimPrefix(filepath.Base(session.StateDir), ".executor-"))
	if err := os.MkdirAll(output, 0o700); err != nil {
		return errors.New("cannot create browser evidence directory")
	}
	sandboxEnv := map[string]string{"KUDETA_EXECUTOR_BROWSER": "1"}
	for _, pair := range session.Environment() {
		key, value, _ := strings.Cut(pair, "=")
		sandboxEnv[key] = value
	}
	args := isolatedEnvArgs(tc.WorkingDir, sandboxEnv, b.env)
	args = append(args, "/usr/local/opsec/bin/bash", "-c", browserLaunch, "kudeta-browser", b.command)
	args = append(args, browserArguments(b.args)...)
	args = append(args, "--isolated", "--sandbox", "--proxy-server", session.ProxyURL, "--output-dir", output, "--block-service-workers", "--no-webmcp", "--image-responses", "omit")
	ctx, cancel := context.WithTimeout(b.state.ctx, 45*time.Second)
	defer cancel()
	client, err := mcp.NewStdioClient(ctx, "browser", "/usr/bin/env", nil, args...)
	if err != nil {
		return errors.New("isolated browser startup failed; verify the installed MCP, Chromium, certutil and executor configuration")
	}
	tools, err := client.Tools(ctx)
	if err != nil {
		_ = client.Close()
		return errors.New("isolated browser tool discovery failed")
	}
	b.client = client
	b.tools = make(map[string]actool.CoreTool, len(tools))
	for _, tool := range tools {
		b.tools[tool.Name()] = tool
	}
	return nil
}

// The namespace has no external interface. Chromium trusts only the added
// per-run gateway CA; the gateway still verifies the actual origin's TLS.
// Use the namespace's private /tmp: deep workspace paths exceed the kernel's
// Unix-socket path limit for Chromium's SingletonSocket.
const browserDiscoverLaunch = `export TMPDIR=/tmp
exec "$@"`

const browserLaunch = `export TMPDIR=/tmp
mkdir -p "$HOME/.pki/nssdb" &&
certutil -N --empty-password -d "sql:$HOME/.pki/nssdb" &&
certutil -A -d "sql:$HOME/.pki/nssdb" -n kudeta-egress -t 'C,,' -i "$KUDETA_EGRESS_CA" &&
exec "$@"`


func browserArguments(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		name, _, inline := strings.Cut(args[i], "=")
		switch name {
		case "--proxy-server", "--proxy-bypass", "--user-data-dir", "--output-dir":
			if !inline && i+1 < len(args) {
				i++
			}
		default:
			out = append(out, args[i])
		}
	}
	return out
}
