// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
	"github.com/jackc/pgx/v5/pgconn"
)

// Activity writes can fail on transient contention or because the parent
// exploration disappeared underneath a worker. The helpers below classify the
// failure and keep one aggregate record per task instead of silently losing it.

func isFKViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

func dropReason(err error) string {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return "write_error"
	}
	switch pgErr.Code {
	case "23503":
		return "fk_violation(23503, parent exploration does not exist)"
	case "23505":
		return "unique_violation(23505)"
	default:
		return "pg_error(" + pgErr.Code + ")"
	}
}

// bumpDrop counts activity rows lost for one task.
func (e *Engine) bumpDrop(taskID string) int64 {
	slot, _ := e.dropCnt.LoadOrStore(taskID, new(int64))
	return atomic.AddInt64(slot.(*int64), 1)
}

// preview flattens newlines and keeps at most n runes for one-line logging.
func preview(s string, n int) string {
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

const (
	// modelErrorRetries is the number of replays granted to a work that ended in
	// a provider-side model error. A pause, kill, cancellation or settlement
	// short-circuits the replays.
	modelErrorRetries      = 2
	modelErrorRetryBackoff = 3 * time.Second

	// workControlWaitTimeout bounds how long a control request blocks the HTTP
	// caller after it has already requested the cancellation.
	workControlWaitTimeout = 30 * time.Second
)

// errWorkControlConflict marks a control request that could not attach to a
// live work, either because none exists or because another action won.
var errWorkControlConflict = errors.New("work control conflict")

// retryableWorkerModelError is true only for a plain model error. Errors already
// processed by the task router (quota rotation) must not replay the intent.
func retryableWorkerModelError(reason harness.TerminalReason, err error) bool {
	return reason == harness.ReasonModelError && !isTaskLLMRuntimeError(err)
}

// Engine runs the planner and worker loops for every active task, tracks their
// contexts and counters, and exposes the control surface used by HTTP and the
// planner tools. Planner and worker instances come from the installed resolver
// and may change while a task is alive; the loops idle until one resolves.
type Engine struct {
	m        *Manager
	debounce time.Duration
	bc       *Broadcaster

	started      sync.Map // task id -> admitted loop set
	lastAct      sync.Map // task id -> unix second of the last activity
	llmCalls     sync.Map // task id -> *int64, provider calls currently running
	llmCallGen   sync.Map // task id -> *int64, monotonic counter incremented in EndLLMCall
	awaitHelpers sync.Map // task id -> *int64, active bounded await-helper workers
	goalFP       sync.Map // task id -> open-goal fingerprint of the last round
	paused       sync.Map // task id -> user pause flag
	deleting     sync.Map // task id -> delete barrier
	dropCnt      sync.Map // task id -> *int64, lost activity rows

	// workerWake holds per-task broadcast channels closed and replaced on wake
	// so idle workers wake immediately without stealing plannerLoop's t.notify.
	workerWakeMu sync.Mutex
	workerWake   map[string]chan struct{}

	// deleteMu makes barrier installation atomic with operation admission.
	deleteMu sync.RWMutex

	// runtimes owns every long-lived goroutine of a task. Deletion cancels the
	// runtime context and waits for the wait group before dropping the record.
	runtimeMu sync.Mutex
	runtimes  map[string]*taskRuntime

	// execMu guards the one-shot per-task execution context. The context is
	// shared by planner and worker runs and recreated after a pause.
	execMu     sync.Mutex
	execCancel map[string]context.CancelCauseFunc
	execCtx    map[string]context.Context

	// workMu guards per-intent control handles. A handle exists only while the
	// intent executes and is removed before its final state is written.
	workMu sync.Mutex
	work   map[int64]*workExecution

	steerMu  sync.Mutex
	steerBox map[int64][]string

	claimLimitMu  sync.Mutex
	claimLimitLog map[string]time.Time

	plannerRound sync.Map // task id -> round counter

	// Timeout settlement state. settling is the gate read by both loops;
	// deadline/stamped/coordStarted are the per-run clock bookkeeping.
	settling     sync.Map
	deadline     sync.Map
	stamped      sync.Map
	inflight     sync.Map // task id -> *int64, admitted planner/worker operations
	coordStarted sync.Map

	resolve              func(*Task) (*agent.Planner, *agent.Worker)
	resolveAuthoritative bool
	readiness            func() bool
	cancelChat           func(taskID string, cause error) bool
	onTaskEvent          func(taskID string)
}

type taskRuntime struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type workExecution struct {
	cancel context.CancelCauseFunc
	done   chan error
	action string
}

// runtimeWork collects message ids demonstrated to be in this run so the
// terminal transition can acknowledge them atomically.
type runtimeWork struct {
	actor db.RuntimeActor
	mu    sync.Mutex
	ids   []int64
	// held ids were delivered with the launch turn but are not acked until a
	// model turn proves the session consumed them.
	held []int64
}

func (r *runtimeWork) hold(ids []int64) {
	if r == nil || len(ids) == 0 {
		return
	}
	r.mu.Lock()
	r.held = append(r.held, ids...)
	r.mu.Unlock()
}

// markConsumed promotes held launch ids after the first model turn.
func (r *runtimeWork) markConsumed() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.ids = append(r.ids, r.held...)
	r.held = nil
	r.mu.Unlock()
}

func (r *runtimeWork) consume(ids ...int64) {
	if r == nil || len(ids) == 0 {
		return
	}
	r.mu.Lock()
	r.ids = append(r.ids, ids...)
	r.mu.Unlock()
}

func (r *runtimeWork) consumed() []int64 {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]int64(nil), r.ids...)
	return out
}

func NewEngine(m *Manager) *Engine {
	return &Engine{
		m:          m,
		debounce:   800 * time.Millisecond,
		bc:         NewBroadcaster(),
		execCancel: map[string]context.CancelCauseFunc{},
		execCtx:    map[string]context.Context{},
		work:       map[int64]*workExecution{},
		steerBox:   map[int64][]string{},
		runtimes:   map[string]*taskRuntime{},
		workerWake: map[string]chan struct{}{},
	}
}

func (e *Engine) nextPlannerRound(taskID string) int {
	slot, _ := e.plannerRound.LoadOrStore(taskID, 0)
	round := slot.(int) + 1
	e.plannerRound.Store(taskID, round)
	return round
}

// ---------------------------------------------------------------- task pause

// Pause marks the task paused and cancels the run currently using its execution
// context. cause identifies the control path that requested the stop.
func (e *Engine) Pause(taskID string, cause error) {
	e.paused.Store(taskID, true)
	e.cancelExec(taskID, cause)
}

// BeginDelete installs the execution barrier before files and rows are removed.
// The pause it installs is temporary and does not mean the user paused.
func (e *Engine) BeginDelete(taskID string) bool {
	e.deleteMu.Lock()
	if _, exists := e.deleting.LoadOrStore(taskID, true); exists {
		e.deleteMu.Unlock()
		return false
	}
	e.paused.Store(taskID, true)
	e.deleteMu.Unlock()
	e.cancelExec(taskID, agent.AbortTaskDeleted)
	return true
}

