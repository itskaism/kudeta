// SPDX-License-Identifier: AGPL-3.0-or-later
// Trigger scheduler: fires interval and event-derived triggers from one tick loop.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/db"
)

// Scheduler turns due triggers into new conversations. Interval triggers fire
// once their interval has elapsed; finding, goal, timeout, tool-call and
// task-create triggers fire for events newer than the persisted watermark.
// Every fire is handed to the server's per-agent trigger queue, which runs
// fires for one agent serially in FIFO order and distinct agents concurrently.
// Only custom agents carry triggers.
//
// Watermarks (per event kind, plus a set of consumed goal ids) make a restart
// resume without replaying events that were already handled.
type Scheduler struct {
	s     *Server
	pg    schedStore
	tick  time.Duration
	start triggerSink
}

// schedStore is the persistence slice the scheduler needs. *db.DB satisfies it.
type schedStore interface {
	ListEnabledTriggers() ([]*db.AgentTrigger, error)
	NewFindingsSince(lastID int64) ([]db.TaskEvent, error)
	MetGoals() ([]db.TaskEvent, error)
	TimedOutTasksSince(lastID int64) ([]db.TaskEvent, error)
	NewToolCallsSince(lastID int64) ([]db.TaskEvent, error)
	NewTasksSince(lastID int64) ([]db.TaskEvent, error)
	TouchTriggerFire(id int64) error
	GetSchedState(key string) (string, error)
	SetSchedState(key, value string) error
}

// triggerSink receives one fire. Server.StartTriggeredRun is the production sink.
type triggerSink func(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string)

const (
	schedKeyLastFinding    = "last_finding_id"    // highest handled finding node id
	schedKeyFiredGoals     = "fired_goals"        // JSON array of consumed goal node ids
	schedKeyLastTimeout    = "last_timeout_id"    // highest handled timeout task id
	schedKeyLastToolCall   = "last_toolcall_id"   // highest handled tool-result activity id
	schedKeyLastTaskCreate = "last_taskcreate_id" // highest handled created task id
)

func newScheduler(s *Server) *Scheduler {
	return &Scheduler{s: s, pg: s.m.pg, tick: 5 * time.Second, start: s.StartTriggeredRun}
}

// Run ticks until ctx is cancelled. Started once when the server starts.
func (sc *Scheduler) Run(ctx context.Context) {
	if sc.pg == nil {
		return
	}
	sc.init()
	ticker := time.NewTicker(sc.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sc.s.reconcileConcurrency() // free slots admit queued tasks
			sc.s.pumpAutoRetests()      // bounded automatic verification
			sc.step()
		}
	}
}

// init records the current high-water mark of every event source so the
// backlog that existed at first start is not replayed.
func (sc *Scheduler) init() {
	sc.seedWatermark(schedKeyLastFinding, sc.pg.NewFindingsSince)
	sc.seedWatermark(schedKeyLastTimeout, sc.pg.TimedOutTasksSince)
	sc.seedWatermark(schedKeyLastToolCall, sc.pg.NewToolCallsSince)
	sc.seedWatermark(schedKeyLastTaskCreate, sc.pg.NewTasksSince)
	if sc.mustState(schedKeyFiredGoals) == "" {
		consumed := map[int64]bool{}
		if goals, err := sc.pg.MetGoals(); err == nil {
			for _, goal := range goals {
				consumed[goal.NodeID] = true
			}
		}
		sc.saveFiredGoals(consumed)
	}
}

// seedWatermark stores the highest id currently visible from read when key has
// no value yet.
func (sc *Scheduler) seedWatermark(key string, read func(int64) ([]db.TaskEvent, error)) {
	if sc.mustState(key) != "" {
		return
	}
	var highest int64
	if events, err := read(0); err == nil {
		for _, event := range events {
			highest = max(highest, event.NodeID)
		}
	}
	_ = sc.pg.SetSchedState(key, strconv.FormatInt(highest, 10))
}

func (sc *Scheduler) step() {
	triggers, err := sc.pg.ListEnabledTriggers()
	if err != nil || len(triggers) == 0 {
		return
	}
	sc.fireIntervals(triggers)
	sc.fireFindings(triggers)
	sc.fireGoals(triggers)
	sc.fireTaskTimeouts(triggers)
	sc.fireToolCalls(triggers)
	sc.fireTaskCreates(triggers)
}

