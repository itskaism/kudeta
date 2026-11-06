// SPDX-License-Identifier: AGPL-3.0-or-later
// Assembly behavior: visible skills reach the runtime as the Skill meta-tool.

package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func packsSkillTool(tools []actool.CoreTool) bool {
	for _, t := range tools {
		if t.Name() == "Skill" {
			return true
		}
	}
	return false
}

// A skill directory visible to an agent must surface as the single Skill
// meta-tool. Visibility keys on the directory name, while invisible skills
// must not leak into the set.
func TestAugmentPacksOnlyVisibleSkills(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()

	root := t.TempDir()
	const visible = "t-visible-skill"
	if err := os.MkdirAll(filepath.Join(root, visible), 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: t-visible-skill\ndescription: exercise assembly\n---\nbody"
	if err := os.WriteFile(filepath.Join(root, visible, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	wireAgentAugment(pg, root, nil)
	t.Cleanup(func() { agent.ToolAugment = nil })

	a, _ := pg.GetAgentByKey("planner")
	if a == nil {
		t.Fatal("planner agent missing")
	}
	before, _ := pg.AgentSkillNames(a.ID)
	if err := pg.SetAgentSkillVisibility(a.ID, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.SetAgentSkillVisibility(a.ID, before) })

	extra, _, cleanup := agent.ToolAugment(context.Background(), "planner")
	cleanup()
	if packsSkillTool(extra) {
		t.Fatal("invisible skill already packed")
	}

	if err := pg.ToggleSkillVisibility(a.ID, visible, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.ToggleSkillVisibility(a.ID, visible, false) })

	extra, def, cleanup := agent.ToolAugment(context.Background(), "planner")
	defer cleanup()
	if !packsSkillTool(extra) {
		t.Fatal("visible skill missing from augmentation")
	}
	if def.UnlockSkill == nil {
		t.Fatal("skill-gated MCP unlock callback missing")
	}

	// The full assembly path appends extra tools to the base list.
	combined, _, done := agent.AugmentTools(context.Background(), "planner", []actool.CoreTool{})
	defer done()
	if !packsSkillTool(combined) {
		t.Fatal("AugmentTools did not surface the Skill meta-tool")
	}
}

// An agent key with no row yields no augmentation and no cleanup panic.
func TestAugmentUnknownAgentIsEmpty(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()
	wireAgentAugment(pg, t.TempDir(), nil)
	t.Cleanup(func() { agent.ToolAugment = nil })

	extra, def, cleanup := agent.ToolAugment(context.Background(), "no-such-agent-key")
	if len(extra) != 0 || def.Unlock != nil {
		t.Fatalf("unknown agent got augmentation: %+v %+v", extra, def)
	}
	if cleanup != nil {
		cleanup()
	}
}

// The resolver keeps bound+enabled rows decorated, drops unbound/disabled
// rows, injects bound domain tools missing from the base, and turns shell
// declarations into Bash hints. Host tools with no row pass through.
func TestToolResolverFilteringAndInjection(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()

	const (
		bound    = "zresolver_bound"
		disabled = "zresolver_disabled"
		other    = "zresolver_other"
		domain   = "zresolver_domain"
		shell    = "zresolver_shell"
	)
	for _, key := range []string{bound, disabled, other, domain, shell} {
		_, _ = pg.Exec(`DELETE FROM tools WHERE key=$1`, key)
	}
	t.Cleanup(func() {
		for _, key := range []string{bound, disabled, other, domain, shell} {
			_, _ = pg.Exec(`DELETE FROM tools WHERE key=$1`, key)
		}
	})
	mk := func(key, desc string, agents []string) {
		if err := pg.CreateCustomTool(&db.Tool{Key: key, Description: desc, Agents: agents, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	mk(bound, "row description", []string{"planner"})
	mk(disabled, "disabled description", []string{"planner"})
	mk(other, "other description", []string{"worker"})
	mk(domain, "domain description", []string{"planner"})
	if err := pg.CreateCustomTool(&db.Tool{Key: shell, Description: "nmap installed", Agents: []string{"planner"}, Enabled: true, Kind: "shell"}); err != nil {
		t.Fatal(err)
	}
	if err := pg.UpdateTool(disabled, "disabled description", nil, json.RawMessage(`["planner"]`), false); err != nil {
		t.Fatal(err)
	}

	savedResolve, savedPolicy := agent.ToolResolve, agent.FindingTrafficBindingEnabled
	t.Cleanup(func() { agent.ToolResolve, agent.FindingTrafficBindingEnabled = savedResolve, savedPolicy })

	domainTool := roTool(domain, "instance description",
		objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("domain"), nil })
	wireTools(pg, map[string]actool.CoreTool{domain: domainTool})
	if agent.ToolResolve == nil {
		t.Fatal("resolver not installed")
	}

	base := []actool.CoreTool{
		roTool("Bash", "run commands", objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("bash"), nil }),
		roTool(bound, "code description", objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("bound"), nil }),
		roTool(disabled, "code description", objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("disabled"), nil }),
		roTool(other, "code description", objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("other"), nil }),
		roTool("zresolver_host", "host description", objSchema(nil), func(context.Context, json.RawMessage) (actool.Result, error) { return actool.Text("host"), nil }),
	}
	out := agent.ToolResolve(context.Background(), "planner", base)

	names := map[string]actool.CoreTool{}
	for _, tool := range out {
		names[tool.Name()] = tool
	}
	if _, ok := names[disabled]; ok {
		t.Fatal("disabled row survived")
	}
	if _, ok := names[other]; ok {
		t.Fatal("row bound to another agent survived")
	}
	if _, ok := names["zresolver_host"]; !ok {
		t.Fatal("host tool without a row was dropped")
	}
	if got := names[bound].Description(); got != "row description" {
		t.Fatalf("bound row not decorated: %q", got)
	}
	injected, ok := names[domain]
	if !ok {
		t.Fatal("bound domain tool not injected")
	}
	if injected.Description() != "domain description" {
		t.Fatalf("injected domain tool not decorated: %q", injected.Description())
	}
	if got := names["Bash"].Description(); !strings.Contains(got, "zresolver_shell: nmap installed") {
		t.Fatalf("shell declaration missing from Bash: %q", got)
	}
}

// Startup seeds the code-default prompt for every builtin agent.
func TestSeedPromptsInstallsDefaults(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	for key, tmpl := range agent.BuiltinPromptSeeds() {
		a, err := m.pg.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("%s agent missing: %v", key, err)
		}
		cur, err := m.pg.CurrentPrompt(a.ID)
		if err != nil || cur == "" {
			t.Fatalf("%s prompt not seeded: %v", key, err)
		}
		if key == "planner" && cur != tmpl {
			t.Fatalf("planner prompt differs from the current default")
		}
	}
}
