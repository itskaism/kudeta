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

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/mcp"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

const (
	browserSandboxPATH          = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	defaultBrowserActionTimeout = 90 * time.Second
)

// CachedToolSchema holds a persisted MCP tool schema loaded from PostgreSQL.
type CachedToolSchema struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// CachedBrowserToolStubs builds lightweight schema-only tools from persisted
// MCP definitions. Stubs fail closed if invoked directly and must always be
// wrapped via IsolateBrowserTools / IsolateBrowserToolsNamed before exposure.
func CachedBrowserToolStubs(tools []CachedToolSchema) []actool.CoreTool {
	out := make([]actool.CoreTool, 0, len(tools))
	for _, item := range tools {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		var schema map[string]any
		if len(item.InputSchema) > 0 {
			_ = json.Unmarshal(item.InputSchema, &schema)
		}
		if len(schema) == 0 {
			schema = map[string]any{"type": "object"}
		}
		out = append(out, actool.Build(actool.Spec{
			Name:        name,
			Description: item.Description,
			Schema:      schema,
			Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
				return permission.AskUser("call MCP tool " + name + "?")
			},
			Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
				return actool.Errorf("KUDETA platform control: cached browser tool stub cannot execute without the isolated browser wrapper"), nil
			},
		}))
	}
	return out
}

func normalizeBrowserServerName(serverName, command string, args []string) string {
	if name := strings.TrimSpace(serverName); name != "" {
		return name
	}
	if isNodriverCommand(command, args) {
		return "nodriver"
	}
	return "browser"
}

func isNodriverCommand(command string, args []string) bool {
	if strings.Contains(strings.ToLower(command), "nodriver") {
		return true
	}
	for _, a := range args {
		if strings.Contains(strings.ToLower(a), "nodriver") {
			return true
		}
	}
	return false
}

func isNodriverBrowser(serverName, command string, args []string) bool {
	return strings.EqualFold(strings.TrimSpace(serverName), "nodriver") || isNodriverCommand(command, args)
}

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
	return OpenIsolatedBrowserDiscoveryNamed(ctx, "", command, args, env)
}

// OpenIsolatedBrowserDiscoveryNamed starts a named browser stdio MCP server
// ("browser" for playwright-mcp or "nodriver" for nodriver-mcp) inside the
// offline bubblewrap executor shell with host environment variables stripped.
func OpenIsolatedBrowserDiscoveryNamed(ctx context.Context, serverName, command string, args []string, env map[string]string) (*BrowserDiscoveryClient, error) {
	if strings.TrimSpace(command) == "" {
		return nil, errors.New("browser discovery requires an MCP command")
	}
	if strings.Contains(command, "=") {
		return nil, errors.New("invalid browser MCP command")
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
	resolvedServer := normalizeBrowserServerName(serverName, command, args)
	nodriver := isNodriverBrowser(resolvedServer, command, args)
	sandboxEnv := map[string]string{
		"KUDETA_EXECUTOR_OFFLINE":    "1",
		"KUDETA_EXECUTOR_BROWSER":    "1",
		"KUDETA_BROWSER_OUTPUT_DIR":  output,
		"HOME":                       filepath.Join(tmpDir, "home"),
		"OPSEC_HOME":                 filepath.Join(tmpDir, "opsec"),
		"TMPDIR":                     filepath.Join(tmpDir, "tmp"),
	}
	envArgs := isolatedEnvArgs(tmpDir, sandboxEnv, env, nodriver)
	envArgs = append(envArgs, shell, "-c", browserDiscoverLaunch, "kudeta-browser-discover")
	if nodriver {
		envArgs = append(envArgs, nodriverInnerEnvArgs(sandboxEnv, env)...)
		envArgs = append(envArgs, command)
		envArgs = append(envArgs, browserArguments(args)...)
	} else {
		envArgs = append(envArgs, command)
		envArgs = append(envArgs, browserArguments(args)...)
		envArgs = append(envArgs, "--isolated", "--sandbox", "--output-dir", output, "--block-service-workers", "--no-webmcp", "--image-responses", "omit")
	}

	discoverCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		discoverCtx, cancel = context.WithTimeout(ctx, 45*time.Second)
	}
	if cancel != nil {
		defer cancel()
	}
	client, err := mcp.NewStdioClient(discoverCtx, resolvedServer, "/usr/bin/env", nil, envArgs...)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, errors.New("isolated browser discovery startup failed")
	}
	return &BrowserDiscoveryClient{client: client, dir: tmpDir}, nil
}