// fireIntervals fires triggers whose interval has elapsed since the last fire.
func (sc *Scheduler) fireIntervals(triggers []*db.AgentTrigger) {
	now := time.Now()
	for _, trigger := range triggers {
		if trigger.IntervalSec <= 0 {
			continue
		}
		if trigger.LastFire != nil && now.Sub(*trigger.LastFire) < time.Duration(trigger.IntervalSec)*time.Second {
			continue
		}
		_ = sc.pg.TouchTriggerFire(trigger.ID)
		footer := "\n\n[This run was triggered by the schedule]" + now.Format(" 2006-01-02 15:04:05 MST")
		sc.fire(trigger.AgentKey, "Scheduled trigger · "+now.Format("15:04"), trigger.IntervalMessage+footer, 0, false, "", "")
	}
}

// fireFindings fires on_finding triggers for findings above the watermark.
func (sc *Scheduler) fireFindings(triggers []*db.AgentTrigger) {
	sc.scanEvents(schedKeyLastFinding, triggers,
		func(trigger *db.AgentTrigger) bool { return trigger.OnFinding },
		sc.pg.NewFindingsSince,
		func(event db.TaskEvent) (string, string) {
			footer := fmt.Sprintf("\n\n[This run was triggered by a task finding]\nFinding: [%s/%s] %s",
				event.VulnClass, event.Severity, event.Summary)
			return fmt.Sprintf("Finding trigger · task#%d", event.TaskID), footer
		}, nil)
}

// fireGoals fires on_goal_met triggers for goals not yet in the consumed set.
func (sc *Scheduler) fireGoals(triggers []*db.AgentTrigger) {
	goals, err := sc.pg.MetGoals()
	if err != nil || len(goals) == 0 {
		return
	}
	consumed := sc.firedGoals()
	changed := false
	for _, goal := range goals {
		if consumed[goal.NodeID] {
			continue
		}
		consumed[goal.NodeID] = true
		changed = true
		footer := "\n\n[This run was triggered by a task goal completion]\nGoal met: " + goal.Summary
		for _, trigger := range triggers {
			if !trigger.OnGoalMet {
				continue
			}
			sc.fire(trigger.AgentKey, fmt.Sprintf("Goal trigger · task#%d", goal.TaskID), trigger.GoalMessage+footer,
				goal.TaskID, true, goal.TaskDesc, goal.TaskGoal)
		}
	}
	if changed {
		sc.saveFiredGoals(consumed)
	}
}

// fireTaskTimeouts fires on_task_timeout triggers above the watermark.
func (sc *Scheduler) fireTaskTimeouts(triggers []*db.AgentTrigger) {
	sc.scanEvents(schedKeyLastTimeout, triggers,
		func(trigger *db.AgentTrigger) bool { return trigger.OnTaskTimeout },
		sc.pg.TimedOutTasksSince,
		func(event db.TaskEvent) (string, string) {
			return fmt.Sprintf("Timeout trigger · task#%d", event.TaskID),
				"\n\n[This run was triggered by a task timeout]"
		}, nil)
}

// fireTaskCreates fires on_task_create triggers above the watermark.
func (sc *Scheduler) fireTaskCreates(triggers []*db.AgentTrigger) {
	sc.scanEvents(schedKeyLastTaskCreate, triggers,
		func(trigger *db.AgentTrigger) bool { return trigger.OnTaskCreate },
		sc.pg.NewTasksSince,
		func(event db.TaskEvent) (string, string) {
			return fmt.Sprintf("Task-create trigger · task#%d", event.TaskID),
				"\n\n[This run was triggered by task creation]"
		}, nil)
}

