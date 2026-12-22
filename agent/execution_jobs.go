// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

const executionOutputLimit int64 = 50 << 20

// Norma caps each text block at 30,000 bytes after the host adds both fences.
const structuredJSONLimit = 30000 - len(untrustedOpen) - len(untrustedClose) - 3

var errJobStopped = errors.New("job stopped explicitly")
var errRunClosed = errors.New("agent run ended")
var errOutputLimit = errors.New("process output exceeded 50 MiB")

// OpenRunStore supplies the control plane's durable store, never a model-selected database.
var OpenRunStore func(context.Context, RunInfo) (*db.DB, error)

type executionJobs struct {
	mu                sync.Mutex
	ctx               context.Context
	cancel            context.CancelCauseFunc
	store             *db.DB
	info              RunInfo
	root              *os.Root
	workdir           string
	jobs              map[string]*executionJob
	settled           chan struct{}
	closed            bool
	backgroundAllowed bool
}

type executionJob struct {
	mu           sync.Mutex
	record       db.ExecutionJob
	cancel       context.CancelCauseFunc
	done         chan struct{}
	inspected    bool
	persistErr   error
	stopProgress func()
}

func (j *executionJob) snapshot() (db.ExecutionJob, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.record, j.persistErr
}

func (s *executionState) jobManager() (*executionJobs, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("execution session is closed")
	}
	if s.jobs != nil {
		return s.jobs, nil
	}
	if OpenRunStore == nil || s.info.RunID == "" {
		return nil, errors.New("durable run storage is not configured")
	}
	store, err := OpenRunStore(s.ctx, s.info)
	if err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("durable run storage is unavailable")
	}
	root, err := os.OpenRoot(s.workdir)
	if err != nil {
		return nil, err
	}
	if err = root.MkdirAll("cmd-output/jobs", 0700); err != nil {
		root.Close()
		return nil, err
	}
	ctx, cancel := lifecycleFrom(s.ctx).executionContext(s.ctx)
	jobs := &executionJobs{ctx: ctx, cancel: cancel, store: store, info: s.info, root: root, workdir: s.workdir, jobs: map[string]*executionJob{}, settled: make(chan struct{}, 1), backgroundAllowed: s.backgroundAllowed}
	s.jobs = jobs
	return jobs, nil
}

func jobOwner(info RunInfo) (int64, int64, error) {
	if strings.HasPrefix(info.SessionID, "conv-") {
		id, err := strconv.ParseInt(strings.TrimPrefix(info.SessionID, "conv-"), 10, 64)
		if err != nil || id <= 0 {
			return 0, 0, errors.New("invalid conversation identity")
		}
		return 0, id, nil
	}
	if info.TaskID <= 0 {
		return 0, 0, errors.New("execution requires a task or conversation owner")
	}
	return info.TaskID, 0, nil
}

const (
	progressTailMaxBytes = 4096
	progressEmitInterval = 300 * time.Millisecond
)

type jobProgressPayload struct {
	KudetaProgress int    `json:"kudeta_progress"`
	ToolUseID      string `json:"tool_use_id"`
	Bytes          int64  `json:"bytes"`
	Tail           string `json:"tail"`
}

type progressSnapshot struct {
	emit      func(actool.ProgressInfo)
	toolUseID string
	bytes     int64
	tail      []byte
}

type boundedJobOutput struct {
	mu            sync.Mutex
	file          *os.File
	digest        hash.Hash
	bytes         int64
	err           error
	cancel        context.CancelCauseFunc
	emit          func(actool.ProgressInfo)
	toolUseID     string
	nowFn         func() time.Time
	emitInterval  time.Duration
	tail          []byte
	lastEmitAt    time.Time
	lastEmitBytes int64
	emitClosed    bool
}

func newBoundedJobOutput(file *os.File, digest hash.Hash, cancel context.CancelCauseFunc, toolUseID string, emit func(actool.ProgressInfo)) *boundedJobOutput {
	return &boundedJobOutput{
		file:         file,
		digest:       digest,
		cancel:       cancel,
		toolUseID:    toolUseID,
		emit:         emit,
		emitInterval: progressEmitInterval,
	}
}

func (w *boundedJobOutput) now() time.Time {
	if w.nowFn != nil {
		return w.nowFn()
	}
	return time.Now()
}

func (w *boundedJobOutput) interval() time.Duration {
	if w.emitInterval > 0 {
		return w.emitInterval
	}
	return progressEmitInterval
}

