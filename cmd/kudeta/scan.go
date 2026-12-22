// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultScanURL       = "http://127.0.0.1:8787"
	defaultScanGoal      = "Identify and verify high-impact security vulnerabilities within authorized scope"
	scanFindingsPageSize = 200
	maxScanResponseBytes = 64 << 20
)

var (
	scanWaitTimeoutGrace = 2 * time.Minute

	scanGoalTargetlessRE = regexp.MustCompile(`\[targetless\]`)
	scanGoalURLRE        = regexp.MustCompile(`(?i)\bhttps?://\S+`)
	scanGoalDomainRE     = regexp.MustCompile(`(?i)\b[a-z0-9][a-z0-9-]{1,61}\.[a-z]{2,}(:[0-9]+)?(/\S*)?\b`)
	scanGoalIPv4RE       = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(:\d+)?\b`)
	scanGoalLocalhostRE  = regexp.MustCompile(`(?i)\blocalhost:[0-9]+\b`)
	scanGoalPathRE       = regexp.MustCompile(`(?i)(^|\s)/[a-z0-9_-]+(/[a-z0-9_.-]+)+`)
)

type scanConfig struct {
	baseURL        string
	token          string
	taskID         string
	name           string
	target         string
	scopeRaw       string
	goal           string
	timeoutMinutes int
	wait           bool
	pollInterval   time.Duration
	failOn         string
	sarifPath      string
	htmlPath       string
	jsonPath       string
}

type scanCreateTaskReq struct {
	Name            string `json:"name,omitempty"`
	Description     string `json:"description"`
	Goal            string `json:"goal"`
	AuthorizedScope string `json:"authorized_scope,omitempty"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
}