// AbortDelete releases a failed delete. keepPaused restores a pause that was
// already persisted before the barrier; otherwise the temporary pause is gone.
func (e *Engine) AbortDelete(taskID string, keepPaused bool) {
	e.deleteMu.Lock()
	if !e.IsDeleting(taskID) {
		e.deleteMu.Unlock()
		return
	}
	e.deleting.Delete(taskID)
	if !keepPaused {
		e.paused.Delete(taskID)
	}
	e.deleteMu.Unlock()
	if !keepPaused && e.m != nil {
		if task, ok := e.m.Task(taskID); ok {
			task.Notify()
		}
	}
}

func (e *Engine) IsDeleting(taskID string) bool {
	_, deleting := e.deleting.Load(taskID)
	return deleting
}

func (e *Engine) registerTaskRoutines(parent context.Context, taskID string, count int) *taskRuntime {
	if parent == nil {
		parent = context.Background()
	}
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	runtime := e.runtimes[taskID]
	if runtime == nil {
		ctx, cancel := context.WithCancel(parent)
		runtime = &taskRuntime{ctx: ctx, cancel: cancel}
		e.runtimes[taskID] = runtime
	}
	runtime.wg.Add(count)
	return runtime
}

func runTaskRoutine(runtime *taskRuntime, fn func(context.Context)) {
	go func() {
		defer runtime.wg.Done()
		fn(runtime.ctx)
	}()
}

// StopTask tears a deleted task down permanently: barrier, cancellation, wait,
// then every runtime and counter entry.
func (e *Engine) StopTask(taskID string) {
	e.deleteMu.Lock()
	e.deleting.Store(taskID, true)
	e.deleteMu.Unlock()

	e.cancelExec(taskID, agent.AbortTaskDeleted)
	e.runtimeMu.Lock()
	runtime := e.runtimes[taskID]
	if runtime != nil {
		runtime.cancel()
	}
	e.runtimeMu.Unlock()
	if runtime != nil {
		runtime.wg.Wait()
	}

	e.execMu.Lock()
	if cancel := e.execCancel[taskID]; cancel != nil {
		cancel(agent.AbortTaskDeleted)
	}
	delete(e.execCancel, taskID)
	delete(e.execCtx, taskID)
	e.execMu.Unlock()

	e.runtimeMu.Lock()
	if e.runtimes[taskID] == runtime {
		delete(e.runtimes, taskID)
	}
	e.runtimeMu.Unlock()

	for _, state := range []*sync.Map{
		&e.started, &e.lastAct, &e.llmCalls, &e.llmCallGen, &e.awaitHelpers, &e.goalFP, &e.paused, &e.dropCnt,
		&e.plannerRound, &e.settling, &e.deadline, &e.stamped, &e.inflight, &e.coordStarted,
	} {
		state.Delete(taskID)
	}
	e.workerWakeMu.Lock()
	if ch := e.workerWake[taskID]; ch != nil {
		close(ch)
		delete(e.workerWake, taskID)
	}
	e.workerWakeMu.Unlock()
	prefix := taskID + ":"
	e.claimLimitMu.Lock()
	for k := range e.claimLimitLog {
		if strings.HasPrefix(k, prefix) {
			delete(e.claimLimitLog, k)
		}
	}
	e.claimLimitMu.Unlock()
	e.deleteMu.Lock()
	e.deleting.Delete(taskID)
	e.deleteMu.Unlock()
}

func (e *Engine) cancelExec(taskID string, cause error) {
	e.execMu.Lock()
	if cancel := e.execCancel[taskID]; cancel != nil {
		cancel(cause)
	}
	e.execMu.Unlock()
}

// Resume lifts a user pause and wakes the planner. While a delete is in flight
// the barrier owns the pause flag and resume must leave it alone.
func (e *Engine) Resume(t *Task) {
	if t == nil {
		return
	}
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if e.IsDeleting(t.ID) {
		return
	}
	e.paused.Delete(t.ID)
	e.WakeWorkers(t.ID)
	t.Notify()
}

func (e *Engine) execContextFor(parent context.Context, taskID string) context.Context {
	if parent == nil {
		parent = context.Background()
	}
	e.execMu.Lock()
	defer e.execMu.Unlock()
	if e.IsPaused(taskID) {
		// A claim that raced the pause must not receive a usable context.
		ctx, cancel := context.WithCancelCause(parent)
		cancel(agent.AbortPausedRaceGuard)
		return ctx
	}
	if ctx := e.execCtx[taskID]; ctx != nil && ctx.Err() == nil {
		return ctx
	}
	ctx, cancel := context.WithCancelCause(parent)
	e.execCtx[taskID] = ctx
	e.execCancel[taskID] = cancel
	return ctx
}

func (e *Engine) IsPaused(taskID string) bool {
	paused, ok := e.paused.Load(taskID)
	return ok && paused.(bool)
}

func (e *Engine) Started(taskID string) bool {
	_, started := e.started.Load(taskID)
	return started
}

func (e *Engine) LastActivity(taskID string) int64 {
	if at, ok := e.lastAct.Load(taskID); ok {
		return at.(int64)
	}
	return 0
}

func (e *Engine) touch(taskID string) { e.lastAct.Store(taskID, time.Now().Unix()) }

// ------------------------------------------------------------- LLM call gauge

// BeginLLMCall/EndLLMCall track actual provider calls, separate from the
// scheduler operation count, so a task whose loops are merely waiting reads as
// idle in the UI.
func (e *Engine) BeginLLMCall(taskID string) {
	slot, _ := e.llmCalls.LoadOrStore(taskID, new(int64))
	atomic.AddInt64(slot.(*int64), 1)
}

func (e *Engine) EndLLMCall(taskID string) {
	e.bumpLLMCallGen(taskID)
	slot, ok := e.llmCalls.Load(taskID)
	if !ok {
		e.notifyTaskEvent(taskID)
		return
	}
	if atomic.AddInt64(slot.(*int64), -1) < 0 {
		atomic.StoreInt64(slot.(*int64), 0)
	}
	e.notifyTaskEvent(taskID)
}

func (e *Engine) bumpLLMCallGen(taskID string) {
	slot, _ := e.llmCallGen.LoadOrStore(taskID, new(int64))
	atomic.AddInt64(slot.(*int64), 1)
}

func (e *Engine) llmCallGeneration(taskID string) int64 {
	if slot, ok := e.llmCallGen.Load(taskID); ok {
		return atomic.LoadInt64(slot.(*int64))
	}
	return 0
}

func (e *Engine) workerWakeChan(taskID string) <-chan struct{} {
	e.workerWakeMu.Lock()
	defer e.workerWakeMu.Unlock()
	if e.workerWake == nil {
		e.workerWake = map[string]chan struct{}{}
	}
	ch := e.workerWake[taskID]
	if ch == nil {
		ch = make(chan struct{})
		e.workerWake[taskID] = ch
	}
	return ch
}

// WakeWorkers broadcasts a wakeup signal to all idle worker goroutines on taskID.
func (e *Engine) WakeWorkers(taskID string) {
	e.workerWakeMu.Lock()
	if ch := e.workerWake[taskID]; ch != nil {
		close(ch)
		e.workerWake[taskID] = make(chan struct{})
	}
	e.workerWakeMu.Unlock()
}