func (w *boundedJobOutput) appendTailLocked(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	if len(chunk) >= progressTailMaxBytes {
		w.tail = append(w.tail[:0], chunk[len(chunk)-progressTailMaxBytes:]...)
		return
	}
	total := len(w.tail) + len(chunk)
	if total > progressTailMaxBytes {
		drop := total - progressTailMaxBytes
		copy(w.tail, w.tail[drop:])
		w.tail = w.tail[:len(w.tail)-drop]
	}
	w.tail = append(w.tail, chunk...)
}

func (w *boundedJobOutput) takeProgressSnapshotLocked(force, closeAfter bool) (progressSnapshot, bool) {
	if w.emit == nil || w.emitClosed {
		return progressSnapshot{}, false
	}
	if w.bytes <= w.lastEmitBytes {
		if closeAfter {
			w.emitClosed = true
			w.emit = nil
			w.tail = nil
		}
		return progressSnapshot{}, false
	}
	now := w.now()
	if !force && !w.lastEmitAt.IsZero() && now.Sub(w.lastEmitAt) < w.interval() {
		return progressSnapshot{}, false
	}
	tailCopy := append([]byte(nil), w.tail...)
	snap := progressSnapshot{
		emit:      w.emit,
		toolUseID: w.toolUseID,
		bytes:     w.bytes,
		tail:      tailCopy,
	}
	w.lastEmitAt = now
	w.lastEmitBytes = w.bytes
	if closeAfter {
		w.emitClosed = true
		w.emit = nil
		w.tail = nil
	}
	return snap, true
}

func safeProgressTail(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// Drop up to 3 leading UTF-8 continuation bytes left over from rolling truncation.
	start := 0
	for start < len(raw) && start < 4 && !utf8.RuneStart(raw[start]) {
		start++
	}
	b := trimIncompleteUTF8End(raw[start:])
	if len(b) == 0 {
		return ""
	}
	s := string(b)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return scrubRunSecrets(s)
}

func emitJobProgress(snap progressSnapshot) {
	if snap.emit == nil {
		return
	}
	payload := jobProgressPayload{
		KudetaProgress: 1,
		ToolUseID:      snap.toolUseID,
		Bytes:          snap.bytes,
		Tail:           safeProgressTail(snap.tail),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return
	}
	snap.emit(actool.ProgressInfo{Message: string(encoded)})
}

// flushProgress emits any buffered tail bytes that were throttled during Write.
func (w *boundedJobOutput) flushProgress() {
	if w == nil {
		return
	}
	w.mu.Lock()
	snap, ok := w.takeProgressSnapshotLocked(true, false)
	w.mu.Unlock()
	if ok {
		emitJobProgress(snap)
	}
}

// closeProgress flushes any unemitted bytes and detaches the progress emitter.
func (w *boundedJobOutput) closeProgress() {
	if w == nil {
		return
	}
	w.mu.Lock()
	snap, ok := w.takeProgressSnapshotLocked(true, true)
	w.mu.Unlock()
	if ok {
		emitJobProgress(snap)
	}
}

func (w *boundedJobOutput) Write(p []byte) (int, error) {
	var (
		snap   progressSnapshot
		doEmit bool
	)
	w.mu.Lock()
	if w.err != nil {
		err := w.err
		w.mu.Unlock()
		return 0, err
	}
	overflow := int64(len(p)) > executionOutputLimit-w.bytes
	if overflow {
		p = p[:executionOutputLimit-w.bytes]
	}
	n, err := w.file.Write(p)
	w.bytes += int64(n)
	_, _ = w.digest.Write(p[:n])
	if n > 0 && w.emit != nil && !w.emitClosed {
		w.appendTailLocked(p[:n])
		snap, doEmit = w.takeProgressSnapshotLocked(false, false)
	}
	if err == nil && overflow {
		err = errOutputLimit
	}
	if err != nil {
		w.err = err
		w.cancel(err)
	}
	w.mu.Unlock()

	if doEmit {
		emitJobProgress(snap)
	}
	return n, err
}

func decodeJobInput(in json.RawMessage, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(in))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("expected exactly one JSON object")
	}
	return nil
}

type commandJobInput struct {
	Command     string `json:"command"`
	Description string `json:"description"`
	TimeoutMS   *int64 `json:"timeout_ms"`
	YieldMS     *int64 `json:"yield_ms"`
	Background  bool   `json:"run_in_background"`
}

const commandPreviewBytes = 512

