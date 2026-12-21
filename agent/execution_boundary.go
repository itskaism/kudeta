// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/egress"
)

// ExecutionSession contains only public gateway state, never provider, database,
// proxy credentials or private signing keys. Close must be idempotent.
type ExecutionSession struct {
	SocketPath string
	ProxyURL   string
	CACert     string
	RelayPath  string
	StateDir   string
	Transport  http.RoundTripper
	Close      func() error
}

// OpenExecutionBoundary is installed by the control plane. No hook means no
// external execution, not an unsandboxed compatibility mode.
var OpenExecutionBoundary func(context.Context, RunInfo, string) (*ExecutionSession, error)

// OpenPublicFetchBoundary is installed by the control plane for read-only
// HTTPS-only public WebFetch in unscoped chat when web_search is enabled.
var OpenPublicFetchBoundary func(ctx context.Context, info RunInfo) (http.RoundTripper, func() error, error)

var externalToolKinds sync.Map

// RegisterExternalTool identifies a DB-defined executor whose name is not an
// SDK name. The execution boundary survives catalog decorators and aliases.
func RegisterExternalTool(name, kind string) { externalToolKinds.Store(executionName(name), kind) }
func executionName(name string) string       { return strings.ReplaceAll(strings.ToLower(name), "_", "") }

type executionState struct {
	mu                 sync.Mutex
	ctx                context.Context
	info               RunInfo
	session            *ExecutionSession
	publicFetchAllowed bool
	publicTransport    http.RoundTripper
	publicClose        func() error
	cookieJar          *originCookieJar
	tasks              *actool.Manager
	jobs               *executionJobs
	filesDaemons       map[string]*filesDaemon
	backgroundAllowed  bool
	workdir            string
	closed             bool
}

func (s *executionState) get(tc *actool.ToolContext) (*ExecutionSession, error) {
	if tc == nil || strings.TrimSpace(tc.WorkingDir) == "" {
		return nil, errors.New("an isolated working directory is required")
	}
	dir, err := filepath.Abs(tc.WorkingDir)
	if err != nil {
		return nil, errors.New("invalid execution directory")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("execution session is closed")
	}
	if s.session != nil {
		if s.workdir != dir {
			return nil, errors.New("execution directory changed during this run")
		}
		return s.session, nil
	}
	if OpenExecutionBoundary == nil {
		return nil, errors.New("isolated executor is not configured")
	}
	session, err := OpenExecutionBoundary(s.ctx, s.info, dir)
	if err != nil {
		return nil, err
	}
	if session == nil || session.Transport == nil || session.SocketPath == "" || session.StateDir == "" {
		if session != nil && session.Close != nil {
			_ = session.Close()
		}
		return nil, errors.New("invalid isolated executor session")
	}
	s.session, s.workdir = session, dir
	return session, nil
}
func (s *executionState) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *executionState) getPublicFetch() (http.RoundTripper, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("execution session is closed")
	}
	if s.info.TaskID > 0 {
		return nil, errors.New("tasks must use the engagement execution gateway")
	}
	if !s.publicFetchAllowed {
		return nil, errors.New("external execution requires an authorized task; unscoped chat is offline")
	}
	if s.publicTransport != nil {
		return s.publicTransport, nil
	}
	if OpenPublicFetchBoundary == nil {
		return nil, errors.New("public web fetch is not configured")
	}
	tr, closeFn, err := OpenPublicFetchBoundary(s.ctx, s.info)
	if err != nil {
		return nil, err
	}
	if tr == nil {
		if closeFn != nil {
			_ = closeFn()
		}
		return nil, errors.New("invalid public fetch transport")
	}
	s.publicTransport = tr
	s.publicClose = closeFn
	return tr, nil
}

func (s *executionState) fetchJar() (*originCookieJar, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("execution session is closed")
	}
	if s.cookieJar == nil {
		s.cookieJar = newOriginCookieJar()
	}
	return s.cookieJar, nil
}