// DiscoverBrowserTools fetches tool schemas from an isolated offline browser
// MCP process and closes the sandbox before returning.
func DiscoverBrowserTools(ctx context.Context, command string, args []string, env map[string]string) ([]actool.CoreTool, error) {
	return DiscoverBrowserToolsNamed(ctx, "", command, args, env)
}

// DiscoverBrowserToolsNamed fetches tool schemas from a named isolated offline
// browser MCP process ("browser" or "nodriver") and closes the sandbox.
func DiscoverBrowserToolsNamed(ctx context.Context, serverName, command string, args []string, env map[string]string) ([]actool.CoreTool, error) {
	cl, err := OpenIsolatedBrowserDiscoveryNamed(ctx, serverName, command, args, env)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	return cl.Tools(ctx)
}

func isolatedEnvArgs(workDir string, sandboxEnv, browserEnv map[string]string, nodriver bool) []string {
	merged := map[string]string{"PATH": browserSandboxPATH}
	for k, v := range sandboxEnv {
		if v != "" {
			merged[k] = v
		}
	}
	allowKeys := []string{"LANG", "LC_ALL", "TZ"}
	if nodriver {
		allowKeys = append(allowKeys, "CHROME_PATH", "NODRIVER_PLATFORM", "NODRIVER_TZ", "NODRIVER_LOCALE")
	}
	for _, key := range allowKeys {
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

// nodriverInnerEnvArgs passes strictly allowlisted nodriver environment
// variables inside the bwrap namespace (since opsec-bash runs bwrap --clearenv).
func nodriverInnerEnvArgs(sandboxEnv, browserEnv map[string]string) []string {
	merged := map[string]string{}
	for _, key := range []string{"KUDETA_EGRESS_PROXY", "KUDETA_BROWSER_OUTPUT_DIR"} {
		if value := strings.TrimSpace(sandboxEnv[key]); value != "" {
			merged[key] = value
		}
	}
	for _, key := range []string{"CHROME_PATH", "NODRIVER_PLATFORM", "NODRIVER_TZ", "NODRIVER_LOCALE"} {
		if value := strings.TrimSpace(browserEnv[key]); value != "" {
			merged[key] = value
		}
	}
	if len(merged) == 0 {
		return nil
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, 1+len(keys))
	out = append(out, "/usr/bin/env")
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

type browserSession struct {
	mu            sync.Mutex
	state         *executionState
	sharedState   bool
	serverName    string
	command       string
	args          []string
	env           map[string]string
	client        *mcp.Client
	tools         map[string]actool.CoreTool
	closed        bool
	lastSnapURL     string
	lastSnapText    string
	actionTimeout   time.Duration
	roleSlotRelease func()
	startFn         func(tc *actool.ToolContext, session *ExecutionSession) error
}

func (b *browserSession) attachSharedState(state *executionState) {
	if b == nil || state == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.client != nil {
		return
	}
	b.state = state
	b.sharedState = true
}

type isolatedBrowserTool struct {
	actool.CoreTool
	browser *browserSession
}

// IsolateBrowserTools retains discovered schemas but never calls their host
// handlers. The first action opens a separate, scoped executor and MCP process;
// all tools and tabs from this run share it until assembly cleanup.
func IsolateBrowserTools(ctx context.Context, tools []actool.CoreTool, command string, args []string, env map[string]string) []actool.CoreTool {
	return IsolateBrowserToolsNamed(ctx, "", tools, command, args, env)
}

// IsolateBrowserToolsNamed wraps discovered or cached schemas for a named
// isolated browser MCP server ("browser" or "nodriver").
func IsolateBrowserToolsNamed(ctx context.Context, serverName string, tools []actool.CoreTool, command string, args []string, env map[string]string) []actool.CoreTool {
	var state *executionState
	shared := false
	if run := lifecycleFrom(ctx); run != nil && run.execution != nil {
		state = run.execution
		shared = true
	} else {
		state = &executionState{ctx: ctx, info: RunInfoFrom(ctx)}
	}
	browser := &browserSession{
		state:         state,
		sharedState:   shared,
		serverName:    normalizeBrowserServerName(serverName, command, args),
		command:       command,
		args:          append([]string(nil), args...),
		env:           env,
		actionTimeout: defaultBrowserActionTimeout,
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
	if !b.sharedState {
		if run := lifecycleFrom(ctx); run != nil && run.execution != nil {
			b.state = run.execution
			b.sharedState = true
		}
	}
	session, err := b.state.get(tc)
	if err != nil {
		return actool.Errorf("KUDETA browser: " + err.Error()), nil
	}
	if b.client == nil && len(b.tools) == 0 {
		agentKey := ""
		if b.state != nil {
			agentKey = b.state.info.AgentKey
		}
		if b.roleSlotRelease == nil {
			release, slotErr := acquireBrowserSlot(ctx, agentKey)
			if slotErr != nil {
				return actool.Errorf("KUDETA browser: waiting for browser slot: " + slotErr.Error()), nil
			}
			b.roleSlotRelease = release
		}
		start := b.start
		if b.startFn != nil {
			start = b.startFn
		}
		if err := start(tc, session); err != nil {
			b.closeLocked()
			return actool.Errorf("KUDETA browser: " + err.Error()), nil
		}
	}
	tool, ok := b.tools[t.CoreTool.Name()]
	if !ok {
		return actool.Errorf("the isolated browser does not provide this tool"), nil
	}
	timeout := b.actionTimeout
	if timeout <= 0 {
		timeout = defaultBrowserActionTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := tool.Call(callCtx, in, tc)
	if callCtx.Err() != nil {
		if ctx.Err() != nil {
			b.closeLocked()
			return actool.Errorf("browser action was cancelled; this run's browser and tabs have been closed"), nil
		}
		b.resetLocked()
		return actool.Errorf("browser action timed out; browser process was recycled and is ready for the next action"), nil
	}
	if err == nil && !result.IsError {
		result = b.postProcessResultLocked(t.CoreTool.Name(), result)
	}
	return result, err
}

func (b *browserSession) postProcessResultLocked(toolName string, result actool.Result) actool.Result {
	raw := resultText(result)
	if raw == "" {
		return result
	}
	updated := raw

	if _, _, _, hasYAML := extractYAMLBlock(updated); hasYAML {
		compacted := compactBrowserSnapshot(updated, defaultBrowserSnapshotMaxBytes)
		before, cYAML, after, ok := extractYAMLBlock(compacted)
		curURL := extractSnapshotURL(compacted)
		if ok && curURL != "" {
			if len(cYAML) >= minDiffSnapshotBytes && b.lastSnapURL == curURL && b.lastSnapText != "" {
				if delta, replaced := diffBrowserSnapshot(b.lastSnapURL, b.lastSnapText, curURL, cYAML); replaced {
					compacted = before + delta + after
				}
			}
			b.lastSnapURL = curURL
			b.lastSnapText = cYAML
		}
		updated = compacted
	}

	if isScreenshotBrowserTool(toolName) {
		updated = appendScreenshotInspectHint(updated)
	}

	if strings.HasSuffix(strings.ToLower(toolName), "browser_close") {
		b.lastSnapURL = ""
		b.lastSnapText = ""
	}

	if updated == raw {
		return result
	}
	replaced := false
	outContent := make([]llm.ContentBlock, len(result.Content))
	copy(outContent, result.Content)
	for i := range outContent {
		if outContent[i].Text != "" {
			if !replaced {
				outContent[i].Text = updated
				replaced = true
			} else {
				outContent[i].Text = ""
			}
		}
	}
	if !replaced {
		outContent = append(outContent, llm.TextBlock(updated))
	}
	result.Content = outContent
	return result
}

func (t *isolatedBrowserTool) closeNetwork() {
	t.browser.mu.Lock()
	defer t.browser.mu.Unlock()
	t.browser.closeLocked()
}

func (b *browserSession) resetLocked() {
	if b.client != nil {
		_ = b.client.Close()
		b.client = nil
	}
	if b.roleSlotRelease != nil {
		b.roleSlotRelease()
		b.roleSlotRelease = nil
	}
	b.tools = nil
	b.lastSnapURL = ""
	b.lastSnapText = ""
}

func (b *browserSession) closeLocked() {
	if b.closed {
		return
	}
	b.closed = true
	b.resetLocked()
	if !b.sharedState && b.state != nil {
		b.state.close()
	}
}

func (b *browserSession) start(tc *actool.ToolContext, session *ExecutionSession) error {
	copyTC := *tc
	copyTC.Env = append(append([]string(nil), tc.Env...), session.Environment()...)
	shell := executionShellPath()
	if strings.TrimSpace(os.Getenv("KUDETA_EXECUTOR_SHELL")) == "" {
		if err := RequireExecutorShell(&copyTC); err != nil {
			return err
		}
	} else {
		if tc == nil || tc.WorkingDir == "" {
			return errors.New("isolated workspace is required")
		}
		info, err := os.Stat(shell)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return errors.New("the trusted isolated shell is not installed")
		}
		if session.SocketPath == "" {
			return errors.New("an approved execution gateway is required")
		}
	}
	if b.command == "" || strings.Contains(b.command, "=") || session.CACert == "" || session.ProxyURL == "" {
		return errors.New("the browser command and approved gateway are required")
	}
	// Keep evidence outside the ephemeral profile, which is deleted on close.
	output := filepath.Join(tc.WorkingDir, "browser-"+strings.TrimPrefix(filepath.Base(session.StateDir), ".executor-"))
	if err := os.MkdirAll(output, 0o700); err != nil {
		return errors.New("cannot create browser evidence directory")
	}
	resolvedServer := normalizeBrowserServerName(b.serverName, b.command, b.args)
	nodriver := isNodriverBrowser(resolvedServer, b.command, b.args)
	sandboxEnv := map[string]string{
		"KUDETA_EXECUTOR_BROWSER":   "1",
		"KUDETA_EGRESS_PROXY":       session.ProxyURL,
		"KUDETA_BROWSER_OUTPUT_DIR": output,
	}
	for _, pair := range session.Environment() {
		key, value, _ := strings.Cut(pair, "=")
		sandboxEnv[key] = value
	}
	args := isolatedEnvArgs(tc.WorkingDir, sandboxEnv, b.env, nodriver)
	args = append(args, shell, "-c", browserLaunch, "kudeta-browser")
	if nodriver {
		args = append(args, nodriverInnerEnvArgs(sandboxEnv, b.env)...)
		args = append(args, b.command)
		args = append(args, browserArguments(b.args)...)
	} else {
		args = append(args, b.command)
		args = append(args, playwrightLaunchArgs(b.args, session.ProxyURL, output)...)
	}
	ctx, cancel := context.WithTimeout(b.state.ctx, 45*time.Second)
	defer cancel()
	client, err := mcp.NewStdioClient(ctx, resolvedServer, "/usr/bin/env", nil, args...)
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

func hasCustomUserAgentArg(args []string) bool {
	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
		if name == "--user-agent" {
			return true
		}
	}
	return false
}

func playwrightLaunchArgs(userArgs []string, proxyURL, outputDir string) []string {
	out := browserArguments(userArgs)
	if !hasCustomUserAgentArg(out) {
		out = append(out, "--user-agent", defaultBrowserUserAgent)
	}
	out = append(out,
		"--isolated", "--sandbox",
		"--proxy-server", proxyURL,
		"--output-dir", outputDir,
		"--block-service-workers", "--no-webmcp",
		"--image-responses", "omit",
	)
	return out
}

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