func minimizeJobPreview(record *db.ExecutionJob) {
	record.Command = scrubRunSecrets(record.Command)
	if len(record.Command) > commandPreviewBytes {
		record.Command = strings.Clone(runTextPreview(record.Command, commandPreviewBytes))
	}
	record.Description = scrubRunSecrets(record.Description)
}

func (g *executionJobs) start(ctx context.Context, input commandJobInput, monitor bool, tc *actool.ToolContext) (*executionJob, error) {
	if strings.TrimSpace(input.Command) == "" || len(input.Command) > 16384 || len(input.Description) > 1024 {
		return nil, errors.New("command must contain 1 to 16384 bytes; description is limited to 1024 bytes")
	}
	timeout := int64(300000)
	if monitor {
		timeout = 0
	}
	if input.TimeoutMS != nil {
		timeout = *input.TimeoutMS
	}
	if timeout < 0 || timeout > 3600000 || (!monitor && timeout == 0) {
		return nil, errors.New("timeout_ms must be 1 to 3600000; only Monitor permits 0 until run cleanup")
	}
	if (monitor || input.Background) && !g.backgroundAllowed {
		return nil, errors.New("background execution requires the TaskOutput tool in this run")
	}
	if input.YieldMS != nil && (*input.YieldMS < 0 || *input.YieldMS > 60000) {
		return nil, errors.New("yield_ms must be 0 to 60000")
	}
	taskID, convID, err := jobOwner(g.info)
	if err != nil {
		return nil, err
	}
	var toolUseID string
	var tcEnv []string
	var emitFn func(actool.ProgressInfo)
	if tc != nil {
		toolUseID = tc.ToolUseID
		tcEnv = tc.Env
		emitFn = tc.Emit
	}
	record := db.ExecutionJob{
		TaskID: taskID, ConversationID: convID, RunID: g.info.RunID, AgentKey: g.info.AgentKey,
		IntentID: g.info.IntentID, RuntimeAgentID: g.info.AgentID, AgentGeneration: g.info.AgentGeneration,
		ToolUseID: toolUseID, WorkingDir: g.workdir, WorkspaceKey: g.info.WorkspaceKey(),
		Command: input.Command, Description: input.Description, Kind: "command", Status: "running",
	}
	minimizeJobPreview(&record)
	if monitor {
		record.Kind = "monitor"
	}
	g.mu.Lock()
	if g.closed || g.ctx.Err() != nil || ctx.Err() != nil {
		g.mu.Unlock()
		return nil, errors.New("agent run is no longer active")
	}
	jobCtx, cancel := context.WithCancelCause(g.ctx)
	deadline, _ := ctx.Deadline()
	if timeout > 0 {
		if limit := time.Now().Add(time.Duration(timeout) * time.Millisecond); deadline.IsZero() || limit.Before(deadline) {
			deadline = limit
		}
	}
	timeoutCancel := func() {}
	if !deadline.IsZero() {
		jobCtx, timeoutCancel = context.WithDeadline(jobCtx, deadline)
	}
	id := "job_" + rand.Text()
	outputPath := filepath.Join("cmd-output", "jobs", id+".log")
	output, err := g.root.OpenFile(outputPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		g.mu.Unlock()
		cancel(err)
		timeoutCancel()
		return nil, err
	}
	record.ID, record.OutputPath, record.StartedAt = id, outputPath, time.Now().UTC()
	if deadline, ok := jobCtx.Deadline(); ok {
		record.Deadline = &deadline
	}
	writer := newBoundedJobOutput(output, sha256.New(), cancel, toolUseID, emitFn)
	job := &executionJob{record: record, cancel: cancel, done: make(chan struct{}), stopProgress: writer.closeProgress}
	g.jobs[id] = job
	g.mu.Unlock()
	persistCtx, persistCancel := context.WithTimeout(jobCtx, 5*time.Second)
	stopCancel := context.AfterFunc(ctx, persistCancel)
	err = g.store.CreateExecutionJob(persistCtx, &record)
	stopCancel()
	persistCancel()
	if err != nil {
		reason := "admission_failed"
		if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			reason = "timeout"
		}
		g.finish(job, writer, nil, err, reason)
		cancel(err)
		timeoutCancel()
		return job, nil
	}
	cmd := exec.CommandContext(jobCtx, "/usr/local/opsec/bin/bash", "-c", input.Command)
	cmd.Dir = g.workdir
	// The sandbox wrapper receives only its channel and public execution settings.
	cmd.Env = make([]string, 0, len(tcEnv)+10)
	cmd.Env = append(cmd.Env, "PATH="+os.Getenv("PATH"), "LANG=C.UTF-8", "TERM=dumb", "PAGER=cat", "GIT_PAGER=cat")
	for _, key := range []string{"LC_ALL", "TZ", "OPSEC", "OPSEC_JITTER_MS", "OPSEC_PAUSE_PCT"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, tcEnv...)
	cmd.Stdout, cmd.Stderr = writer, writer
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error { return stopJobProcess(cmd.Process) }
	err = configureJobProcess(cmd)
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		reason := "spawn_failed"
		if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			reason = "timeout"
		} else if jobCtx.Err() != nil {
			reason = "run_closed"
		}
		g.finish(job, writer, nil, err, reason)
		cancel(err)
		timeoutCancel()
		return job, nil
	}
	go func() {
		err := cmd.Wait()
		cause := context.Cause(jobCtx)
		reason := "exit"
		if errors.Is(writer.err, errOutputLimit) {
			reason = "output_limit"
		} else if writer.err != nil {
			reason = "output_error"
		} else if errors.Is(cause, context.DeadlineExceeded) {
			reason = "timeout"
		} else if errors.Is(cause, errJobStopped) {
			reason = "stopped"
		} else if cause != nil {
			reason = "run_closed"
		}
		g.finish(job, writer, cmd.ProcessState, err, reason)
		cancel(nil)
		timeoutCancel()
	}()
	return job, nil
}