type scanFindingsPage struct {
	Items    []scanFinding `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
}

type scanTaskFindingCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

type scanTaskResp struct {
	ID         string                `json:"id"`
	Status     string                `json:"status"`
	GoalsTotal int                   `json:"goals_total"`
	GoalsMet   int                   `json:"goals_met"`
	InFlight   int                   `json:"in_flight"`
	Findings   scanTaskFindingCounts `json:"findings"`
}

type scanFinding struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Severity string `json:"severity"`
	Status   string `json:"status"`
}

type severityTally struct {
	Critical int
	High     int
	Medium   int
	Low      int
	Active   int
	Excluded int
}

type scanClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func runScan(args []string) int {
	return runScanWithIO(args, os.Stdout, os.Stderr)
}

func runScanWithIO(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runScanWithContext(ctx, args, stdout, stderr)
}

func runScanWithContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	cfg, helpRequested, err := parseScanFlags(args, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "kudeta scan: %v\n", err)
		return 1
	}
	if helpRequested {
		return 0
	}

	client := &scanClient{
		baseURL: cfg.baseURL,
		token:   cfg.token,
		http:    &http.Client{Timeout: 60 * time.Second},
	}

	taskID := cfg.taskID
	taskStatus := ""

	if taskID == "" {
		scopeText := normalizeScanScope(cfg.scopeRaw)
		created, createErr := client.createTask(ctx, scanCreateTaskReq{
			Name:            cfg.name,
			Description:     cfg.target,
			Goal:            buildScanGoal(cfg.goal, cfg.target),
			AuthorizedScope: scopeText,
			TimeoutSeconds:  cfg.timeoutMinutes * 60,
		})
		if createErr != nil {
			fmt.Fprintf(stderr, "kudeta scan: create task: %v\n", createErr)
			return 1
		}
		if strings.TrimSpace(created.ID) == "" {
			fmt.Fprintf(stderr, "kudeta scan: create task returned empty id\n")
			return 1
		}
		taskID = created.ID
		taskStatus = strings.ToLower(strings.TrimSpace(created.Status))
		fmt.Fprintf(stderr, "[kudeta scan] created task %s (target=%s)\n", taskID, cfg.target)
	}

	if cfg.wait {
		waitTimeout := scanWaitTimeout(cfg.timeoutMinutes)
		finalTask, waitErr := client.waitForTask(ctx, taskID, cfg.pollInterval, waitTimeout, stderr)
		if waitErr != nil {
			fmt.Fprintf(stderr, "kudeta scan: %v\n", waitErr)
			return 1
		}
		taskStatus = strings.ToLower(strings.TrimSpace(finalTask.Status))
	} else if cfg.taskID != "" {
		existingTask, getErr := client.getTask(ctx, taskID)
		if getErr != nil {
			fmt.Fprintf(stderr, "kudeta scan: get task: %v\n", getErr)
			return 1
		}
		taskStatus = strings.ToLower(strings.TrimSpace(existingTask.Status))
	}

	findings, err := client.listFindings(ctx, taskID)
	if err != nil {
		fmt.Fprintf(stderr, "kudeta scan: fetch findings: %v\n", err)
		return 1
	}
	tally := tallyActiveFindings(findings)

	type exportSpec struct {
		format string
		path   string
	}
	requestedExports := []exportSpec{
		{format: "sarif", path: cfg.sarifPath},
		{format: "html", path: cfg.htmlPath},
		{format: "json", path: cfg.jsonPath},
	}
	var writtenExports []string
	for _, exp := range requestedExports {
		if exp.path == "" {
			continue
		}
		payload, expErr := client.downloadExport(ctx, taskID, exp.format)
		if expErr != nil {
			fmt.Fprintf(stderr, "kudeta scan: export %s: %v\n", exp.format, expErr)
			return 1
		}
		if writeErr := writeFileAtomic(exp.path, payload); writeErr != nil {
			fmt.Fprintf(stderr, "kudeta scan: write %s export %q: %v\n", exp.format, exp.path, writeErr)
			return 1
		}
		writtenExports = append(writtenExports, fmt.Sprintf("%s=%s", exp.format, exp.path))
	}

	if taskStatus != "" {
		fmt.Fprintf(stdout, "Task: %s (status=%s)\n", taskID, taskStatus)
	} else {
		fmt.Fprintf(stdout, "Task: %s\n", taskID)
	}
	fmt.Fprintf(stdout, "Active findings: %d (critical=%d, high=%d, medium=%d, low=%d, excluded=%d)\n",
		tally.Active, tally.Critical, tally.High, tally.Medium, tally.Low, tally.Excluded)
	if len(writtenExports) > 0 {
		fmt.Fprintf(stdout, "Exports: %s\n", strings.Join(writtenExports, " "))
	}

	if taskStatus == "failed" {
		fmt.Fprintf(stdout, "Gate: ERROR (task status=failed)\n")
		return 1
	}
	if exceedsFailOn(tally, cfg.failOn) {
		fmt.Fprintf(stdout, "Gate: FAILED (fail-on=%s)\n", cfg.failOn)
		return 2
	}
	fmt.Fprintf(stdout, "Gate: PASSED (fail-on=%s)\n", cfg.failOn)
	return 0
}

func parseScanFlags(args []string, stderr io.Writer) (scanConfig, bool, error) {
	defaultURL := strings.TrimSpace(os.Getenv("KUDETA_URL"))
	if defaultURL == "" {
		defaultURL = defaultScanURL
	}
	defaultToken := strings.TrimSpace(os.Getenv("KUDETA_TOKEN"))

	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var cfg scanConfig
	fs.StringVar(&cfg.baseURL, "url", defaultURL, "Kudeta API base URL (env KUDETA_URL)")
	fs.StringVar(&cfg.token, "token", defaultToken, "Kudeta API bearer token (env KUDETA_TOKEN)")
	fs.StringVar(&cfg.taskID, "task", "", "attach to an existing task ID instead of creating one")
	fs.StringVar(&cfg.name, "name", "", "optional task name")
	fs.StringVar(&cfg.target, "target", "", "target URL, host, or IP (required when creating a new task)")
	fs.StringVar(&cfg.scopeRaw, "scope", "", "comma or newline separated authorized scope lines (required when creating a new task)")
	fs.StringVar(&cfg.goal, "goal", defaultScanGoal, "scan goal")
	fs.IntVar(&cfg.timeoutMinutes, "timeout-minutes", 60, "task timeout in minutes")
	fs.BoolVar(&cfg.wait, "wait", true, "wait for the task to reach a terminal state")
	fs.DurationVar(&cfg.pollInterval, "poll-interval", 5*time.Second, "status polling interval")
	fs.StringVar(&cfg.failOn, "fail-on", "high", "fail threshold severity: critical|high|medium|low|none")
	fs.StringVar(&cfg.sarifPath, "sarif", "", "write SARIF report to path")
	fs.StringVar(&cfg.htmlPath, "html", "", "write HTML report to path")
	fs.StringVar(&cfg.jsonPath, "json", "", "write JSON report to path")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return cfg, true, nil
		}
		return cfg, false, err
	}
	if fs.NArg() > 0 {
		return cfg, false, fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}

	cfg.baseURL = strings.TrimRight(strings.TrimSpace(cfg.baseURL), "/")
	parsedURL, err := url.Parse(cfg.baseURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return cfg, false, fmt.Errorf("invalid --url %q: must be http:// or https:// with host", cfg.baseURL)
	}

	cfg.token = strings.TrimSpace(cfg.token)
	cfg.taskID = strings.TrimSpace(cfg.taskID)
	cfg.name = strings.TrimSpace(cfg.name)
	cfg.target = strings.TrimSpace(cfg.target)
	cfg.goal = strings.TrimSpace(cfg.goal)
	cfg.sarifPath = strings.TrimSpace(cfg.sarifPath)
	cfg.htmlPath = strings.TrimSpace(cfg.htmlPath)
	cfg.jsonPath = strings.TrimSpace(cfg.jsonPath)
	cfg.failOn = strings.ToLower(strings.TrimSpace(cfg.failOn))

	if !validFailOn(cfg.failOn) {
		return cfg, false, fmt.Errorf("invalid --fail-on %q: must be critical, high, medium, low, or none", cfg.failOn)
	}
	if cfg.timeoutMinutes < 0 {
		return cfg, false, fmt.Errorf("invalid --timeout-minutes %d: must be >= 0", cfg.timeoutMinutes)
	}
	if cfg.pollInterval <= 0 {
		return cfg, false, fmt.Errorf("invalid --poll-interval %s: must be > 0", cfg.pollInterval)
	}
	if cfg.taskID == "" {
		if cfg.target == "" {
			return cfg, false, errors.New("--target is required when --task is not provided")
		}
		if normalizeScanScope(cfg.scopeRaw) == "" {
			return cfg, false, errors.New("--scope is required when --task is not provided")
		}
	}
	return cfg, false, nil
}

func validFailOn(level string) bool {
	switch level {
	case "critical", "high", "medium", "low", "none":
		return true
	default:
		return false
	}
}

func normalizeScanScope(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	var lines []string
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "#"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		for _, part := range strings.Split(line, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			fields := strings.Fields(item)
			if len(fields) == 1 {
				item = "allow " + fields[0]
			}
			lines = append(lines, item)
		}
	}
	return strings.Join(lines, "\n")
}

func hasGoalGateTarget(text string) bool {
	return scanGoalURLRE.MatchString(text) ||
		scanGoalDomainRE.MatchString(text) ||
		scanGoalIPv4RE.MatchString(text) ||
		scanGoalLocalhostRE.MatchString(text) ||
		scanGoalPathRE.MatchString(text)
}

func formatGoalTarget(target string) string {
	t := strings.TrimSpace(target)
	if t == "" {
		return ""
	}
	if hasGoalGateTarget(t) {
		return t
	}
	if ip := net.ParseIP(t); ip != nil && strings.Contains(t, ":") {
		return "http://[" + t + "]"
	}
	if strings.Contains(t, "://") {
		if u, err := url.Parse(t); err == nil && u.Host != "" {
			return "http://" + u.Host
		}
	}
	token := strings.Fields(t)[0]
	if ip := net.ParseIP(token); ip != nil && strings.Contains(token, ":") {
		return "http://[" + token + "]"
	}
	if strings.HasPrefix(token, "/") {
		trimmed := strings.TrimRight(token, "/")
		if trimmed == "" {
			return "http://localhost/"
		}
		return trimmed + "/."
	}
	return "http://" + strings.TrimPrefix(token, "//")
}

func buildScanGoal(goal, target string) string {
	g := strings.TrimSpace(goal)
	if g == "" {
		g = defaultScanGoal
	}
	if scanGoalTargetlessRE.MatchString(g) {
		return g
	}
	t := strings.TrimSpace(target)
	if t != "" {
		embedTarget := formatGoalTarget(t)
		if !strings.Contains(strings.ToLower(g), strings.ToLower(t)) {
			g = g + " against target " + embedTarget
		} else if !hasGoalGateTarget(g) && embedTarget != "" {
			g = g + " (" + embedTarget + ")"
		}
	}
	if len(g) < 80 {
		g = g + " with verified evidence and reproducible impact within authorized scope"
	}
	if len(g) < 80 {
		g = g + " across all reachable endpoints"
	}
	return g
}

func scanWaitTimeout(timeoutMinutes int) time.Duration {
	if timeoutMinutes <= 0 {
		return 0
	}
	return time.Duration(timeoutMinutes)*time.Minute + scanWaitTimeoutGrace
}

func isTerminalScanStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "failed", "timeout":
		return true
	default:
		return false
	}
}

func tallyActiveFindings(findings []scanFinding) severityTally {
	var t severityTally
	for _, f := range findings {
		switch strings.ToLower(strings.TrimSpace(f.Status)) {
		case "false_positive", "duplicate", "ignored", "resolved", "fixed", "risk_accepted":
			t.Excluded++
			continue
		}
		t.Active++
		switch strings.ToLower(strings.TrimSpace(f.Severity)) {
		case "critical":
			t.Critical++
		case "high":
			t.High++
		case "medium":
			t.Medium++
		case "low":
			t.Low++
		}
	}
	return t
}

func exceedsFailOn(t severityTally, failOn string) bool {
	switch failOn {
	case "none":
		return false
	case "critical":
		return t.Critical > 0
	case "high":
		return t.Critical > 0 || t.High > 0
	case "medium":
		return t.Critical > 0 || t.High > 0 || t.Medium > 0
	case "low":
		return t.Critical > 0 || t.High > 0 || t.Medium > 0 || t.Low > 0
	default:
		return false
	}
}

func (c *scanClient) do(ctx context.Context, method, path string, reqBody any) ([]byte, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		encoded, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxScanResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxScanResponseBytes {
		return nil, fmt.Errorf("%s %s response exceeds %d bytes", method, path, maxScanResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &apiErr) == nil && strings.TrimSpace(apiErr.Error) != "" {
			msg = strings.TrimSpace(apiErr.Error)
		}
		if len(msg) > 512 {
			msg = msg[:512]
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("%s %s returned HTTP %d: %s", method, path, resp.StatusCode, msg)
	}
	return data, nil
}

func (c *scanClient) createTask(ctx context.Context, req scanCreateTaskReq) (scanTaskResp, error) {
	data, err := c.do(ctx, http.MethodPost, "/api/tasks", req)
	if err != nil {
		return scanTaskResp{}, err
	}
	var out scanTaskResp
	if err := json.Unmarshal(data, &out); err != nil {
		return scanTaskResp{}, fmt.Errorf("decode task response: %w", err)
	}
	return out, nil
}

func (c *scanClient) getTask(ctx context.Context, taskID string) (scanTaskResp, error) {
	path := "/api/tasks/" + url.PathEscape(taskID)
	data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return scanTaskResp{}, err
	}
	var out scanTaskResp
	if err := json.Unmarshal(data, &out); err != nil {
		return scanTaskResp{}, fmt.Errorf("decode task status: %w", err)
	}
	return out, nil
}

func (c *scanClient) waitForTask(ctx context.Context, taskID string, pollInterval, waitTimeout time.Duration, stderr io.Writer) (scanTaskResp, error) {
	waitCtx := ctx
	if waitTimeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, waitTimeout)
		defer cancel()
	}

	lastLine := ""
	pollOnce := func() (scanTaskResp, bool, error) {
		task, err := c.getTask(waitCtx, taskID)
		if err != nil {
			if waitTimeout > 0 && ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return scanTaskResp{}, false, fmt.Errorf("timed out after %s waiting for task %s", waitTimeout, taskID)
			}
			if ctx.Err() != nil {
				return scanTaskResp{}, false, fmt.Errorf("interrupted while waiting for task %s: %w", taskID, ctx.Err())
			}
			return scanTaskResp{}, false, err
		}
		status := strings.ToLower(strings.TrimSpace(task.Status))
		foundTotal := task.Findings.Critical + task.Findings.High + task.Findings.Medium + task.Findings.Low
		line := fmt.Sprintf("[kudeta scan] task %s: status=%s in_flight=%d goals=%d/%d findings=%d",
			taskID, status, task.InFlight, task.GoalsMet, task.GoalsTotal, foundTotal)
		if line != lastLine || isTerminalScanStatus(status) || status == "paused" {
			fmt.Fprintln(stderr, line)
			lastLine = line
		}
		if status == "paused" {
			return task, false, fmt.Errorf("task %s entered paused state (check authorized scope, budget, or operator controls)", taskID)
		}
		return task, isTerminalScanStatus(status), nil
	}

	task, done, err := pollOnce()
	if err != nil || done {
		return task, err
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			if waitTimeout > 0 && ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return scanTaskResp{}, fmt.Errorf("timed out after %s waiting for task %s", waitTimeout, taskID)
			}
			return scanTaskResp{}, fmt.Errorf("interrupted while waiting for task %s: %w", taskID, ctx.Err())
		case <-ticker.C:
			task, done, err = pollOnce()
			if err != nil || done {
				return task, err
			}
		}
	}
}

func (c *scanClient) listFindings(ctx context.Context, taskID string) ([]scanFinding, error) {
	var all []scanFinding
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("task_id", taskID)
		q.Set("page", strconv.Itoa(page))
		q.Set("limit", strconv.Itoa(scanFindingsPageSize))
		data, err := c.do(ctx, http.MethodGet, "/api/exploration/findings?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var resp scanFindingsPage
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, fmt.Errorf("decode findings page %d: %w", page, err)
		}
		if len(resp.Items) == 0 {
			break
		}
		all = append(all, resp.Items...)
		if len(all) >= resp.Total {
			break
		}
	}
	return all, nil
}

func (c *scanClient) downloadExport(ctx context.Context, taskID, format string) ([]byte, error) {
	q := url.Values{}
	q.Set("scope", "filtered")
	q.Set("task_id", taskID)
	q.Set("format", format)
	return c.do(ctx, http.MethodGet, "/api/exploration/findings/export?"+q.Encode(), nil)
}

func writeFileAtomic(path string, data []byte) error {
	cleanPath := filepath.Clean(path)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".kudeta-export-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cleanPath); err != nil {
		return err
	}
	renamed = true
	return nil
}
