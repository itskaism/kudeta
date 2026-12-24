// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

// Custom tool executor.
//
// Rows with system=false are user-defined tools. The kind picks the executor:
// command (a rendered shell command through the shared Bash low level), script
// (Python through the configured interpreter) or http (a native request with
// optional proxy). shell rows are environment declarations and produce no
// callable tool. The tools are injected through hostTools and filtered by
// binding.

type customToolReq struct {
	Key         string          `json:"key"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	Agents      []string        `json:"agents"`
	Enabled     bool            `json:"enabled"`
	Kind        string          `json:"kind"`
	Exec        json.RawMessage `json:"exec"`
	Deferred    bool            `json:"deferred"`
}

// reToolKey is the agent-key rule: a lowercase letter first, then lowercase
// letters, digits or underscores.
var reToolKey = reAgentKey

func validCustomKind(kind string) bool {
	return kind == "command" || kind == "script" || kind == "http" || kind == "shell"
}

// validateCustomTool applies the rules shared by create and update.
func validateCustomTool(req *customToolReq, checkKey bool) string {
	if checkKey {
		req.Key = strings.TrimSpace(req.Key)
		if !reToolKey.MatchString(req.Key) {
			return errCustomToolKeyFormat
		}
	}
	if !validCustomKind(req.Kind) {
		return errCustomToolKindInvalid
	}
	if req.Kind == "http" && !hasSchemaProps(req.Schema) {
		return errCustomToolHTTPSchemaRequired
	}
	return ""
}

func (s *Server) pgCreateCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req customToolReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if msg := validateCustomTool(&req, true); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	if existing, _ := pg.GetTool(req.Key); existing != nil {
		writeErr(w, 409, errCustomToolKeyExists)
		return
	}
	err := pg.CreateCustomTool(&db.Tool{
		Key: req.Key, Description: req.Description, Schema: req.Schema, Agents: req.Agents,
		Enabled: req.Enabled, Kind: req.Kind, Exec: req.Exec, Deferred: req.Deferred,
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"key": req.Key})
}

func (s *Server) pgUpdateCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := r.PathValue("key")
	existing, err := pg.GetTool(key)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if existing == nil || existing.System {
		writeErr(w, 400, errCustomToolEditCustomOnly)
		return
	}
	var req customToolReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if msg := validateCustomTool(&req, false); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	err = pg.UpdateCustomTool(&db.Tool{
		Key: key, Description: req.Description, Schema: req.Schema, Agents: req.Agents,
		Enabled: req.Enabled, Kind: req.Kind, Exec: req.Exec, Deferred: req.Deferred,
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) pgDeleteCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := r.PathValue("key")
	if err := pg.DeleteCustomTool(key); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": key})
}

// testToolReq is an editor dry run: execute a (possibly unsaved) spec with
// sample parameters. It uses the same executor as a real call and grants no
// capability the feature did not already have.
type testToolReq struct {
	Kind   string          `json:"kind"`
	Exec   json.RawMessage `json:"exec"`
	Params map[string]any  `json:"params"`
	TaskID string          `json:"task_id"`
}

// pgTestCustomTool runs one exec spec and returns its output and error flag so
// the editor can debug before saving. Per-kind timeouts apply; the outer
// ten-minute context is only a backstop.
func (s *Server) pgTestCustomTool(w http.ResponseWriter, r *http.Request) {
	if s.rejectIfEmergencyStopped(w) {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req testToolReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, errCustomToolBadBody)
		return
	}
	params := req.Params
	if params == nil {
		params = map[string]any{}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	tc := &actool.ToolContext{}
	if req.Kind == "command" || req.Kind == "script" || req.Kind == "http" {
		if _, ok := s.m.Task(req.TaskID); !ok {
			writeErr(w, 400, "a valid authorized task_id is required for tool execution")
			return
		}
		workdir := filepath.Join(s.m.dir, "tasks", req.TaskID, "custom-tools")
		if err := os.MkdirAll(workdir, 0o700); err != nil {
			writeErr(w, 500, "cannot prepare the task workspace")
			return
		}
		id, err := strconv.ParseInt(req.TaskID, 10, 64)
		if err != nil {
			writeErr(w, 400, "invalid task_id")
			return
		}
		session, err := s.openExecutionBoundary(ctx, agent.RunInfo{TaskID: id}, workdir)
		if err != nil {
			writeErr(w, 409, err.Error())
			return
		}
		defer session.Close()
		tc = &actool.ToolContext{WorkingDir: workdir, Env: session.Environment()}
	}
	var res actool.Result
	switch req.Kind {
	case "command":
		res, _ = s.runCommandTool(ctx, req.Exec, params, tc)
	case "script":
		res, _ = s.runScriptTool(ctx, "test", req.Exec, params, tc)
	case "http":
		res, _ = s.runHTTPTool(ctx, req.Exec, params, tc)
	case "shell":
		writeErr(w, 400, errCustomToolShellNoExec)
		return
	default:
		writeErr(w, 400, errCustomToolUnknownKindPrefix+req.Kind)
		return
	}
	writeJSON(w, 200, map[string]any{"output": res.Flatten(), "is_error": res.IsError})
}

// ---------- Python interpreter ----------

const settingPythonInterp = "python_interpreter"

// detectPython returns an interpreter absolute path, preferring python3.
func detectPython() string {
	for _, name := range []string{"python3", "python"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// pythonInterpreter prefers a stored value, then live detection. Empty means
// no interpreter is available at all.
func (s *Server) pythonInterpreter() string {
	if stored, ok, _ := s.m.pg.GetSetting(settingPythonInterp); ok && strings.TrimSpace(stored) != "" {
		return strings.TrimSpace(stored)
	}
	return detectPython()
}

// seedPythonInterpreter stores the detected interpreter at boot, but never
// overwrites an existing value.
func (s *Server) seedPythonInterpreter() {
	if stored, ok, _ := s.m.pg.GetSetting(settingPythonInterp); ok && strings.TrimSpace(stored) != "" {
		return
	}
	if path := detectPython(); path != "" {
		_ = s.m.pg.SetSetting(settingPythonInterp, path)
		log.Printf("[custom-tool] detected python interpreter: %s", path)
	}
}

// ---------- exec specs ----------

type commandExec struct {
	Command   string `json:"command"`
	TimeoutMs int    `json:"timeout_ms"`
}

type scriptExec struct {
	Code      string `json:"code"`
	TimeoutMs int    `json:"timeout_ms"`
}

type httpExec struct {
	Method            string            `json:"method"`
	URL               string            `json:"url"`
	Headers           map[string]string `json:"headers"`
	Body              string            `json:"body"`
	TimeoutMs         int               `json:"timeout_ms"`
	Proxy             string            `json:"proxy"`
	UseRecordingProxy bool              `json:"use_recording_proxy"`
}

func timeoutOr(ms, fallbackMs int) time.Duration {
	if ms <= 0 {
		return time.Duration(fallbackMs) * time.Millisecond
	}
	return time.Duration(ms) * time.Millisecond
}

// ---------- tool construction ----------

// customTools builds one CoreTool per callable custom row. shell rows only
// feed the Bash description through ToolResolve.
func (s *Server) customTools() ([]actool.CoreTool, error) {
	rows, err := s.m.pg.ListCustomTools()
	if err != nil {
		return nil, err
	}
	out := make([]actool.CoreTool, 0, len(rows))
	for _, row := range rows {
		if row.Kind == "shell" {
			continue
		}
		out = append(out, s.buildCustomTool(row))
	}
	return out, nil
}

// buildCustomTool wraps one row as a CoreTool. The schema falls back to the
// thin {args:string} shell so {args} templates work.
func (s *Server) buildCustomTool(t *db.Tool) actool.CoreTool {
	key, kind, execRaw := t.Key, t.Kind, t.Exec
	if kind == "http" {
		agent.RegisterExternalTool(key, "http")
	} else {
		agent.RegisterExternalTool(key, "shell")
	}
	run := func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
		var params map[string]any
		if len(in) > 0 {
			_ = json.Unmarshal(in, &params)
		}
		if params == nil {
			params = map[string]any{}
		}
		switch kind {
		case "command":
			return s.runCommandTool(ctx, execRaw, params, tc)
		case "script":
			return s.runScriptTool(ctx, key, execRaw, params, tc)
		case "http":
			return s.runHTTPTool(ctx, execRaw, params, tc)
		default:
			return actool.Errorf("unknown custom tool kind: " + kind), nil
		}
	}
	return actool.Build(actool.Spec{
		Name: key, Description: t.Description, Schema: ensureSchema(t.Schema),
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: run,
	})
}

// hasSchemaProps reports whether raw is valid JSON Schema with at least one
// named property. HTTP tools need that because their placeholders are named.
func hasSchemaProps(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var schema map[string]any
	if json.Unmarshal(raw, &schema) != nil {
		return false
	}
	properties, _ := schema["properties"].(map[string]any)
	return len(properties) > 0
}

// ensureSchema passes a usable schema through and otherwise returns the thin
// {args:string} shell.
func ensureSchema(raw json.RawMessage) map[string]any {
	var schema map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &schema)
	}
	if properties, _ := schema["properties"].(map[string]any); len(properties) > 0 {
		return schema
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"args": map[string]any{"type": "string", "description": "command/parameters (free text)"},
		},
	}
}

// ---------- command ----------

// runCommandTool renders the command and hands it to the shared Bash low level,
// inheriting its safety floor, timeout, proxy env and output overflow handling.
func (s *Server) runCommandTool(ctx context.Context, execRaw json.RawMessage, params map[string]any, tc *actool.ToolContext) (actool.Result, error) {
	if err := agent.RequireExecutorShell(tc); err != nil {
		return actool.Errorf(err.Error()), nil
	}
	var spec commandExec
	_ = json.Unmarshal(execRaw, &spec)
	if strings.TrimSpace(spec.Command) == "" {
		return actool.Errorf("command is empty"), nil
	}
	command := renderTemplate(spec.Command, params, shellQuote)
	if spec.TimeoutMs > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeoutOr(spec.TimeoutMs, 120000))
		defer cancel()
	}
	input, _ := json.Marshal(map[string]any{"command": command})
	return actool.NewBash().Call(ctx, input, tc)
}

// ---------- script ----------

// runScriptTool runs Python source written to a temp file. Parameters reach
// the script as stdin JSON and as TOOL_* environment variables.
func (s *Server) runScriptTool(ctx context.Context, key string, execRaw json.RawMessage, params map[string]any, tc *actool.ToolContext) (actool.Result, error) {
	var spec scriptExec
	_ = json.Unmarshal(execRaw, &spec)
	if strings.TrimSpace(spec.Code) == "" {
		return actool.Errorf("script code is empty"), nil
	}
	interpreter := s.pythonInterpreter()
	if interpreter == "" {
		return actool.Errorf("no python interpreter configured or detected (set it in system settings)"), nil
	}
	if tc == nil || tc.WorkingDir == "" {
		return actool.Errorf("an isolated execution session is required"), nil
	}
	workDir, sessionEnv := tc.WorkingDir, tc.Env
	output, err := execPython(ctx, interpreter, key, spec.Code, params, workDir, sessionEnv, timeoutOr(spec.TimeoutMs, 120000))
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return actool.Text(actool.Capture(tc, output)), nil
}

// execPython sends code and stdin through the trusted isolated Bash adapter.
// No script or TOOL_* secret is written by the control-plane process.
func execPython(ctx context.Context, interpreter, key, code string, params map[string]any, workDir string, sessionEnv []string, timeout time.Duration) (string, error) {
	tc := &actool.ToolContext{WorkingDir: workDir, Env: sessionEnv}
	if err := agent.RequireExecutorShell(tc); err != nil {
		return "", err
	}
	payload, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	command := "printf %s " + shellQuote(string(payload)) + " | env"
	for name, value := range params {
		if text, ok := scalarStr(value); ok {
			command += " " + shellQuote("TOOL_"+strings.ToUpper(name)+"="+text)
		}
	}
	command += " " + shellQuote(interpreter) + " -c " + shellQuote(code)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	input, _ := json.Marshal(map[string]any{"command": command, "timeout_ms": timeout.Milliseconds()})
	result, err := actool.NewBash().Call(runCtx, input, tc)
	if err != nil {
		return "", err
	}
	if result.IsError {
		return result.Flatten(), fmt.Errorf("isolated script failed: %s", result.Flatten())
	}
	return result.Flatten(), nil
}

// ---------- http ----------

// runHTTPTool performs one request. URL, body and header values are rendered
// literally; the response status and up-to-1MiB body are returned as JSON.
func (s *Server) runHTTPTool(ctx context.Context, execRaw json.RawMessage, params map[string]any, tc *actool.ToolContext) (actool.Result, error) {
	var spec httpExec
	_ = json.Unmarshal(execRaw, &spec)
	method := strings.ToUpper(strings.TrimSpace(spec.Method))
	if method == "" {
		method = http.MethodGet
	}
	target := renderTemplate(spec.URL, params, identity)
	if strings.TrimSpace(target) == "" {
		return actool.Errorf("http url is empty"), nil
	}
	var body io.Reader
	if spec.Body != "" {
		body = strings.NewReader(renderTemplate(spec.Body, params, identity))
	}
	timeout := timeoutOr(spec.TimeoutMs, 30000)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(runCtx, method, target, body)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	for name, value := range spec.Headers {
		req.Header.Set(name, renderTemplate(value, params, identity))
	}
	client, err := agent.ExecutionHTTPClient(tc)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	client.Timeout = timeout
	if tr, ok := client.Transport.(*http.Transport); ok {
		defer tr.CloseIdleConnections()
	}
	resp, err := client.Do(req)
	if err != nil {
		return actool.Errorf("request failed: " + err.Error()), nil
	}
	defer resp.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	truncated := len(responseBody) > 1<<20
	if truncated {
		responseBody = responseBody[:1<<20]
	}
	record := map[string]any{"status": resp.StatusCode, "body": string(responseBody), "truncated": truncated}
	if readErr != nil {
		record["body_read_error"] = readErr.Error()
	}
	payload, _ := json.Marshal(record)
	result := actool.Text(string(payload))
	result.IsError = resp.StatusCode >= 400 || readErr != nil
	return result, nil
}

// ---------- helpers ----------

// identity leaves a rendered value untouched.
func identity(s string) string { return s }

// shellQuote single-quotes a value for shell interpolation.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// renderTemplate replaces every {name} with the rendered parameter value.
func renderTemplate(tmpl string, params map[string]any, quote func(string) string) string {
	out := tmpl
	for name, value := range params {
		out = strings.ReplaceAll(out, "{"+name+"}", quote(valToStr(value)))
	}
	return out
}

// valToStr renders scalars as text and containers as compact JSON.
func valToStr(v any) string {
	if text, ok := scalarStr(v); ok {
		return text
	}
	encoded, _ := json.Marshal(v)
	return string(encoded)
}

// scalarStr reports a scalar's text form; containers report false.
func scalarStr(v any) (string, bool) {
	switch value := v.(type) {
	case string:
		return value, true
	case bool:
		return fmt.Sprintf("%t", value), true
	case float64:
		if value == float64(int64(value)) {
			return fmt.Sprintf("%d", int64(value)), true
		}
		return fmt.Sprintf("%g", value), true
	case nil:
		return "", true
	default:
		return "", false
	}
}