func waitWorkerWake(ctx context.Context, wakeCh <-chan struct{}, fallback time.Duration) bool {
	timer := time.NewTimer(fallback)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return true
	case <-wakeCh:
		return false
	case <-timer.C:
		return false
	}
}

func (e *Engine) ActiveLLMCalls(taskID string) int64 {
	if slot, ok := e.llmCalls.Load(taskID); ok {
		return atomic.LoadInt64(slot.(*int64))
	}
	return 0
}

// ------------------------------------------------------------- work controls

func (e *Engine) registerWork(intentID int64, cancel context.CancelCauseFunc) {
	e.workMu.Lock()
	e.work[intentID] = &workExecution{cancel: cancel, done: make(chan error, 1)}
	e.workMu.Unlock()
}

// detachWork drops the control handle after execution and returns the action a
// concurrent controller may have chosen. The completion callback must run only
// after the terminal state write so a waiting controller can safely clean up.
func (e *Engine) detachWork(intentID int64) (string, func(error)) {
	e.workMu.Lock()
	run := e.work[intentID]
	action := ""
	if run != nil {
		delete(e.work, intentID)
		action = run.action
		run.cancel(agent.AbortWorkFinished)
	}
	e.workMu.Unlock()

	e.steerMu.Lock()
	delete(e.steerBox, intentID)
	e.steerMu.Unlock()

	if run == nil {
		return action, func(error) {}
	}
	return action, func(err error) { run.done <- err }
}

// ControlWork pauses or cancels one intent and waits for its settlement. The
// caller's context and a hard timeout bound the wait; clean-up after the wait
// is the handler's responsibility.
func (e *Engine) ControlWork(ctx context.Context, intentID int64, action string) error {
	if action != "pause" && action != "cancel" {
		return fmt.Errorf("unsupported work action %q", action)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil {
		e.workMu.Unlock()
		return fmt.Errorf("%w: no running task for intent %d (it already finished or was never claimed)", errWorkControlConflict, intentID)
	}
	if run.action != "" {
		busy := run.action
		e.workMu.Unlock()
		return fmt.Errorf(errWorkControlBusyFmt, errWorkControlConflict, intentID, busy)
	}
	run.action = action
	done := run.done
	cause := error(agent.AbortWorkPausedByUser)
	if action == "cancel" {
		cause = agent.AbortWorkCancelledByUser
	}
	run.cancel(cause)
	e.workMu.Unlock()

	timer := time.NewTimer(workControlWaitTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf(errWorkControlWaitFmt, intentID, action, ctx.Err())
	case <-timer.C:
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf(errWorkControlWaitFmt, intentID, action, context.DeadlineExceeded)
	}
}

// releaseWorkControl drops this caller's reservation when it stopped waiting.
// The cancelled work context remains authoritative and still settles the run.
func (e *Engine) releaseWorkControl(intentID int64, run *workExecution, action string) {
	e.workMu.Lock()
	if current := e.work[intentID]; current == run && current.action == action {
		current.action = ""
	}
	e.workMu.Unlock()
}

func transitionIntentState(store *db.ExplorationStore, intentID int64, expected, state string) error {
	changed, err := store.CompareAndSetIntentState(intentID, expected, state)
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: intent %d is no longer in the %s state", db.ErrIntentStateConflict, intentID, expected)
	}
	return nil
}

// isUrgentStopSteer reports explicit stop/abort/cancel interrupts that must
// block the next tool call in PreToolUse. Normal course-correction messages
// (including advice like "stop asking operator, retry probes") return false so
// valid in-flight tool calls are not aborted and instead receive the guidance
// via PostToolUse context injection.
func isUrgentStopSteer(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	if s == "" {
		return false
	}
	switch s {
	case "stop", "abort", "cancel", "halt":
		return true
	}
	for _, prefix := range []string{
		"[stop]", "[abort]", "[cancel]", "[halt]",
		"stop:", "abort:", "cancel:", "halt:",
		"stop immediately", "abort immediately", "cancel immediately",
	} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// SteerWork queues a course correction for the running intent. Standard
// messages are delivered as non-blocking PostToolUse context injection (or at
// Stop on text-only turns); explicit stop/abort/cancel interrupts still block
// in PreToolUse.
func (e *Engine) SteerWork(intentID int64, msg string) error {
	if strings.TrimSpace(msg) == "" {
		return fmt.Errorf("steering message must not be empty")
	}
	e.workMu.Lock()
	running := e.work[intentID] != nil
	e.workMu.Unlock()
	if !running {
		return fmt.Errorf("intent %d currently has no running work (it may have finished or was never claimed)", intentID)
	}
	e.steerMu.Lock()
	e.steerBox[intentID] = append(e.steerBox[intentID], msg)
	e.steerMu.Unlock()
	return nil
}

func (e *Engine) drainSteer(intentID int64) (string, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	queue := e.steerBox[intentID]
	if len(queue) == 0 {
		return "", false
	}
	msg := queue[0]
	if len(queue) == 1 {
		delete(e.steerBox, intentID)
	} else {
		e.steerBox[intentID] = queue[1:]
	}
	return msg, true
}

func (e *Engine) drainUrgentSteer(intentID int64) (string, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	queue := e.steerBox[intentID]
	for i, msg := range queue {
		if !isUrgentStopSteer(msg) {
			continue
		}
		if len(queue) == 1 {
			delete(e.steerBox, intentID)
		} else {
			e.steerBox[intentID] = append(queue[:i], queue[i+1:]...)
		}
		return msg, true
	}
	return "", false
}

func (e *Engine) drainAllSteer(intentID int64) []string {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	queue := e.steerBox[intentID]
	if len(queue) == 0 {
		return nil
	}
	delete(e.steerBox, intentID)
	return queue
}

// postSteerBuffer collects PostToolUse steering messages for unwrapped tools so
// the next LLM request or Stop hook still delivers them.
type postSteerBuffer struct {
	mu   sync.Mutex
	msgs []string
}

func (b *postSteerBuffer) add(msgs ...string) {
	if b == nil || len(msgs) == 0 {
		return
	}
	b.mu.Lock()
	b.msgs = append(b.msgs, msgs...)
	b.mu.Unlock()
}

func (b *postSteerBuffer) drain() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.msgs) == 0 {
		return nil
	}
	out := b.msgs
	b.msgs = nil
	return out
}

type postSteerBufferKey struct{}

func withPostSteerBuffer(ctx context.Context, buf *postSteerBuffer) context.Context {
	if buf == nil {
		return ctx
	}
	return context.WithValue(ctx, postSteerBufferKey{}, buf)
}

func drainBufferedPostSteer(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	buf, ok := ctx.Value(postSteerBufferKey{}).(*postSteerBuffer)
	if !ok || buf == nil {
		return nil
	}
	return buf.drain()
}

// SteerIntent queues a live mid-flight steering message for a running worker intent.
func (e *Engine) SteerIntent(intentID int64, msg string) error {
	return e.SteerWork(intentID, msg)
}

