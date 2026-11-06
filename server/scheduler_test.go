// SPDX-License-Identifier: AGPL-3.0-or-later
// Scheduler watermarks, event filtering and fire payloads against a fake store.

package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

type firedRun struct {
	agentKey  string
	title     string
	message   string
	taskID    int64
	mergeable bool
	taskDesc  string
	taskGoal  string
}

// fakeSchedStore serves one snapshot of every event source and records state
// and interval touches. Event readers honour the watermark contract.
type fakeSchedStore struct {
	triggers  []*db.AgentTrigger
	findings  []db.TaskEvent
	goals     []db.TaskEvent
	timeouts  []db.TaskEvent
	toolCalls []db.TaskEvent
	tasks     []db.TaskEvent
	state     map[string]string
	touched   []int64
}

func (f *fakeSchedStore) ListEnabledTriggers() ([]*db.AgentTrigger, error) { return f.triggers, nil }

func above(events []db.TaskEvent, last int64) []db.TaskEvent {
	var out []db.TaskEvent
	for _, event := range events {
		if event.NodeID > last {
			out = append(out, event)
		}
	}
	return out
}

func (f *fakeSchedStore) NewFindingsSince(last int64) ([]db.TaskEvent, error) {
	return above(f.findings, last), nil
}
func (f *fakeSchedStore) MetGoals() ([]db.TaskEvent, error) { return f.goals, nil }
func (f *fakeSchedStore) TimedOutTasksSince(last int64) ([]db.TaskEvent, error) {
	return above(f.timeouts, last), nil
}
func (f *fakeSchedStore) NewToolCallsSince(last int64) ([]db.TaskEvent, error) {
	return above(f.toolCalls, last), nil
}
func (f *fakeSchedStore) NewTasksSince(last int64) ([]db.TaskEvent, error) {
	return above(f.tasks, last), nil
}
func (f *fakeSchedStore) TouchTriggerFire(id int64) error {
	f.touched = append(f.touched, id)
	return nil
}

func (f *fakeSchedStore) GetSchedState(key string) (string, error) {
	if f.state == nil {
		return "", nil
	}
	return f.state[key], nil
}

func (f *fakeSchedStore) SetSchedState(key, value string) error {
	if f.state == nil {
		f.state = map[string]string{}
	}
	f.state[key] = value
	return nil
}

func schedulerRig(store *fakeSchedStore) (*Scheduler, *[]firedRun) {
	runs := &[]firedRun{}
	scheduler := &Scheduler{pg: store, start: func(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) {
		*runs = append(*runs, firedRun{agentKey, title, message, taskID, mergeable, taskDesc, taskGoal})
	}}
	return scheduler, runs
}

func TestSchedulerTrunc(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		limit             int
	}{
		{"under", "short", "short", 10},
		{"exact", "12345", "12345", 5},
		{"ascii", "abcdef", "abc…(truncated, 6 chars in total)", 3},
		{"runes", "가나다라", "가나…(truncated, 4 chars in total)", 2},
		{"zero", "x", "…(truncated, 1 chars in total)", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := trunc(tc.input, tc.limit); got != tc.want {
				t.Fatalf("trunc(%q,%d) = %q, want %q", tc.input, tc.limit, got, tc.want)
			}
		})
	}
}

func TestSchedulerContainsFold(t *testing.T) {
	set := []string{"Bash", "report_finding"}
	for _, name := range []string{"bash", "BASH", "Report_Finding"} {
		if !containsFold(set, name) {
			t.Fatalf("%q should match", name)
		}
	}
	if containsFold(set, "Write") || containsFold(nil, "Bash") {
		t.Fatal("unexpected match")
	}
}

func TestSchedulerIntervalFiresOnlyWhenDue(t *testing.T) {
	recent := time.Now().Add(-10 * time.Second)
	due := time.Now().Add(-2 * time.Minute)
	store := &fakeSchedStore{triggers: []*db.AgentTrigger{
		{ID: 1, AgentKey: "recent", IntervalSec: 60, LastFire: &recent},
		{ID: 2, AgentKey: "due", IntervalSec: 60, LastFire: &due, IntervalMessage: "tick"},
	}}
	scheduler, runs := schedulerRig(store)
	scheduler.fireIntervals(store.triggers)

	if len(*runs) != 1 {
		t.Fatalf("fired %d runs, want 1: %+v", len(*runs), *runs)
	}
	got := (*runs)[0]
	if got.agentKey != "due" || got.taskID != 0 || got.mergeable {
		t.Fatalf("wrong target: %+v", got)
	}
	if !strings.HasPrefix(got.message, "tick") || !strings.Contains(got.message, "[This run was triggered by the schedule]") {
		t.Fatalf("wrong interval message: %q", got.message)
	}
	if !strings.HasPrefix(got.title, "Scheduled trigger · ") {
		t.Fatalf("wrong interval title: %q", got.title)
	}
	if len(store.touched) != 1 || store.touched[0] != 2 {
		t.Fatalf("touched=%v, want [2]", store.touched)
	}
}

