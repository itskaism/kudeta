// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"testing"
)

func TestAgentTriggerLifecycle(t *testing.T) {
	d := openTest(t)
	const agentKey = "zz-trigger-agent"
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM agent_triggers WHERE agent_key=$1`, agentKey) })

	trigger, err := d.CreateTrigger(&AgentTrigger{
		AgentKey: agentKey, Enabled: true, IntervalSec: 60, OnFinding: true,
		FindingMessage: "finding", ToolNames: []string{"Bash", "HTTP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if trigger.ID == 0 || len(trigger.ToolNames) != 2 || trigger.ToolNames[1] != "HTTP" ||
		trigger.LastFire != nil {
		t.Fatalf("created=%+v", trigger)
	}

	list, err := d.ListTriggersFor(agentKey)
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	if enabled, _ := d.ListEnabledTriggers(); len(enabled) == 0 {
		t.Fatal("enabled trigger absent")
	}

	trigger.IntervalSec = 120
	trigger.OnGoalMet = true
	trigger.GoalMessage = "goal"
	trigger.ToolNames = nil
	if err := d.UpdateTrigger(trigger); err != nil {
		t.Fatal(err)
	}
	list, _ = d.ListTriggersFor(agentKey)
	if len(list) != 1 || list[0].IntervalSec != 120 || !list[0].OnGoalMet ||
		list[0].GoalMessage != "goal" || len(list[0].ToolNames) != 0 {
		t.Fatalf("updated=%+v", list)
	}

	if err := d.TouchTriggerFire(trigger.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = d.ListTriggersFor(agentKey)
	if len(list) != 1 || list[0].LastFire == nil {
		t.Fatalf("last fire not recorded: %+v", list)
	}

	trigger.Enabled = false
	if err := d.UpdateTrigger(trigger); err != nil {
		t.Fatal(err)
	}
	enabled, _ := d.ListEnabledTriggers()
	for _, item := range enabled {
		if item.ID == trigger.ID {
			t.Fatal("disabled trigger still enabled")
		}
	}

	if err := d.DeleteTrigger(trigger.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTriggersFor(agentKey); len(list) != 0 {
		t.Fatalf("delete left %+v", list)
	}

	if _, err := d.CreateTrigger(&AgentTrigger{AgentKey: agentKey}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteTriggersForAgent(agentKey); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTriggersFor(agentKey); len(list) != 0 {
		t.Fatalf("agent delete left %+v", list)
	}
}

func TestSchedulerStateAndEvents(t *testing.T) {
	d := openTest(t)
	const key = "zz-sched-key"
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM scheduler_state WHERE key=$1`, key) })

	if value, err := d.GetSchedState(key); err != nil || value != "" {
		t.Fatalf("missing key=%q err=%v", value, err)
	}
	if err := d.SetSchedState(key, "10"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSchedState(key, "20"); err != nil {
		t.Fatal(err)
	}
	if value, err := d.GetSchedState(key); err != nil || value != "20" {
		t.Fatalf("value=%q err=%v", value, err)
	}

	task, err := d.CreateTask("trigger events", "event goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	store := d.Exploration(task.ExplorationID)

	finding, err := store.AddNode(KindFinding, map[string]any{
		"summary": "found sql injection", "vulnclass": "sqli", "severity": SeverityHigh,
	}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	goal, err := store.AddGoal(map[string]any{"text": "take the app"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeState(goal, "met"); err != nil {
		t.Fatal(err)
	}
	inputStep, err := store.AppendActivity(Activity{Worker: "worker", Kind: "tool_use",
		Tool: "Bash", ToolUseID: "call-1", Detail: `{"cmd":"id"}`})
	if err != nil {
		t.Fatal(err)
	}
	resultStep, err := store.AppendActivity(Activity{Worker: "worker", Kind: "tool_result",
		Tool: "Bash", ToolUseID: "call-1", Detail: "uid=0", IsError: false})
	if err != nil {
		t.Fatal(err)
	}
	maxTask := task.ID
	if err := d.SetSchedState(key, "task-watermark"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE tasks SET status='timeout' WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}

	findings, err := d.NewFindingsSince(0)
	if err != nil {
		t.Fatal(err)
	}
	foundFinding := false
	for _, event := range findings {
		if event.NodeID == finding {
			foundFinding = event.TaskID == task.ID && event.VulnClass == "sqli" &&
				event.Severity == SeverityHigh && event.Summary == "found sql injection"
		}
	}
	if !foundFinding {
		t.Fatal("finding event missing from NewFindingsSince")
	}

	goals, err := d.MetGoals()
	if err != nil {
		t.Fatal(err)
	}
	foundGoal := false
	for _, event := range goals {
		if event.NodeID == goal && event.TaskID == task.ID && event.Summary == "take the app" {
			foundGoal = true
		}
	}
	if !foundGoal {
		t.Fatal("met goal event missing")
	}

	timeouts, err := d.TimedOutTasksSince(0)
	if err != nil {
		t.Fatal(err)
	}
	foundTimeout := false
	for _, event := range timeouts {
		if event.TaskID == task.ID && event.NodeID == task.ID && event.Summary == task.Goal {
			foundTimeout = true
		}
	}
	if !foundTimeout {
		t.Fatal("timeout event missing")
	}

	tasks, err := d.NewTasksSince(maxTask - 1)
	if err != nil {
		t.Fatal(err)
	}
	foundTask := false
	for _, event := range tasks {
		if event.TaskID == task.ID {
			foundTask = true
		}
	}
	if !foundTask {
		t.Fatal("new task event missing")
	}

	calls, err := d.NewToolCallsSince(inputStep - 1)
	if err != nil {
		t.Fatal(err)
	}
	foundCall := false
	for _, event := range calls {
		if event.NodeID == resultStep {
			foundCall = event.TaskID == task.ID && event.Tool == "Bash" &&
				event.ToolInput == `{"cmd":"id"}` && event.ToolOutput == "uid=0"
		}
	}
	if !foundCall {
		t.Fatal("tool call event missing")
	}
}