// StopIntent cancels a running worker intent and waits for it to settle.
// Returns errWorkControlConflict when no active worker holds the intent.
func (e *Engine) StopIntent(ctx context.Context, intentID int64, pause bool) error {
	action := "cancel"
	if pause {
		action = "pause"
	}
	return e.ControlWork(ctx, intentID, action)
}

// KillWork terminates the running intent from the planner.
func (e *Engine) KillWork(intentID int64) error {
	e.workMu.Lock()
	run := e.work[intentID]
	e.workMu.Unlock()
	if run == nil {
		return fmt.Errorf("intent %d currently has no running work (it may have finished or was never claimed)", intentID)
	}
	run.cancel(agent.AbortKilledByPlanner)
	return nil
}

// steerHooks wraps the guard hooks: urgent stop/cancel interrupts block in
// PreToolUse, standard steer_work guidance injects non-blockingly via
// PostToolUse (and Stop on text-only turns), and idle turns get a bounded
// rerun nudge when the guard does not already decide.
type steerHooks struct {
	inner       harness.HookRunner
	drainUrgent func() (string, bool)
	drain       func() (string, bool)
	postBuf     *postSteerBuffer
	onPostSteer func(string)
	mailbox     func() (string, bool)
	commit      func()
	nudges      *atomic.Int64
	limit       int
	label       string
}

// defaultEmptyTurnNudges matches the SDK's empty-response retry default. The
// quota is per intent because the harness only stops one consecutive idle turn.
const defaultEmptyTurnNudges = 2

const emptyTurnNudge = "[Idle-turn reminder] Your last turn produced only thinking — no body reply and no tool calls — " +
	"so this turn yielded nothing. Execute the next step you just planned: either call a tool or write your conclusion. Do not repeat the thinking."

// isThinkingOnlyTurn reports an assistant turn with neither text nor tool use,
// skipping the user tool-result messages that follow it.
func isThinkingOnlyTurn(messages []llm.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role != llm.RoleAssistant {
			continue
		}
		return strings.TrimSpace(message.Text()) == "" && len(message.ToolUses()) == 0
	}
	return false
}

func (h steerHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if h.commit != nil {
		h.commit()
	}
	if ctx != nil && ctx.Err() != nil {
		return true, "execution cancelled", nil
	}
	if h.drainUrgent != nil {
		if msg, queued := h.drainUrgent(); queued {
			return true, "[Planner real-time steering] " + msg +
				"\n(Urgent stop/cancel instruction from the planner; the tool call was not executed. Adjust immediately.)", nil
		}
	}
	if h.mailbox != nil {
		if msg, queued := h.mailbox(); queued {
			return true, "[Agent mailbox] New messages arrived; the tool call was not executed. Handle them now (ack ids you have consumed with ack_agent_messages):" + msg, nil
		}
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h steerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
	if h.drain != nil {
		for {
			msg, queued := h.drain()
			if !queued {
				break
			}
			if h.postBuf != nil {
				h.postBuf.add(msg)
			}
			if h.onPostSteer != nil {
				h.onPostSteer(msg)
			}
		}
	}
}

func (h steerHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	if h.commit != nil {
		h.commit()
	}
	var prevent bool
	var blocking []string
	var message string
	if h.inner != nil {
		prevent, blocking, message = h.inner.Stop(ctx, messages)
	}
	if prevent || len(blocking) > 0 {
		return prevent, blocking, message
	}
	var pendingSteer []string
	if h.postBuf != nil {
		pendingSteer = append(pendingSteer, h.postBuf.drain()...)
	}
	if h.drain != nil {
		for {
			msg, queued := h.drain()
			if !queued {
				break
			}
			pendingSteer = append(pendingSteer, msg)
		}
	}
	if note := formatPostToolSteerNote(pendingSteer); note != "" {
		return false, []string{note}, ""
	}
	if h.mailbox != nil {
		if msg, queued := h.mailbox(); queued {
			return false, []string{"[Agent mailbox] New messages arrived before stopping; handle them and acknowledge consumed ids with ack_agent_messages:" + msg}, ""
		}
	}
	if h.nudges == nil || h.limit <= 0 || !isThinkingOnlyTurn(messages) {
		return prevent, blocking, message
	}
	nudge := h.nudges.Add(1)
	if nudge > int64(h.limit) {
		log.Printf("[work %s] idle turns (thinking only, no body text, no tools) reached the rerun cap %d, letting it finish", h.label, h.limit)
		return prevent, blocking, message
	}
	log.Printf("[work %s] idle turn (thinking only, no body text, no tools), injecting rerun instruction (%d/%d)", h.label, nudge, h.limit)
	return false, []string{emptyTurnNudge}, ""
}

// --------------------------------------------------------------- activity log

func (e *Engine) Broadcaster() *Broadcaster { return e.bc }

// emitActivity stores one activity and publishes it from the same point, so
// the transcript and the live stream cannot diverge. Ephemeral progress chunks
// bypass PostgreSQL persistence and stream directly to live subscribers.
func (e *Engine) emitActivity(t *Task, activity db.Activity) db.Activity {
	if activity.Kind == "progress" {
		activity.ID = 0
		if activity.CreatedAt.IsZero() {
			activity.CreatedAt = time.Now()
		}
		e.bc.Publish(t.ID, activity)
		e.touch(t.ID)
		return activity
	}
	id, err := e.appendActivity(t, activity)
	if err != nil {
		dropped := e.bumpDrop(t.ID)
		diagnosis := ""
		if isFKViolation(err) {
			storeID := t.Store.ID()
			if exists, refs, maxID, diagErr := e.m.pg.ExplorationDiag(storeID); diagErr != nil {
				diagnosis = fmt.Sprintf(" | FK diagnostic query failed (store.expID=%d task.ExpID=%d): %v", storeID, t.ExpID, diagErr)
			} else {
				diagnosis = fmt.Sprintf(" | FK diagnosis: store.expID=%d task.ExpID=%d exploration exists=%v tasks referencing it=%d MAX(exploration.id)=%d",
					storeID, t.ExpID, exists, refs, maxID)
			}
		}
		log.Printf("[activity] task %s dropping activity record (%d dropped for this task so far) worker=%s kind=%s tool=%s tuid=%s reason=%s summary=%q: %v%s",
			t.ID, dropped, activity.Worker, activity.Kind, activity.Tool, activity.ToolUseID, dropReason(err), preview(activity.Summary, 80), err, diagnosis)
		e.touch(t.ID)
		return activity
	}
	activity.ID = id
	if activity.CreatedAt.IsZero() {
		activity.CreatedAt = time.Now()
	}
	e.bc.Publish(t.ID, activity)
	e.touch(t.ID)
	return activity
}

// appendActivity retries a short linear backoff. Every failed attempt is
// logged so the underlying DB error is visible instead of swallowed.
func (e *Engine) appendActivity(t *Task, activity db.Activity) (int64, error) {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		id, err := t.Store.AppendActivity(activity)
		if err == nil {
			if attempt > 1 {
				log.Printf("[activity] task %s write retry %d succeeded (worker=%s kind=%s tool=%s)",
					t.ID, attempt, activity.Worker, activity.Kind, activity.Tool)
			}
			return id, nil
		}
		lastErr = err
		log.Printf("[activity] task %s write failed (attempt %d/3, worker=%s kind=%s tool=%s expID=%d): %v",
			t.ID, attempt, activity.Worker, activity.Kind, activity.Tool, t.Store.ID(), err)
		time.Sleep(time.Duration(attempt) * 25 * time.Millisecond)
	}
	return 0, lastErr
}