func TestSchedulerInitSeedsWatermarks(t *testing.T) {
	store := &fakeSchedStore{
		findings:  []db.TaskEvent{{NodeID: 4}, {NodeID: 9}},
		goals:     []db.TaskEvent{{NodeID: 3}, {NodeID: 7}},
		timeouts:  []db.TaskEvent{{NodeID: 2}},
		toolCalls: []db.TaskEvent{{NodeID: 11}, {NodeID: 12}},
		tasks:     []db.TaskEvent{{NodeID: 5}},
	}
	scheduler, runs := schedulerRig(store)
	scheduler.init()

	for key, want := range map[string]string{
		schedKeyLastFinding:    "9",
		schedKeyLastTimeout:    "2",
		schedKeyLastToolCall:   "12",
		schedKeyLastTaskCreate: "5",
	} {
		if store.state[key] != want {
			t.Fatalf("%s = %q, want %q", key, store.state[key], want)
		}
	}
	var goals []int64
	if err := json.Unmarshal([]byte(store.state[schedKeyFiredGoals]), &goals); err != nil {
		t.Fatal(err)
	}
	if len(goals) != 2 {
		t.Fatalf("seeded goals = %v", goals)
	}
	if len(*runs) != 0 {
		t.Fatal("init must not fire")
	}

	// A second init must keep existing state.
	store.findings = append(store.findings, db.TaskEvent{NodeID: 20})
	if store.state[schedKeyLastFinding] != "9" {
		t.Fatal("unexpected rewrite")
	}
	scheduler.init()
	if store.state[schedKeyLastFinding] != "9" {
		t.Fatal("init re-seeded a present watermark")
	}
}

func TestSchedulerFindingAdvancesWatermarkWithoutTriggers(t *testing.T) {
	store := &fakeSchedStore{findings: []db.TaskEvent{{NodeID: 3}, {NodeID: 8}}}
	scheduler, runs := schedulerRig(store)
	scheduler.fireFindings(nil)

	if len(*runs) != 0 {
		t.Fatal("no trigger should fire")
	}
	if got := store.state[schedKeyLastFinding]; got != "8" {
		t.Fatalf("watermark = %q, want 8", got)
	}
}

func TestSchedulerFindingFiresOnlyMatchingTriggers(t *testing.T) {
	store := &fakeSchedStore{
		findings: []db.TaskEvent{{NodeID: 6, TaskID: 2, TaskDesc: "desc", TaskGoal: "goal", VulnClass: "xss", Severity: "high", Summary: "reflected"}},
		triggers: []*db.AgentTrigger{
			{ID: 1, AgentKey: "watcher", OnFinding: true, FindingMessage: "found"},
			{ID: 2, AgentKey: "other", OnGoalMet: true, FindingMessage: "ignored"},
		},
	}
	scheduler, runs := schedulerRig(store)
	scheduler.fireFindings(store.triggers)

	if len(*runs) != 1 || (*runs)[0].agentKey != "watcher" {
		t.Fatalf("runs = %+v", *runs)
	}
	run := (*runs)[0]
	if run.taskID != 2 || !run.mergeable || run.taskDesc != "desc" || run.taskGoal != "goal" {
		t.Fatalf("wrong binding: %+v", run)
	}
	if !strings.Contains(run.message, "Finding: [xss/high] reflected") {
		t.Fatalf("wrong footer: %q", run.message)
	}
	if store.state[schedKeyLastFinding] != "6" {
		t.Fatal("watermark not advanced")
	}
}

func TestSchedulerGoalsConsumedOnce(t *testing.T) {
	store := &fakeSchedStore{
		goals:    []db.TaskEvent{{NodeID: 2, TaskID: 1, Summary: "first"}, {NodeID: 5, TaskID: 3, Summary: "second"}},
		triggers: []*db.AgentTrigger{{ID: 1, AgentKey: "goal", OnGoalMet: true, GoalMessage: "met"}},
	}
	scheduler, runs := schedulerRig(store)
	scheduler.fireGoals(store.triggers)
	if len(*runs) != 2 {
		t.Fatalf("first pass fired %d, want 2", len(*runs))
	}
	scheduler.fireGoals(store.triggers)
	if len(*runs) != 2 {
		t.Fatalf("second pass replayed goals: %d", len(*runs))
	}
	if !strings.Contains((*runs)[1].message, "Goal met: second") {
		t.Fatalf("wrong footer: %q", (*runs)[1].message)
	}
	var consumed []int64
	if err := json.Unmarshal([]byte(store.state[schedKeyFiredGoals]), &consumed); err != nil || len(consumed) != 2 {
		t.Fatalf("fired set = %q (%v)", store.state[schedKeyFiredGoals], err)
	}
}