func (s *executionState) filesDaemon(work, helper, shell string, env []string) (*filesDaemon, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("execution session is closed")
	}
	if s.filesDaemons == nil {
		s.filesDaemons = map[string]*filesDaemon{}
	}
	if existing := s.filesDaemons[work]; existing != nil {
		if existing.helper == helper && existing.shell == shell {
			s.mu.Unlock()
			return existing, nil
		}
		// Executable path changed mid-run (for example in tests): swap cleanly.
		replacement := newFilesDaemon(work, helper, shell, env)
		s.filesDaemons[work] = replacement
		s.mu.Unlock()
		existing.close()
		return replacement, nil
	}
	d := newFilesDaemon(work, helper, shell, env)
	s.filesDaemons[work] = d
	s.mu.Unlock()
	return d, nil
}

func (s *executionState) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	jobs, tasks, session, publicClose, daemons := s.jobs, s.tasks, s.session, s.publicClose, s.filesDaemons
	s.publicTransport = nil
	s.publicClose = nil
	s.cookieJar = nil
	s.filesDaemons = nil
	s.mu.Unlock()
	for _, daemon := range daemons {
		daemon.close()
	}
	if jobs != nil {
		jobs.close()
	}
	if tasks != nil {
		tasks.Cleanup()
	}
	if publicClose != nil {
		_ = publicClose()
	}
	if session != nil && session.Close != nil {
		_ = session.Close()
	}
}

func applyExecutionBoundary(ctx context.Context, tools []actool.CoreTool) ([]actool.CoreTool, func()) {
	state := &executionState{ctx: ctx, info: RunInfoFrom(ctx)}
	if run := lifecycleFrom(ctx); run != nil {
		run.execution = state
	}
	for _, tool := range tools {
		if executionName(tool.Name()) == "taskoutput" && !actool.BackgroundTasksDisabled() {
			state.backgroundAllowed = true
		}
	}
	contained := make(map[containedNetworkTool]struct{})
	for i, t := range tools {
		if adapter := containedNetwork(t); adapter != nil {
			contained[adapter] = struct{}{}
			if browserTool, ok := adapter.(*isolatedBrowserTool); ok && browserTool.browser != nil {
				browserTool.browser.attachSharedState(state)
			}
			if state.info.TaskID <= 0 && executionName(t.Name()) == "websearch" {
				state.publicFetchAllowed = true
			}
			continue
		}
		name := executionName(t.Name())
		kind := ""
		switch name {
		case "bash", "monitor", "shellopen", "shellsend", "shellread", "shellclose", "shelllist":
			kind = "shell"
		case "taskoutput", "tasklist", "taskstop":
			kind = "task"
		case "webfetch":
			kind = "fetch"
		case "websearch", "browser", "browserscreenshot":
			kind = "uncontained"
		case "createskill", "updateskillfile", "createcustomtool", "updatecustomtool", "createmcp", "updatemcp":
			kind = "configuration"
		}
		if strings.Contains(t.Name(), "__") {
			kind = "uncontained"
		}
		if v, ok := externalToolKinds.Load(name); ok {
			kind = v.(string)
		}
		if kind != "" {
			tools[i] = &executionTool{CoreTool: t, state: state, kind: kind}
		}
	}
	return tools, func() {
		for adapter := range contained {
			adapter.closeNetwork()
		}
		state.close()
	}
}

type executionTool struct {
	actool.CoreTool
	state *executionState
	kind  string
}

const bashSandboxNetworkNote = " Sandbox network boundary: Bash runs in an isolated network namespace with no raw UDP/53 or direct sockets, so dig, nslookup, and whois cannot reach external resolvers. HTTP/HTTPS commands route through HTTP_PROXY/HTTPS_PROXY via the scope-enforced gateway. Use dns_lookup for authorized in-scope DNS records (A/AAAA/CNAME/MX/NS/TXT) and web_search for public OSINT, Certificate Transparency, or WHOIS discovery."

func (t *executionTool) Description() string {
	if t.kind == "fetch" {
		return webFetchDescription
	}
	desc := t.CoreTool.Description()
	if executionName(t.Name()) == "bash" && !strings.Contains(desc, "no raw UDP/53") {
		return desc + bashSandboxNetworkNote
	}
	return desc
}

func (t *executionTool) Prompt() string {
	if t.kind == "fetch" {
		return webFetchDescription
	}
	prompt := t.CoreTool.Prompt()
	if prompt != "" && executionName(t.Name()) == "bash" && !strings.Contains(prompt, "no raw UDP/53") {
		return prompt + bashSandboxNetworkNote
	}
	return prompt
}

func (t *executionTool) InputSchema() map[string]any {
	if t.kind == "fetch" {
		return webFetchSchema()
	}
	return t.CoreTool.InputSchema()
}