func (g *executionJobs) finish(job *executionJob, output *boundedJobOutput, state *os.ProcessState, processErr error, reason string) {
	output.flushProgress()
	if err := output.file.Close(); err != nil && output.err == nil {
		output.err = err
		reason = "output_error"
	}
	record, _ := job.snapshot()
	record.Status = "completed"
	switch reason {
	case "timeout":
		record.Status = "timed_out"
	case "stopped", "run_closed":
		record.Status = "cancelled"
	case "spawn_failed", "output_limit", "output_error":
		record.Status = "failed"
	default:
		if processErr != nil {
			record.Status = "failed"
		}
	}
	if state != nil && state.Exited() {
		code := state.ExitCode()
		record.ExitCode = &code
	}
	ended := time.Now().UTC()
	record.EndedAt = &ended
	record.TerminationReason = reason
	record.OutputBytes = output.bytes
	record.OutputSHA256 = hex.EncodeToString(output.digest.Sum(nil))
	if output.err != nil {
		record.Error = output.err.Error()
	} else if processErr != nil {
		record.Error = processErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := g.store.FinishExecutionJob(ctx, &record)
	cancel()
	job.mu.Lock()
	job.record = record
	job.persistErr = err
	job.mu.Unlock()
	close(job.done)
	select {
	case g.settled <- struct{}{}:
	default:
	}
}

func (g *executionJobs) close() {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	if deadline, ok := g.ctx.Deadline(); ok && !time.Now().Before(deadline) {
		g.cancel(context.DeadlineExceeded)
	} else {
		g.cancel(errRunClosed)
	}
	jobs := make([]*executionJob, 0, len(g.jobs))
	for _, job := range g.jobs {
		jobs = append(jobs, job)
	}
	g.mu.Unlock()
	defer g.root.Close()
	// One cleanup budget for the whole group: WaitDelay plus receipt storage.
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for _, job := range jobs {
		select {
		case <-job.done:
		case <-timer.C:
			return
		}
	}
}

func (g *executionJobs) wait(ctx context.Context, job *executionJob, duration time.Duration) bool {
	if duration <= 0 {
		select {
		case <-job.done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-job.done:
		return true
	case <-ctx.Done():
		return false
	case <-g.ctx.Done():
		return false
	case <-timer.C:
		return false
	}
}

type executionJobResult struct {
	Job              db.ExecutionJob `json:"job"`
	Verdict          string          `json:"verdict"`
	ReceiptPersisted bool            `json:"receipt_persisted"`
	Integrity        string          `json:"output_integrity,omitempty"`
	Output           string          `json:"output,omitempty"`
	Encoding         string          `json:"output_encoding,omitempty"`
	Offset           int64           `json:"offset_bytes,omitempty"`
	NextOffset       int64           `json:"next_offset_bytes"`
	Truncated        bool            `json:"truncated,omitempty"`
	PreviewTruncated bool            `json:"preview_truncated,omitempty"`
	ObservedBytes    int64           `json:"observed_bytes,omitempty"`
	ObservedSHA256   string          `json:"observed_sha256,omitempty"`
	Error            string          `json:"error,omitempty"`
}

func (r *executionJobResult) trimPreviews() {
	r.Job.Command = runTextPreview(r.Job.Command, commandPreviewBytes)
	r.Job.Description = runTextPreview(r.Job.Description, 512)
	r.Job.Error = runTextPreview(r.Job.Error, 512)
	r.Error = runTextPreview(r.Error, 512)
	r.PreviewTruncated = true
}

func jobJSONResult(value any, isError bool) actool.Result {
	data, err := json.Marshal(value)
	if len(data) > structuredJSONLimit {
		if receipt, ok := value.(executionJobResult); ok {
			output := receipt.Output
			receipt.Output = ""
			budget, budgetErr := receipt.outputBudget()
			if budgetErr != nil {
				return actool.Errorf(budgetErr.Error())
			}
			receipt.Output = output
			if receipt.Encoding == "base64" {
				if len(output) > budget {
					receipt.Output = output[:budget/4*4]
					receipt.NextOffset = receipt.Offset + int64(base64.StdEncoding.DecodedLen(len(receipt.Output)))
				}
			} else {
				receipt.Output = output[:len(jsonTextPage([]byte(output), budget))]
				receipt.NextOffset = receipt.Offset + int64(len(receipt.Output))
			}
			receipt.Truncated = receipt.Truncated || len(receipt.Output) < len(output)
			data, err = json.Marshal(receipt)
		}
	}
	if err != nil {
		return actool.Errorf("cannot encode process result")
	}
	if len(data) > structuredJSONLimit {
		return actool.Errorf("process receipt exceeds the inline evidence limit; no verification verdict is available")
	}
	result := actool.Text(string(data))
	result.IsError = isError
	return result
}

func processResult(job *executionJob, receipt executionJobResult, isError bool) actool.Result {
	result := jobJSONResult(receipt, false)
	if result.IsError {
		return result
	}
	result.IsError = isError
	if job != nil && receipt.Job.Status != "running" && receipt.ReceiptPersisted && receipt.Error == "" && receipt.Integrity == "verified" {
		job.mu.Lock()
		job.inspected = true
		job.mu.Unlock()
	}
	return result
}

// JSON escapes control and HTML characters, and U+2028/U+2029, as six bytes.
func jsonTextPage(data []byte, budget int) []byte {
	if len(data) <= budget/6 {
		return data
	}
	for i := 0; i < len(data); {
		r, n := utf8.DecodeRune(data[i:])
		switch {
		case r == '"' || r == '\\':
			budget -= 2
		case r < 0x20 || r == '<' || r == '>' || r == '&' || r == '\u2028' || r == '\u2029':
			budget -= 6
		default:
			budget -= n
		}
		if budget < 0 {
			return data[:i]
		}
		i += n
	}
	return data
}

func (r *executionJobResult) outputBudget() (int, error) {
	header, err := json.Marshal(r)
	if len(header) > structuredJSONLimit-1024 {
		r.trimPreviews()
		header, err = json.Marshal(r)
	}
	if err != nil {
		return 0, err
	}
	// Reserve space for the observed SHA-256, sizes, encoding and page flags.
	budget := structuredJSONLimit - len(header) - 512
	if budget < 6 {
		return 0, errors.New("process receipt leaves no safe inline output budget")
	}
	return budget, nil
}

func (g *executionJobs) readOutput(record db.ExecutionJob, offset, maxBytes int64) (executionJobResult, error) {
	result := executionJobResult{Job: record, Verdict: "unverified", ReceiptPersisted: true, Offset: offset, Integrity: "unsealed"}
	budget, err := result.outputBudget()
	if err != nil {
		return result, err
	}
	maxBytes = min(maxBytes, int64(budget))
	file, err := g.root.OpenFile(record.OutputPath, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return result, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() || info.Size() > executionOutputLimit || offset < 0 || offset > info.Size() {
		return result, errors.New("output is not a bounded regular artifact or offset is past its end")
	}
	digest := sha256.New()
	reader := io.TeeReader(io.NewSectionReader(file, 0, info.Size()), digest)
	if _, err = io.CopyN(io.Discard, reader, offset); err != nil {
		return result, err
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes))
	if err != nil {
		return result, err
	}
	if _, err = io.Copy(io.Discard, reader); err != nil {
		return result, err
	}
	result.ObservedBytes = info.Size()
	result.ObservedSHA256 = hex.EncodeToString(digest.Sum(nil))
	if record.OutputSHA256 != "" {
		if result.ObservedSHA256 != record.OutputSHA256 || info.Size() != record.OutputBytes {
			return result, errors.New("output artifact no longer matches its terminal receipt")
		}
		result.Integrity = "verified"
	}
	if utf8.Valid(data) && bytes.IndexByte(data, 0x7f) < 0 {
		data = jsonTextPage(data, budget)
		result.Encoding = "utf-8"
		result.Output = string(data)
	} else {
		data = data[:min(len(data), budget/4*3)]
		result.Encoding = "base64"
		result.Output = base64.StdEncoding.EncodeToString(data)
	}
	result.NextOffset = offset + int64(len(data))
	result.Truncated = result.NextOffset < info.Size()
	return result, nil
}

// jsonTextTailPage returns the longest UTF-8 suffix of data whose JSON-escaped
// length fits within budget bytes.
func jsonTextTailPage(data []byte, budget int) []byte {
	if budget <= 0 || len(data) == 0 {
		return nil
	}
	if len(data) <= budget/6 {
		return data
	}
	i := len(data)
	for i > 0 {
		r, n := utf8.DecodeLastRune(data[:i])
		var cost int
		switch {
		case r == '"' || r == '\\':
			cost = 2
		case r < 0x20 || r == '<' || r == '>' || r == '&' || r == '\u2028' || r == '\u2029':
			cost = 6
		default:
			cost = n
		}
		if budget-cost < 0 {
			return data[i:]
		}
		budget -= cost
		i -= n
	}
	return data
}

func isPrintableUTF8(data []byte) bool {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0x7f) >= 0 {
		return false
	}
	if len(data) == 0 {
		return true
	}
	ctrl := 0
	for _, b := range data {
		if b == 0 {
			return false
		}
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' && b != 0x1b {
			ctrl++
		}
	}
	return ctrl*20 <= len(data) // <= 5% control bytes
}