// ------------------------------------------------------------------ resolvers

func (e *Engine) SetReadiness(fn func() bool) { e.readiness = fn }

func (e *Engine) SetChatCanceler(fn func(taskID string, cause error) bool) { e.cancelChat = fn }

func (e *Engine) SetTaskEventNotifier(fn func(taskID string)) { e.onTaskEvent = fn }

func (e *Engine) notifyTaskEvent(taskID string) {
	if e != nil && e.onTaskEvent != nil && taskID != "" {
		e.onTaskEvent(taskID)
	}
}

func (e *Engine) SetAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = false
}

func (e *Engine) SetAuthoritativeAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = true
}

func (e *Engine) snapshotFor(t *Task) (*agent.Planner, *agent.Worker) {
	if e.resolve == nil {
		return nil, nil
	}
	planner, worker := e.resolve(t)
	if (planner != nil && worker != nil) || e.resolveAuthoritative {
		return planner, worker
	}
	return nil, nil
}

func (e *Engine) Ready() bool { return e.readiness != nil && e.readiness() }

func (e *Engine) ReadyFor(t *Task) bool {
	planner, worker := e.snapshotFor(t)
	return planner != nil && worker != nil
}

// ------------------------------------------------------------------ loops

// Run starts one planner and the configured number of workers for a task. A
// second call only nudges the existing set. The loops start even when no model
// resolves yet, so they pick one up as soon as the UI configures it.
func (e *Engine) Run(ctx context.Context, t *Task) {
	workers := e.m.Workers()
	// The durable agent contract caps concurrent workers per engagement.
	if limit := clampWorkerPool(workers); workers > limit {
		workers = limit
	}
	e.deleteMu.RLock()
	if e.IsDeleting(t.ID) {
		e.deleteMu.RUnlock()
		return
	}
	if _, already := e.started.LoadOrStore(t.ID, true); already {
		e.deleteMu.RUnlock()
		e.WakeWorkers(t.ID)
		t.Notify()
		return
	}
	runtime := e.registerTaskRoutines(ctx, t.ID, workers+1)
	e.deleteMu.RUnlock()

	e.touch(t.ID)
	runTaskRoutine(runtime, func(loopCtx context.Context) { e.plannerLoop(loopCtx, t) })
	for i := range workers {
		name := fmt.Sprintf("work#%d", i+1)
		runTaskRoutine(runtime, func(loopCtx context.Context) { e.workerLoop(loopCtx, t, name) })
	}
	e.startDeadlineCoordinator(ctx, t)

	// An existing open or running intent is enough work for the first turn; a
	// frontier-only check would race the worker's claim. A restart may leave
	// only running intents, which likewise suppress the kick.
	if active, _ := t.Store.HasActiveIntent(); !active {
		t.Notify()
	}
}

// clampWorkerPool bounds worker goroutines to the engagement cap. The DB also
// rejects the fifth concurrent claim.
func clampWorkerPool(configured int) int {
	limit := db.DefaultRuntimeLimits().MaxConcurrentWorkers
	if configured <= 0 || configured > limit {
		return limit
	}
	return configured
}

func plannerHeartbeatInterval(t *Task) time.Duration {
	seconds := t.PlanHeartbeatSeconds
	if seconds < db.MinPlanHeartbeatSeconds {
		seconds = db.MinPlanHeartbeatSeconds
	}
	return time.Duration(seconds) * time.Second
}

func resetPlannerTimer(timer *time.Timer, interval time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(interval)
}

// quietSkipEdge drops redundant edge rounds while work runs and the open-goal
// set has not moved since the last round. Store failures plan anyway.
func (e *Engine) quietSkipEdge(t *Task) bool {
	fingerprint, err := t.Store.OpenGoalFingerprint()
	if err != nil {
		return false
	}
	last, known := e.goalFP.Load(t.ID)
	if !known || last != fingerprint {
		return false
	}
	active, err := t.Store.HasActiveIntent()
	return err == nil && active
}

func (e *Engine) plannerLoop(ctx context.Context, t *Task) {
	interval := plannerHeartbeatInterval(t)
	// Armed at loop entry: a seed task that skips the first round still gets its
	// first heartbeat one interval after start, and every trigger re-arms it.
	heartbeat := time.NewTimer(interval)
	defer heartbeat.Stop()

	round := func(source string) {
		debounce := time.NewTimer(e.debounce)
	debounced:
		for {
			select {
			case <-t.notify:
				e.WakeWorkers(t.ID)
			case <-debounce.C:
				break debounced
			}
		}

		planner, _ := e.snapshotFor(t)
		switch {
		case planner == nil:
			return
		case e.IsPaused(t.ID), e.IsDeleting(t.ID), e.isSettling(t.ID),
			isTerminalStatus(t.lifecycleSnapshot().Status):
			return
		}

		openGoal, err := t.Store.HasOpenGoal()
		if err == nil && !openGoal {
			// Direct-injected work runs without a planner. Wait silently while
			// intents remain; settle once the frontier is empty.
			t.drainTriggers()
			active, activeErr := t.Store.HasActiveIntent()
			if activeErr != nil || active {
				return
			}
			settled, settleErr := e.m.SetTaskStatusGuarded(t.ID, "done")
			if settleErr != nil {
				log.Printf("[goalless] task %s failed to settle into done: %v", t.ID, settleErr)
			} else if settled {
				e.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: goallessTaskDoneSummary})
			}
			return
		}

		if source == "edge" && t.PlanQuietMode && e.quietSkipEdge(t) {
			t.drainTriggers()
			log.Printf("[planner] task %s quiet: work in flight, goals unchanged, edge round skipped", t.ID)
			return
		}

		if !e.beginTaskOperation(t.ID) {
			return
		}
		defer e.decInflight(t.ID)
		e.stampFirstRun(t)
		e.touch(t.ID)

		if exceeded, _, _ := e.checkTaskBudget(ctx, t.ID); exceeded {
			return
		}

		emit := func(activity db.Activity) { e.emitActivity(t, activity) }
		roundCtx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false)
		roundCtx = agent.WithAwaitWake(roundCtx, func() { e.spawnAwaitHelperWorker(ctx, t) })
		if roundCtx.Err() != nil || e.IsDeleting(t.ID) {
			return
		}

		log.Printf("[planner] task %s planning… (trigger: %s)", t.ID, source)
		e.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
			Summary: fmt.Sprintf(plannerRoundSummaryFmt, e.nextPlannerRound(t.ID))})
		triggers := t.drainTriggers()
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		e.BeginLLMCall(t.ID)
		met, reason, planErr := planner.Plan(roundCtx, taskID, e.m.assets, t.Store, t.Goal, triggers, emit)
		e.EndLLMCall(t.ID)
		agent.NotifyRuntimeEvent(t.ExpID)
		e.notifyTaskEvent(t.ID)

		switch {
		case planErr != nil && roundCtx.Err() == nil:
			log.Printf("[planner] task %s planning error: %v", t.ID, planErr)
		case met:
			log.Printf("[planner] task %s judged all goals met: %s", t.ID, reason)
			if err := e.m.SetTaskStatus(t.ID, "done"); err != nil {
				log.Printf("[planner] task %s failed to persist completion: %v", t.ID, err)
			}
			// In-flight work is irrelevant once completion is persisted.
			e.cancelExec(t.ID, agent.AbortGoalMet)
		default:
			log.Printf("[planner] task %s planning finished", t.ID)
		}

		if !met {
			_, _, _ = e.checkTaskBudget(ctx, t.ID)
			e.WakeWorkers(t.ID)
		}
		if fingerprint, err := t.Store.OpenGoalFingerprint(); err == nil {
			e.goalFP.Store(t.ID, fingerprint)
		}
		e.touch(t.ID)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.notify:
			e.WakeWorkers(t.ID)
			round("edge")
		case <-heartbeat.C:
			round("heartbeat")
		}
		resetPlannerTimer(heartbeat, interval)
	}
}