func (t *executionTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if t.kind == "uncontained" {
		return actool.Errorf("KUDETA platform control: this network integration has no isolated executor adapter; it is not permitted in an agent run"), nil
	}
	if t.kind == "configuration" {
		return actool.Errorf("KUDETA platform control: agent runs cannot install or change trusted platform configuration; use the administrator API"), nil
	}
	if t.kind == "fetch" {
		return t.callWebFetch(ctx, in, tc)
	}
	session, err := t.state.get(tc)
	if err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}
	copyTC := *tc
	copyTC.Env = append(append([]string(nil), tc.Env...), session.Environment()...)
	if t.kind == "shell" {
		if err := RequireExecutorShell(&copyTC); err != nil {
			return actool.Errorf("KUDETA platform control: " + err.Error()), nil
		}
	}
	name := executionName(t.Name())
	if name == "bash" || name == "monitor" || t.kind == "task" {
		jobs, err := t.state.jobManager()
		if err != nil {
			return actool.Errorf("KUDETA platform control: " + err.Error()), nil
		}
		switch name {
		case "bash", "monitor":
			return jobs.command(ctx, in, name == "monitor", &copyTC)
		case "taskoutput", "taskstop":
			return jobs.lookup(ctx, in, name == "taskstop")
		case "tasklist":
			return jobs.list(ctx)
		}
	}
	if t.kind == "shell" {
		manager, err := t.state.taskManager()
		if err != nil {
			return actool.Errorf("KUDETA platform control: " + err.Error()), nil
		}
		copyTC.Tasks = manager
	}
	return t.CoreTool.Call(ctx, in, &copyTC)
}

// Environment contains only the approved channel and per-run state paths.
func (session *ExecutionSession) Environment() []string {
	return []string{
		"KUDETA_EGRESS_SOCKET=" + session.SocketPath, "KUDETA_EGRESS_RELAY=" + session.RelayPath, "KUDETA_EGRESS_CA=" + session.CACert,
		"HOME=" + filepath.Join(session.StateDir, "home"), "OPSEC_HOME=" + filepath.Join(session.StateDir, "opsec"), "TMPDIR=" + filepath.Join(session.StateDir, "tmp"),
		"KUDETA_EGRESS_STATE=" + session.StateDir,
		"SSL_CERT_FILE=" + session.CACert, "CURL_CA_BUNDLE=" + session.CACert, "REQUESTS_CA_BUNDLE=" + session.CACert, "GIT_SSL_CAINFO=" + session.CACert, "NODE_EXTRA_CA_CERTS=" + session.CACert,
	}
}

// ExecutionHTTPClient is for administrator-defined HTTP tools. It never falls
// back to their old direct client when the execution boundary is absent.
func ExecutionHTTPClient(tc *actool.ToolContext) (*http.Client, error) {
	if tc == nil {
		return nil, errors.New("an isolated execution session is required")
	}
	value := func(key string) string {
		for i := len(tc.Env) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(tc.Env[i], key+"="); ok {
				return v
			}
		}
		return ""
	}
	socket, ca := value("KUDETA_EGRESS_SOCKET"), value("KUDETA_EGRESS_CA")
	if socket == "" || ca == "" {
		return nil, errors.New("an approved execution gateway is required")
	}
	root, err := os.ReadFile(ca)
	if err != nil {
		return nil, errors.New("engagement CA unavailable")
	}
	tr, err := egress.ClientTransport(socket, root)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}, nil
}

// RequireExecutorShell prevents an SDK that selects `bash` from PATH from
// silently falling back to a host shell outside the private namespace.
func RequireExecutorShell(tc *actool.ToolContext) error {
	if tc == nil || tc.WorkingDir == "" {
		return errors.New("isolated workspace is required")
	}
	shell, err := exec.LookPath("bash")
	if err != nil || filepath.Clean(shell) != "/usr/local/opsec/bin/bash" {
		return errors.New("the trusted isolated shell is not installed")
	}
	for _, v := range tc.Env {
		if strings.HasPrefix(v, "KUDETA_EGRESS_SOCKET=") && strings.TrimPrefix(v, "KUDETA_EGRESS_SOCKET=") != "" {
			return nil
		}
	}
	return errors.New("an approved execution gateway is required")
}
