// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/itskaism/kudeta/agent"
)

// The skill ledger must key a hit by directory name and keep misses for the gap
// report. Rows carry dimensions only.

func TestMeteredSkillRecordsHitAndMiss(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg

	dir := t.TempDir()
	skillDir := filepath.Join(dir, "ledger-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: Display Name\ndescription: x\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := skill.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	m := &meteredSkill{pg: pg, reg: reg, agentKey: "worker", ri: agent.RunInfo{SessionID: "ledger-test"}}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM skill_usage WHERE session_id=$1`, "ledger-test") })

	// The registry lookup resolves the display name to its directory.
	m.record(json.RawMessage(`{"name":"Display Name","args":"abc"}`))
	// An unknown name is recorded as a miss and truncated to the cap.
	long := make([]byte, maxLedgerSkillName+20)
	for i := range long {
		long[i] = 'a'
	}
	m.record(json.RawMessage(`{"name":"` + string(long) + `"}`))
	// Malformed and empty calls write nothing.
	m.record(json.RawMessage(`not-json`))
	m.record(json.RawMessage(`{"name":"  "}`))

	rows, err := pg.Query(`SELECT skill, args_len, found FROM skill_usage WHERE session_id=$1 ORDER BY id`, "ledger-test")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		skill   string
		argsLen int
		found   bool
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.skill, &r.argsLen, &r.found); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(got), got)
	}
	if got[0].skill != "ledger-skill" || got[0].argsLen != 3 || !got[0].found {
		t.Fatalf("hit row = %+v", got[0])
	}
	if got[1].skill != strings.Repeat("a", maxLedgerSkillName) || got[1].found {
		t.Fatalf("miss row = %+v", got[1])
	}
}

func TestMeterSkillToolNilDBIsIdentity(t *testing.T) {
	if got := meterSkillTool(nil, nil, nil, "worker", agent.RunInfo{}); got != nil {
		t.Fatalf("nil DB should return the tool unchanged, got %v", got)
	}
	var tool actool.CoreTool
	if got := meterSkillTool(tool, nil, nil, "worker", agent.RunInfo{}); got != nil {
		t.Fatal("nil tool with nil DB should stay nil")
	}
}

func TestMeteredSkillCallRecords(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	m := &meteredSkill{pg: pg, agentKey: "worker", ri: agent.RunInfo{SessionID: "ledger-call"}}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM skill_usage WHERE session_id=$1`, "ledger-call") })

	base := actool.Build(actool.Spec{
		Name: "Skill",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			return actool.Result{}, nil
		},
	})
	m.CoreTool = base
	if _, err := m.Call(context.Background(), json.RawMessage(`{"name":"ghost","args":"xy"}`), nil); err != nil {
		t.Fatal(err)
	}
	var found bool
	var skillName string
	if err := pg.QueryRow(`SELECT skill, found FROM skill_usage WHERE session_id=$1`, "ledger-call").Scan(&skillName, &found); err != nil {
		t.Fatal(err)
	}
	if skillName != "ghost" || found {
		t.Fatalf("row = %s/%v", skillName, found)
	}
}
