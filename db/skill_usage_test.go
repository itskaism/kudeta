// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"testing"
)

func TestSkillUsageLedger(t *testing.T) {
	d := openTest(t)
	const (
		skillA  = "zz-test-skill-a"
		missing = "zz-test-skill-missing"
	)
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM skill_usage WHERE skill IN ($1,$2)`, skillA, missing)
	}
	cleanup()
	t.Cleanup(cleanup)

	rows := []*SkillUsage{
		{Skill: skillA, AgentKey: "worker", TaskID: 991, ExplorationID: 5, IntentID: 7, ArgsLen: 12, Found: true},
		{Skill: skillA, AgentKey: "worker", TaskID: 991, ExplorationID: 5, Found: true},
		{Skill: skillA, AgentKey: "planner", TaskID: 992, ExplorationID: 6, Found: true},
		{Skill: skillA, AgentKey: "chatbot", SessionID: "conv-1", Found: true},
		{Skill: missing, AgentKey: "worker", TaskID: 991, Found: false},
		{Skill: missing, AgentKey: "worker", TaskID: 991, Found: false},
	}
	for _, row := range rows {
		if err := d.InsertSkillUsage(row); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := d.SkillStats()
	if err != nil {
		t.Fatal(err)
	}
	var got *SkillStat
	for i := range stats {
		if stats[i].Skill == skillA {
			got = &stats[i]
		}
		if stats[i].Skill == missing {
			t.Fatalf("miss in SkillStats: %+v", stats[i])
		}
	}
	if got == nil {
		t.Fatalf("%s absent from stats", skillA)
	}
	if got.Calls != 4 || got.Tasks != 2 || len(got.Agents) != 3 || got.LastUsed == nil {
		t.Fatalf("stat=%+v", got)
	}

	misses, err := d.MissingSkillStats(10)
	if err != nil {
		t.Fatal(err)
	}
	var missCalls int
	for _, miss := range misses {
		if miss.Skill == missing {
			missCalls = miss.Calls
		}
	}
	if missCalls != 2 {
		t.Fatalf("miss calls=%d", missCalls)
	}

	calls, err := d.RecentSkillCalls(skillA, 10)
	if err != nil || len(calls) != 4 {
		t.Fatalf("calls=%d err=%v", len(calls), err)
	}
	for i := 1; i < len(calls); i++ {
		if calls[i].TS.After(calls[i-1].TS) {
			t.Fatal("calls not newest-first")
		}
	}
	byTask, err := d.SkillCallsByTask(991)
	if err != nil {
		t.Fatal(err)
	}
	var taskCalls int
	for _, stat := range byTask {
		if stat.Skill == skillA {
			taskCalls = stat.Calls
		}
	}
	if taskCalls != 2 {
		t.Fatalf("task calls=%d", taskCalls)
	}

	gaps, err := d.SkillGaps(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	var gap *SkillGap
	for i := range gaps {
		if gaps[i].Skill == missing {
			gap = &gaps[i]
		}
		if gaps[i].Misses == 0 {
			t.Fatalf("gap without misses: %+v", gaps[i])
		}
	}
	if gap == nil || gap.Misses != 2 || gap.Hits != 0 || gap.AgentKey != "worker" {
		t.Fatalf("gap=%+v", gap)
	}
}