// readInitialOutput reads output right after command() finishes. Because
// boundedJobOutput already computed OutputSHA256 in-process, it verifies the
// artifact size and skips a redundant full-file re-hash. When printable UTF-8
// output exceeds maxBytes, it slices 60% head + 40% tail so EOF errors and
// summaries are immediately visible.
func (g *executionJobs) readInitialOutput(record db.ExecutionJob, maxBytes int64) (executionJobResult, error) {
	result := executionJobResult{Job: record, Verdict: "unverified", ReceiptPersisted: true, Offset: 0, Integrity: "unsealed"}
	budget, err := result.outputBudget()
	if err != nil {
		return result, err
	}
	maxBytes = min(maxBytes, int64(budget))
	file, err := g.root.OpenFile(record.OutputPath, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return result, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return result, err
	}
	if !info.Mode().IsRegular() || info.Size() > executionOutputLimit {
		return result, errors.New("output is not a bounded regular artifact or offset is past its end")
	}
	if record.OutputSHA256 != "" {
		if info.Size() != record.OutputBytes {
			return result, errors.New("output artifact no longer matches its terminal receipt")
		}
		result.ObservedBytes = info.Size()
		result.ObservedSHA256 = record.OutputSHA256
		result.Integrity = "verified"
	} else {
		result.ObservedBytes = info.Size()
	}

	if info.Size() <= maxBytes {
		data, err := io.ReadAll(io.LimitReader(file, info.Size()))
		if err != nil {
			return result, err
		}
		if utf8.Valid(data) && bytes.IndexByte(data, 0x7f) < 0 {
			data = jsonTextPage(data, budget)
			result.Encoding = "utf-8"
			result.Output = string(data)
		} else {
			data = data[:min(len(data), budget/4*3)]
			result.Encoding = "base64"
			result.Output = base64.StdEncoding.EncodeToString(data)
		}
		result.NextOffset = int64(len(data))
		result.Truncated = result.NextOffset < info.Size()
		return result, nil
	}

	// Output exceeds maxBytes: probe head (60%) and tail (40%).
	headRawLen := (maxBytes * 60) / 100
	tailRawLen := maxBytes - headRawLen
	headBuf := make([]byte, headRawLen)
	headN, err := io.ReadFull(io.NewSectionReader(file, 0, headRawLen), headBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return result, err
	}
	headBuf = headBuf[:headN]

	tailStart := info.Size() - tailRawLen
	if tailStart < int64(headN) {
		tailStart = int64(headN)
	}
	tailBuf := make([]byte, info.Size()-tailStart)
	tailN, err := io.ReadFull(io.NewSectionReader(file, tailStart, int64(len(tailBuf))), tailBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return result, err
	}
	tailBuf = tailBuf[:tailN]

	// Trim partial UTF-8 runes at slice boundaries before checking printability.
	headClean := trimIncompleteUTF8End(headBuf)
	tailClean := trimIncompleteUTF8Start(tailBuf)

	if isPrintableUTF8(headClean) && isPrintableUTF8(tailClean) {
		const markerOverhead = 96
		avail := budget - markerOverhead
		if avail < 64 {
			avail = budget
		}
		headBudget := (avail * 60) / 100
		tailBudget := avail - headBudget
		headSlice := jsonTextPage(headClean, headBudget)
		tailSlice := jsonTextTailPage(tailClean, tailBudget)
		omitted := info.Size() - int64(len(headSlice)) - int64(len(tailSlice))
		if omitted < 0 {
			omitted = 0
		}
		marker := fmt.Sprintf("\n...[%d bytes omitted; use TaskOutput(offset_bytes=%d) to read middle]...\n", omitted, len(headSlice))
		result.Encoding = "utf-8"
		result.Output = string(headSlice) + marker + string(tailSlice)
		result.NextOffset = int64(len(headSlice))
		result.Truncated = true
		return result, nil
	}

	// Binary or control-heavy stream: keep exact sequential head paging so
	// callers paginating with TaskOutput(offset_bytes=next_offset_bytes) lose
	// zero bytes.
	seqBuf := make([]byte, maxBytes)
	seqN, err := io.ReadFull(io.NewSectionReader(file, 0, maxBytes), seqBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return result, err
	}
	data := seqBuf[:seqN]
	if utf8.Valid(data) && bytes.IndexByte(data, 0x7f) < 0 {
		data = jsonTextPage(data, budget)
		result.Encoding = "utf-8"
		result.Output = string(data)
	} else {
		data = data[:min(len(data), budget/4*3)]
		result.Encoding = "base64"
		result.Output = base64.StdEncoding.EncodeToString(data)
	}
	result.NextOffset = int64(len(data))
	result.Truncated = result.NextOffset < info.Size()
	return result, nil
}