func TestSchedulerToolCallsFilterAndSkipFailedReport(t *testing.T) {
	store := &fakeSchedStore{
		toolCalls: []db.TaskEvent{
			{NodeID: 1, TaskID: 1, Tool: "bash", ToolInput: strings.Repeat("i", 1600), ToolOutput: "ok"},
			{NodeID: 2, TaskID: 1, Tool: "Write", ToolInput: "x", ToolOutput: "ok"},
			{NodeID: 3, TaskID: 1, Tool: "report_finding", ToolIsErr: true, ToolInput: "x", ToolOutput: "broken"},
		},
		triggers: []*db.AgentTrigger{
			{ID: 1, AgentKey: "bash", OnToolCall: true, ToolNames: []string{"BASH"}, ToolCallMessage: "called"},
			{ID: 2, AgentKey: "report", OnToolCall: true, ToolNames: []string{"report_finding"}, ToolCallMessage: "report"},
		},
	}
	scheduler, runs := schedulerRig(store)
	scheduler.fireToolCalls(store.triggers)

	if len(*runs) != 1 {
		t.Fatalf("runs = %+v", *runs)
	}
	run := (*runs)[0]
	if run.agentKey != "bash" || !strings.Contains(run.title, "Tool trigger · bash · task#1") {
		t.Fatalf("wrong run: %+v", run)
	}
	if !strings.Contains(run.message, "…(truncated, 1600 chars in total)") {
		t.Fatalf("input not truncated: %q", run.message)
	}
	if store.state[schedKeyLastToolCall] != "3" {
		t.Fatalf("watermark = %q, want 3", store.state[schedKeyLastToolCall])
	}
}

func TestSchedulerToolCallErrorMarker(t *testing.T) {
	store := &fakeSchedStore{
		toolCalls: []db.TaskEvent{{NodeID: 4, TaskID: 7, Tool: "Bash", ToolInput: "false", ToolOutput: "exit 1", ToolIsErr: true}},
		triggers:  []*db.AgentTrigger{{ID: 1, AgentKey: "err", OnToolCall: true, ToolNames: []string{"Bash"}}},
	}
	scheduler, runs := schedulerRig(store)
	scheduler.fireToolCalls(store.triggers)
	if len(*runs) != 1 || !strings.Contains((*runs)[0].message, "[error] exit 1") {
		t.Fatalf("runs = %+v", *runs)
	}
}

func TestSchedulerTaskTimeoutsAndCreates(t *testing.T) {
	store := &fakeSchedStore{
		timeouts: []db.TaskEvent{{NodeID: 3, TaskID: 3, TaskGoal: "g"}},
		tasks:    []db.TaskEvent{{NodeID: 4, TaskID: 4}},
		triggers: []*db.AgentTrigger{
			{ID: 1, AgentKey: "timeout", OnTaskTimeout: true, TaskTimeoutMessage: "late"},
			{ID: 2, AgentKey: "create", OnTaskCreate: true, TaskCreateMessage: "new"},
		},
	}
	scheduler, runs := schedulerRig(store)
	scheduler.fireTaskTimeouts(store.triggers)
	scheduler.fireTaskCreates(store.triggers)

	if len(*runs) != 2 {
		t.Fatalf("runs = %+v", *runs)
	}
	if (*runs)[0].agentKey != "timeout" || !strings.Contains((*runs)[0].message, "task timeout") {
		t.Fatalf("timeout run = %+v", (*runs)[0])
	}
	if (*runs)[1].agentKey != "create" || !strings.Contains((*runs)[1].message, "task creation") {
		t.Fatalf("create run = %+v", (*runs)[1])
	}
	if store.state[schedKeyLastTimeout] != "3" || store.state[schedKeyLastTaskCreate] != "4" {
		t.Fatalf("watermarks = %q/%q", store.state[schedKeyLastTimeout], store.state[schedKeyLastTaskCreate])
	}
}

func TestSchedulerStepSkipsWhenNoTriggers(t *testing.T) {
	store := &fakeSchedStore{state: map[string]string{schedKeyLastFinding: "9"}}
	scheduler, _ := schedulerRig(store)
	scheduler.step()
	if store.state[schedKeyLastFinding] != "9" {
		t.Fatal("empty trigger list changed state")
	}
}

func TestSchedulerWatermarkParsesGarbage(t *testing.T) {
	store := &fakeSchedStore{state: map[string]string{schedKeyLastFinding: "garbage"}, findings: []db.TaskEvent{{NodeID: 1}}}
	scheduler, _ := schedulerRig(store)
	if got := scheduler.watermark(schedKeyLastFinding); got != 0 {
		t.Fatalf("watermark = %d", got)
	}
	scheduler.fireFindings(nil)
	if store.state[schedKeyLastFinding] != strconv.FormatInt(1, 10) {
		t.Fatalf("state = %q", store.state[schedKeyLastFinding])
	}
}