const (
	workerIdleFallbackTick = 4 * time.Second
	maxAwaitHelperWorkers  = int64(db.RuntimeMaxConcurrentWorkers + 4)
)

func (e *Engine) tryBeginAwaitHelper(taskID string) (*taskRuntime, bool) {
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if e.IsDeleting(taskID) {
		return nil, false
	}
	atomic.AddInt64(e.inflightCounter(taskID), 1)
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	if rt != nil {
		rt.wg.Add(1)
	}
	e.runtimeMu.Unlock()
	return rt, true
}

// spawnAwaitHelperWorker starts a bounded overflow worker when active workers
// block inside await_agent/await_agents so spawned children are claimed and
// executed immediately (preventing worker-pool starvation even at workers=1).
// The helper exits automatically as soon as Frontier yields no claimable work.
func (e *Engine) spawnAwaitHelperWorker(loopCtx context.Context, t *Task) {
	if e == nil || t == nil || loopCtx == nil || loopCtx.Err() != nil {
		return
	}
	if e.IsDeleting(t.ID) || e.IsPaused(t.ID) || e.isSettling(t.ID) {
		return
	}
	if e.m != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		return
	}
	_, worker := e.snapshotFor(t)
	if worker == nil {
		return
	}

	e.WakeWorkers(t.ID)
	slot, _ := e.awaitHelpers.LoadOrStore(t.ID, new(int64))
	counter := slot.(*int64)
	var helperID int64
	for {
		cur := atomic.LoadInt64(counter)
		if cur >= maxAwaitHelperWorkers {
			return
		}
		if atomic.CompareAndSwapInt64(counter, cur, cur+1) {
			helperID = cur + 1
			break
		}
	}
	runtime, ok := e.tryBeginAwaitHelper(t.ID)
	if !ok {
		atomic.AddInt64(counter, -1)
		return
	}
	go func() {
		defer func() {
			atomic.AddInt64(counter, -1)
			e.decInflight(t.ID)
			if runtime != nil {
				runtime.wg.Done()
			}
		}()
		helperName := fmt.Sprintf("work#await-%d", helperID)
		helperCtx := loopCtx
		if runtime != nil && runtime.ctx != nil {
			helperCtx = runtime.ctx
		}
		for {
			if helperCtx.Err() != nil || e.IsDeleting(t.ID) || e.IsPaused(t.ID) || e.isSettling(t.ID) {
				return
			}
			if e.m != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
				return
			}
			_, w := e.snapshotFor(t)
			if w == nil {
				return
			}
			if exceeded, _, _ := e.checkTaskBudget(helperCtx, t.ID); exceeded {
				return
			}
			claimed, _ := e.runWorkerStep(helperCtx, t, helperName, w)
			if !claimed {
				return
			}
		}
	}()
}

func (e *Engine) workerLoop(ctx context.Context, t *Task, name string) {
	var (
		budgetChecked bool
		lastBudgetGen int64
	)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		wakeCh := e.workerWakeChan(t.ID)
		_, worker := e.snapshotFor(t)
		if worker == nil {
			if waitWorkerWake(ctx, wakeCh, 2*time.Second) {
				return
			}
			continue
		}
		switch {
		case e.IsPaused(t.ID):
			if waitWorkerWake(ctx, wakeCh, workerIdleFallbackTick) {
				return
			}
			continue
		case e.IsDeleting(t.ID):
			return
		case e.isSettling(t.ID):
			if waitWorkerWake(ctx, wakeCh, workerIdleFallbackTick) {
				return
			}
			continue
		case isTerminalStatus(e.m.TaskStatus(t.ID)):
			if waitWorkerWake(ctx, wakeCh, workerIdleFallbackTick) {
				return
			}
			continue
		}

		if !e.beginTaskOperation(t.ID) {
			return
		}
		curGen := e.llmCallGeneration(t.ID)
		if !budgetChecked || curGen != lastBudgetGen {
			exceeded, _, err := e.checkTaskBudget(ctx, t.ID)
			if err == nil {
				budgetChecked = true
				lastBudgetGen = curGen
			}
			if exceeded {
				e.decInflight(t.ID)
				if waitWorkerWake(ctx, wakeCh, workerIdleFallbackTick) {
					return
				}
				continue
			}
		}
		claimed, limited := e.runWorkerStep(ctx, t, name, worker)
		e.decInflight(t.ID)
		if !claimed {
			delay := workerIdleFallbackTick
			if limited {
				// Back off when all runtime slots are occupied (e.g. paused
				// workers awaiting operator input) instead of spinning.
				delay = 5 * time.Second
			}
			if waitWorkerWake(ctx, wakeCh, delay) {
				return
			}
		}
	}
}

func (e *Engine) shouldLogClaimLimit(taskID string, intentID int64) bool {
	key := fmt.Sprintf("%s:%d", taskID, intentID)
	now := time.Now()
	e.claimLimitMu.Lock()
	defer e.claimLimitMu.Unlock()
	if e.claimLimitLog == nil {
		e.claimLimitLog = make(map[string]time.Time)
	}
	if prev, ok := e.claimLimitLog[key]; ok && now.Sub(prev) < 30*time.Second {
		return false
	}
	e.claimLimitLog[key] = now
	return true
}

func (e *Engine) runWorkerStep(ctx context.Context, t *Task, name string, worker *agent.Worker) (claimed bool, limited bool) {
	claim, limited := e.claimNext(t, name)
	if claim == nil {
		return false, limited
	}
	log.Printf("[worker %s] task %s claimed intent #%d as agent %q generation %d",
		name, t.ID, claim.Intent.ID, claim.Agent.Name, claim.Agent.Generation)
	return e.runIntent(ctx, t, name, worker, claim), false
}