func trimIncompleteUTF8End(b []byte) []byte {
	n := len(b)
	for i := 1; i <= 4 && i <= n; i++ {
		if utf8.RuneStart(b[n-i]) {
			r, size := utf8.DecodeRune(b[n-i:])
			if r == utf8.RuneError && size == 1 && i < 4 {
				return b[:n-i]
			}
			return b
		}
	}
	return b
}

func trimIncompleteUTF8Start(b []byte) []byte {
	for i := 0; i < len(b) && i < 4; i++ {
		if utf8.RuneStart(b[i]) {
			return b[i:]
		}
	}
	return b
}

func (g *executionJobs) command(ctx context.Context, in json.RawMessage, monitor bool, tc *actool.ToolContext) (actool.Result, error) {
	var input commandJobInput
	if err := decodeJobInput(in, &input); err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}
	job, err := g.start(ctx, input, monitor, tc)
	if err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}
	if job.stopProgress != nil {
		defer job.stopProgress()
	}
	if !monitor && !input.Background {
		wait := 30 * time.Second
		if input.YieldMS != nil {
			wait = time.Duration(*input.YieldMS) * time.Millisecond
		}
		if !g.backgroundAllowed {
			wait = time.Hour
		}
		if !g.wait(ctx, job, wait) && (ctx.Err() != nil || g.ctx.Err() != nil) {
			record, _ := job.snapshot()
			return actool.Errorf("KUDETA platform control: run cancelled or deadline reached while waiting for process " + record.ID), nil
		}
	}
	record, persistErr := job.snapshot()
	result := executionJobResult{Job: record, Verdict: "unverified", ReceiptPersisted: persistErr == nil}
	if record.Status != "running" {
		result, err = g.readInitialOutput(record, 16384)
		result.ReceiptPersisted = persistErr == nil
	}
	if persistErr != nil {
		err = errors.New("terminal receipt was not persisted")
	}
	if err != nil {
		result.Error = err.Error()
	}
	failed := err != nil || (record.Status != "running" && record.Status != "completed")
	return processResult(job, result, failed), nil
}