// fireToolCalls fires on_tool_call triggers for matching tool names above the
// watermark. A failed report_finding call leaves no committed finding and is
// skipped so reporting cannot amplify into a trigger loop.
func (sc *Scheduler) fireToolCalls(triggers []*db.AgentTrigger) {
	sc.scanEvents(schedKeyLastToolCall, triggers,
		func(trigger *db.AgentTrigger) bool { return trigger.OnToolCall && len(trigger.ToolNames) > 0 },
		sc.pg.NewToolCallsSince,
		func(event db.TaskEvent) (string, string) {
			if event.ToolIsErr && event.Tool == "report_finding" {
				return "", ""
			}
			errTag := ""
			if event.ToolIsErr {
				errTag = "[error] "
			}
			footer := fmt.Sprintf("\n\n[This run was triggered by a tool call]\nTool: %s\nInput: %s\nOutput: %s%s",
				event.Tool, trunc(event.ToolInput, 1500), errTag, trunc(event.ToolOutput, 1500))
			return fmt.Sprintf("Tool trigger · %s · task#%d", event.Tool, event.TaskID), footer
		},
		func(trigger *db.AgentTrigger, event db.TaskEvent) bool {
			if event.Tool == "" || (event.ToolIsErr && event.Tool == "report_finding") {
				return false
			}
			if !containsFold(trigger.ToolNames, event.Tool) {
				return false
			}
			if trigger.AgentKey == "reporter" && strings.EqualFold(event.Tool, "report_finding") && sc.s != nil && sc.s.shouldDeferCandidateReporter(event) {
				return false
			}
			return true
		})
}

// scanEvents advances one watermark across every event returned, then fires
// each matching trigger for every accepted event. Empty title/message from
// build means the event is consumed without a fire.
func (sc *Scheduler) scanEvents(key string, triggers []*db.AgentTrigger,
	selectTrigger func(*db.AgentTrigger) bool,
	read func(int64) ([]db.TaskEvent, error),
	build func(db.TaskEvent) (title, message string),
	accept func(*db.AgentTrigger, db.TaskEvent) bool,
) {
	last := sc.watermark(key)
	events, err := read(last)
	if err != nil || len(events) == 0 {
		return
	}
	var wanted []*db.AgentTrigger
	for _, trigger := range triggers {
		if selectTrigger(trigger) {
			wanted = append(wanted, trigger)
		}
	}
	highest := last
	for _, event := range events {
		highest = max(highest, event.NodeID)
		if len(wanted) == 0 {
			continue
		}
		title, message := build(event)
		if title == "" {
			continue
		}
		for _, trigger := range wanted {
			if accept != nil && !accept(trigger, event) {
				continue
			}
			sc.fire(trigger.AgentKey, title, message, event.TaskID, true, event.TaskDesc, event.TaskGoal)
		}
	}
	_ = sc.pg.SetSchedState(key, strconv.FormatInt(highest, 10))
}

// fire dispatches one run through the configured sink.
func (sc *Scheduler) fire(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) {
	if sc.start != nil {
		sc.start(agentKey, title, message, taskID, mergeable, taskDesc, taskGoal)
		return
	}
	if sc.s != nil {
		sc.s.StartTriggeredRun(agentKey, title, message, taskID, mergeable, taskDesc, taskGoal)
	}
}

// containsFold reports whether name is in set, ignoring case.
func containsFold(set []string, name string) bool {
	for _, candidate := range set {
		if strings.EqualFold(candidate, name) {
			return true
		}
	}
	return false
}

// trunc caps s at limit runes and appends an ellipsis with the original rune
// count when it cut anything.
func trunc(s string, limit int) string {
	total := utf8.RuneCountInString(s)
	if total <= limit {
		return s
	}
	seen := 0
	for offset := range s {
		if seen == limit {
			return s[:offset] + fmt.Sprintf("…(truncated, %d chars in total)", total)
		}
		seen++
	}
	return s
}

func (sc *Scheduler) mustState(key string) string {
	if sc.pg == nil {
		return ""
	}
	value, _ := sc.pg.GetSchedState(key)
	return value
}

func (sc *Scheduler) watermark(key string) int64 {
	value, _ := strconv.ParseInt(sc.mustState(key), 10, 64)
	return value
}

func (sc *Scheduler) firedGoals() map[int64]bool {
	consumed := map[int64]bool{}
	var ids []int64
	if json.Unmarshal([]byte(sc.mustState(schedKeyFiredGoals)), &ids) == nil {
		for _, id := range ids {
			consumed[id] = true
		}
	}
	return consumed
}

func (sc *Scheduler) saveFiredGoals(consumed map[int64]bool) {
	ids := make([]int64, 0, len(consumed))
	for id := range consumed {
		ids = append(ids, id)
	}
	encoded, _ := json.Marshal(ids)
	if err := sc.pg.SetSchedState(schedKeyFiredGoals, string(encoded)); err != nil {
		log.Printf("[scheduler] save fired goals failed: %v", err)
	}
}