// claimNext takes the first frontier intent the registry admits. A generation
// or concurrency cap (ErrRuntimeLimit) leaves the intent open for the caller to
// see; limit failures are rate-logged and signal the worker loop to back off.
func (e *Engine) claimNext(t *Task, name string) (*db.RuntimeIntentClaim, bool) {
	frontier, _ := t.Store.Frontier(20)
	sawLimit := false
	for _, intent := range frontier {
		claim, err := t.Store.ClaimIntent(intent.ID, name)
		if err != nil {
			if errors.Is(err, db.ErrRuntimeLimit) {
				sawLimit = true
				if e.shouldLogClaimLimit(t.ID, intent.ID) {
					log.Printf("[worker %s] task %s intent #%d waiting on runtime slot cap: %v", name, t.ID, intent.ID, err)
				}
				continue
			}
			log.Printf("[worker %s] task %s intent #%d claim failed: %v", name, t.ID, intent.ID, err)
			continue
		}
		if claim != nil {
			return claim, false
		}
	}
	return nil, sawLimit
}

// runIntent executes and settles one claimed intent. The caller holds one task
// operation for the whole sequence. claim carries the fenced agent identity; all
// mailbox operations use it, never a model-supplied sender.
func (e *Engine) runIntent(ctx context.Context, t *Task, name string, worker *agent.Worker, claim *db.RuntimeIntentClaim) bool {
	intent := claim.Intent
	agentName := claim.Agent.Name
	if agentName == "" {
		agentName = name
	}
	if t.LLMRotate {
		if head, ok := t.nextRotatedProfile(); ok {
			ctx = withLLMProfilePin(ctx, head)
		}
	}

	e.stampFirstRun(t)
	e.touch(t.ID)
	emit := func(activity db.Activity) { e.emitActivity(t, activity) }
	taskCtx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false)
	actor := db.RuntimeActor{AgentID: claim.Agent.ID, Generation: claim.Agent.Generation}
	runLog := &runtimeWork{actor: actor}
	if taskCtx.Err() != nil || e.IsDeleting(t.ID) {
		if err := t.Store.CompleteRuntimeAgent(actor, "open", "", nil); err != nil {
			log.Printf("[worker %s] task %s intent #%d claim rollback failed: %v", agentName, t.ID, intent.ID, err)
		}
		agent.NotifyRuntimeEvent(t.ExpID)
		e.notifyTaskEvent(t.ID)
		return true
	}

	e.notifyTaskEvent(t.ID)
	workCtx, workCancel := context.WithCancelCause(taskCtx)
	e.registerWork(intent.ID, workCancel)

	intentID := intent.ID
	var recentToolsMu sync.Mutex
	var recentTools []string
	recordToolCall := func(activity db.Activity) {
		if activity.Kind != "tool_use" || strings.TrimSpace(activity.Tool) == "" {
			return
		}
		entry := activity.Tool
		if s := strings.TrimSpace(activity.Summary); s != "" {
			entry += ": " + s
		}
		recentToolsMu.Lock()
		recentTools = append(recentTools, entry)
		if len(recentTools) > 5 {
			recentTools = recentTools[len(recentTools)-5:]
		}
		recentToolsMu.Unlock()
	}
	snapshotRecentTools := func() []string {
		recentToolsMu.Lock()
		defer recentToolsMu.Unlock()
		return append([]string(nil), recentTools...)
	}
	intentRunDir := func() string {
		if taskID, err := strconv.ParseInt(t.ID, 10, 64); err == nil && taskID > 0 {
			return filepath.Join(e.m.dir, "tasks", strconv.FormatInt(taskID, 10), fmt.Sprintf("i%d", intentID))
		}
		return ""
	}
	intentEmit := func(activity db.Activity) {
		recordToolCall(activity)
		node := intentID
		activity.NodeID, activity.Worker = &node, agentName
		emit(activity)
	}
	label := fmt.Sprintf("%s · #%d", agentName, intentID)
	workCtx = withWorkerAttribution(workCtx, agentName)
	workCtx = intercept.WithTaskContext(workCtx, t.ID, label, intentEmit)
	workCtx = agent.WithAwaitWake(workCtx, func() { e.spawnAwaitHelperWorker(ctx, t) })
	defer e.WakeWorkers(t.ID)

	postSteer := &postSteerBuffer{}
	workCtx = withPostSteerBuffer(workCtx, postSteer)
	workCtx = withPostToolSteer(workCtx, func() []string {
		return append(postSteer.drain(), e.drainAllSteer(intentID)...)
	})

	// Deliveries happen before the run and at steer checkpoints. Ids are
	// acknowledged only by the terminal transition, so a crash keeps them queued
	// for the next generation. A per-agent mailbox generation counter lets
	// PreToolUse skip DeliverRuntimeMessages PG FOR UPDATE transactions while
	// no new messages have arrived since the last empty delivery.
	var (
		launchMailbox   string
		mailboxClean    atomic.Bool
		cleanMailboxGen atomic.Uint64
	)
	launchGen := db.RuntimeMailboxGeneration(actor.AgentID)
	if msgs, err := t.Store.DeliverRuntimeMessages(actor, 20); err == nil {
		if len(msgs) > 0 {
			launchMailbox = agent.RenderMailbox(msgs)
			ids := make([]int64, 0, len(msgs))
			for _, m := range msgs {
				ids = append(ids, m.ID)
			}
			runLog.hold(ids)
			agent.NotifyRuntimeEvent(t.ExpID)
			e.notifyTaskEvent(t.ID)
		} else {
			cleanMailboxGen.Store(launchGen)
			mailboxClean.Store(true)
		}
	} else {
		log.Printf("[worker %s] task %s intent #%d mailbox delivery: %v", agentName, t.ID, intent.ID, err)
	}
	hooks := steerHooks{
		inner:       t.Guard.Hooks(),
		drainUrgent: func() (string, bool) { return e.drainUrgentSteer(intentID) },
		drain:       func() (string, bool) { return e.drainSteer(intentID) },
		postBuf:     postSteer,
		mailbox: func() (string, bool) {
			curGen := db.RuntimeMailboxGeneration(actor.AgentID)
			if mailboxClean.Load() && curGen == cleanMailboxGen.Load() {
				return "", false
			}
			msgs, err := t.Store.DeliverRuntimeMessages(actor, 10)
			if err != nil {
				return "", false
			}
			if len(msgs) == 0 {
				cleanMailboxGen.Store(curGen)
				mailboxClean.Store(true)
				return "", false
			}
			mailboxClean.Store(false)
			ids := make([]int64, 0, len(msgs))
			for _, m := range msgs {
				ids = append(ids, m.ID)
			}
			runLog.consume(ids...)
			agent.NotifyRuntimeEvent(t.ExpID)
			e.notifyTaskEvent(t.ID)
			return agent.RenderMailbox(msgs), true
		},
		commit: runLog.markConsumed,
		nudges: &atomic.Int64{},
		limit:  e.emptyTurnNudgeLimit(),
		label:  label,
	}
	execute := func() (harness.TerminalReason, agent.WriteCounts, string, error) {
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		rt := &agent.RuntimeRun{Agent: &claim.Agent, Mailbox: launchMailbox}
		return worker.ExecuteRuntime(workCtx, agentName, taskID, e.m.assets, t.Store, intent, hooks, intentEmit, e.m.enrich, t.NotifyFinding, rt)
	}

	e.BeginLLMCall(t.ID)
	reason, wrote, outcome, err := execute()
	e.EndLLMCall(t.ID)

	retries, backoff := e.modelErrorRetryPolicy()
	for attempt := 1; attempt <= retries &&
		retryableWorkerModelError(reason, err) &&
		workCtx.Err() == nil && taskCtx.Err() == nil && !e.IsPaused(t.ID) && !e.isSettling(t.ID); attempt++ {
		if exceeded, _, _ := e.checkTaskBudget(ctx, t.ID); exceeded {
			break
		}
		log.Printf("[worker %s] task %s intent #%d finished with model_error, retrying after %v (%d/%d)",
			name, t.ID, intent.ID, backoff, attempt, retries)
		if sleepCtx(workCtx, backoff) {
			break
		}
		e.BeginLLMCall(t.ID)
		reason, wrote, outcome, err = execute()
		e.EndLLMCall(t.ID)
	}

	// Capture before detach: detach itself cancels the work context.
	workCause := context.Cause(workCtx)
	killed := workCtx.Err() != nil && taskCtx.Err() == nil
	action, complete := e.detachWork(intent.ID)
	if action == "" {
		switch {
		case errors.Is(workCause, agent.AbortWorkPausedByUser):
			action = "pause"
		case errors.Is(workCause, agent.AbortWorkCancelledByUser):
			action = "cancel"
		}
	}

	var controlErr error
	defer func() { complete(controlErr) }()

	switch action {
	case "pause":
		controlErr = e.completeRuntime(t, runLog, intent.ID, "paused", outcome)
		if controlErr != nil {
			log.Printf("[worker %s] task %s intent #%d failed to persist the paused state: %v", agentName, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s intent #%d paused", agentName, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	case "cancel":
		// Park the intent recoverably before the HTTP handler performs cleanup.
		controlErr = e.completeRuntime(t, runLog, intent.ID, "paused", outcome)
		if controlErr != nil {
			log.Printf("[worker %s] task %s intent #%d failed to persist the cancel barrier: %v", agentName, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s intent #%d stopped, waiting for cancel cleanup", agentName, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}

	if taskCtx.Err() != nil && taskExecutionPaused(context.Cause(taskCtx)) {
		if err := e.completeRuntime(t, runLog, intent.ID, "open", outcome); err != nil {
			log.Printf("[worker %s] task %s intent #%d task-pause rollback failed: %v", agentName, t.ID, intent.ID, err)
		}
		return true
	}
	if taskCtx.Err() != nil && e.isSettling(t.ID) {
		if wrote.Facts == 0 && wrote.Findings == 0 {
			_, _ = agent.RecordExhaustedIntentCheckpoint(t.Store, intent.ID, intentRunDir(), "task_timeout_settlement", snapshotRecentTools())
		}
		if err := e.completeRuntime(t, runLog, intent.ID, "exhausted", outcome); err != nil {
			log.Printf("[worker %s] task %s intent #%d failed to persist the timeout-settlement state: %v", agentName, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s intent #%d ended by task-timeout settlement (exhausted), wrote back %s", agentName, t.ID, intent.ID, wrote)
		e.touch(t.ID)
		return true
	}
	if taskCtx.Err() != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		if err := e.completeRuntime(t, runLog, intent.ID, "stopped", outcome); err != nil {
			log.Printf("[worker %s] task %s intent #%d failed to persist the terminal stop: %v", agentName, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s intent #%d cancelled because the task completed (stopped)", agentName, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	if killed {
		if err := e.completeRuntime(t, runLog, intent.ID, "stopped", outcome); err != nil {
			log.Printf("[worker %s] task %s intent #%d failed to persist the planner stop: %v", agentName, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s intent #%d killed (stopped)", agentName, t.ID, intent.ID)
		e.touch(t.ID)
		t.Notify()
		return true
	}

	if err != nil {
		log.Printf("[worker %s] intent %d: %v", agentName, intent.ID, err)
	}
	state := "done"
	exhaustReason := ""
	switch {
	case err != nil:
		state = "blocked"
	case reason == harness.ReasonMaxTurns:
		state = "exhausted"
		exhaustReason = "turn_limit"
		log.Printf("[worker %s] intent %d hit the turn cap (exhausted), wrote back %s", agentName, intent.ID, wrote)
	case reason == harness.ReasonTimeout:
		state = "exhausted"
		exhaustReason = "timeout"
		log.Printf("[worker %s] intent %d ran out of time (exhausted), wrote back %s after settling", agentName, intent.ID, wrote)
	}
	if state == "exhausted" && wrote.Facts == 0 && wrote.Findings == 0 {
		_, _ = agent.RecordExhaustedIntentCheckpoint(t.Store, intent.ID, intentRunDir(), exhaustReason, snapshotRecentTools())
	}
	if err := e.completeRuntime(t, runLog, intent.ID, state, outcome); err != nil {
		log.Printf("[worker %s] task %s intent #%d failed to persist terminal state %s: %v", agentName, t.ID, intent.ID, state, err)
	}
	if state == "blocked" && isTaskLLMChainExhausted(err) {
		_ = t.Store.SetIntentBlockedReason(intent.ID, db.IntentBlockedLLMQuota)
	}
	log.Printf("[worker %s] task %s intent #%d finished: %s (wrote back %s)", agentName, t.ID, intent.ID, state, wrote)
	e.touch(t.ID)
	if exceeded, _, _ := e.checkTaskBudget(ctx, t.ID); !exceeded {
		t.NotifyDone(intent.ID)
	}
	return true
}

// completeRuntime is the single terminal transition: it fences the generation,
// writes the intent state, acks consumed messages and emits the parent receipt.
// A fallback raw state write keeps the intent claimable if the registry write
// fails for a reason other than a superseded generation.
func (e *Engine) completeRuntime(t *Task, run *runtimeWork, intentID int64, state, result string) error {
	if run == nil {
		err := transitionIntentState(t.Store, intentID, "running", state)
		agent.NotifyRuntimeEvent(t.ExpID)
		e.notifyTaskEvent(t.ID)
		return err
	}
	consumed := run.consumed()
	err := t.Store.CompleteRuntimeAgent(run.actor, state, result, consumed)
	if err != nil && !errors.Is(err, db.ErrRuntimeLease) {
		log.Printf("[worker] intent #%d completion failed (%v); falling back to a raw state write", intentID, err)
		if ferr := transitionIntentState(t.Store, intentID, "running", state); ferr != nil {
			agent.NotifyRuntimeEvent(t.ExpID)
			e.notifyTaskEvent(t.ID)
			return ferr
		}
	}
	agent.NotifyRuntimeEvent(t.ExpID)
	e.notifyTaskEvent(t.ID)
	return err
}

func taskExecutionPaused(cause error) bool {
	var abort *agent.AbortCause
	if !errors.As(cause, &abort) {
		return false
	}
	switch abort.Code {
	case "paused_by_user", "paused_by_orchestrator", "paused_on_reload", "paused_race_guard",
		"queued_for_admission", "llm_unavailable_queued", "task_deleted", "budget_exceeded", "emergency_stop":
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) (done bool) {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(d):
		return false
	}
}