type jobLookupInput struct {
	TaskID      string `json:"task_id"`
	Block       bool   `json:"block"`
	TimeoutMS   *int64 `json:"timeout_ms"`
	OffsetBytes int64  `json:"offset_bytes"`
	MaxBytes    *int64 `json:"max_bytes"`
}

func (g *executionJobs) lookup(ctx context.Context, in json.RawMessage, stop bool) (actool.Result, error) {
	var input jobLookupInput
	if err := decodeJobInput(in, &input); err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}
	if stop && input.TaskID == "" {
		return g.stopAll(ctx)
	}
	wait := int64(30000)
	if input.TimeoutMS != nil {
		wait = *input.TimeoutMS
		if !stop && wait > 0 {
			input.Block = true
		}
	}
	maxBytes := int64(16384)
	if input.MaxBytes != nil {
		maxBytes = *input.MaxBytes
	}
	if wait < 0 || wait > 60000 || maxBytes < 1 || maxBytes > 65536 || input.OffsetBytes < 0 {
		return actool.Errorf("KUDETA platform control: wait must be 0 to 60000 ms; page size 1 to 65536 bytes; offset nonnegative"), nil
	}
	g.mu.Lock()
	job := g.jobs[input.TaskID]
	g.mu.Unlock()
	if stop && job == nil {
		return actool.Errorf("KUDETA platform control: only this run may stop its own process"), nil
	}
	if job != nil {
		if stop {
			job.cancel(errJobStopped)
			input.Block = true
			wait = 5000
		}
		if input.Block {
			if !g.wait(ctx, job, time.Duration(wait)*time.Millisecond) && (ctx.Err() != nil || g.ctx.Err() != nil) {
				return actool.Errorf("KUDETA platform control: run cancelled or deadline reached while waiting for process " + input.TaskID), nil
			}
		}
	}
	var record *db.ExecutionJob
	var err, persistErr error
	if job != nil {
		value, persistErrValue := job.snapshot()
		record = &value
		persistErr = persistErrValue
	} else {
		record, err = g.store.GetExecutionJob(ctx, input.TaskID, g.info.WorkspaceKey())
		if record != nil {
			minimizeJobPreview(record)
		}
	}
	if err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}
	if record == nil {
		return actool.Errorf("KUDETA platform control: process was not found in this workspace"), nil
	}
	result := executionJobResult{Job: *record, Verdict: "unverified"}
	if !stop {
		result, err = g.readOutput(*record, input.OffsetBytes, maxBytes)
	}
	result.ReceiptPersisted = persistErr == nil
	if persistErr != nil {
		err = errors.New("terminal receipt was not persisted")
	}
	if err != nil {
		result.Error = err.Error()
	}
	return processResult(job, result, err != nil), nil
}

func (g *executionJobs) list(ctx context.Context) (actool.Result, error) {
	jobs, err := g.store.ListExecutionJobs(ctx, g.info.WorkspaceKey())
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	observations := make([]processObservation, 0, len(jobs))
	for _, record := range jobs {
		observations = append(observations, observeProcess(record, true))
	}
	return jobJSONResult(map[string]any{"jobs": observations, "verdict": "unverified", "limit": 50, "possibly_truncated": len(jobs) == 50}, false), nil
}

func (g *executionJobs) unsettled() ([]*executionJob, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var running []*executionJob
	var unread []string
	for id, job := range g.jobs {
		job.mu.Lock()
		if job.record.Kind != "monitor" {
			if job.record.Status == "running" {
				running = append(running, job)
			} else if !job.inspected {
				// Skip unread-receipt Stop rejection for silent 0-byte exit_code==0 jobs.
				if job.record.Status == "completed" && job.record.OutputBytes == 0 && job.record.ExitCode != nil && *job.record.ExitCode == 0 {
					// Nothing to inspect.
				} else {
					unread = append(unread, id)
				}
			}
		}
		job.mu.Unlock()
	}
	return running, unread
}

func (g *executionJobs) stopAll(ctx context.Context) (actool.Result, error) {
	g.mu.Lock()
	jobs := make([]*executionJob, 0, len(g.jobs))
	for _, job := range g.jobs {
		job.cancel(errJobStopped)
		jobs = append(jobs, job)
	}
	g.mu.Unlock()
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	results := make([]processObservation, 0, min(len(jobs), 50))
	failed := false
	for _, job := range jobs {
		if !g.wait(waitCtx, job, 5*time.Second) {
			failed = true
		}
		record, err := job.snapshot()
		if err != nil {
			failed = true
		}
		if len(results) < 50 {
			results = append(results, observeProcess(record, err == nil))
		}
	}
	return jobJSONResult(map[string]any{"jobs": results, "total_jobs": len(jobs), "limit": 50, "possibly_truncated": len(jobs) > 50, "cancellation_requested": true, "verdict": "unverified"}, failed), nil
}
