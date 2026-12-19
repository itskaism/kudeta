// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

// normalizeDirection fingerprints an intent summary for stagnation detection:
// lowercased, whitespace collapsed, every digit run reduced to '#'. Ids, counts
// and URLs therefore compare equal across retries of the same direction.
func normalizeDirection(summary string) string {
	var b strings.Builder
	inDigit := false
	for _, r := range strings.ToLower(strings.Join(strings.Fields(summary), " ")) {
		if r >= '0' && r <= '9' {
			if !inDigit {
				b.WriteByte('#')
			}
			inDigit = true
			continue
		}
		inDigit = false
		b.WriteRune(r)
	}
	return b.String()
}

// stagnationMinRepeats is the number of identical directions that makes the
// planner look stuck.
const stagnationMinRepeats = 3

// detectStagnation reports up to three directions repeated at least
// stagnationMinRepeats times among finished intents without any finding newer
// than the first attempt. It is a pure function over nodes.
func detectStagnation(done, findings []*db.Node) []map[string]any {
	type direction struct {
		firstID int64
		repeats int
		summary string
	}
	seen := map[string]*direction{}
	var order []string
	for _, node := range done {
		var payload map[string]any
		_ = json.Unmarshal(node.Payload, &payload)
		summary, _ := payload["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			continue
		}
		fingerprint := normalizeDirection(summary)
		if fingerprint == "" {
			continue
		}
		d, ok := seen[fingerprint]
		if !ok {
			d = &direction{firstID: node.ID, summary: summary}
			seen[fingerprint] = d
			order = append(order, fingerprint)
		}
		if node.ID < d.firstID {
			d.firstID = node.ID
			d.summary = summary
		}
		d.repeats++
	}
	var out []map[string]any
	for _, fingerprint := range order {
		d := seen[fingerprint]
		if d.repeats < stagnationMinRepeats {
			continue
		}
		yielded := false
		for _, finding := range findings {
			if finding.ID > d.firstID {
				yielded = true
				break
			}
		}
		if yielded {
			continue
		}
		out = append(out, map[string]any{"direction": d.summary, "repeats": d.repeats, "since": d.firstID})
		if len(out) >= 3 {
			break
		}
	}
	return out
}

// compactIntents reduces intents to id/summary/state plus the lineage edges the
// planner needs (parents and yields), keeping payloads out of the result. The
// asset anchor falls back through the legacy plural/singular payload keys.
func compactIntents(nodes []*db.Node, parentsOf, yieldsOf map[int64][]int64) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		var payload map[string]any
		_ = json.Unmarshal(node.Payload, &payload)
		entry := map[string]any{"id": node.ID, "summary": payload["summary"], "state": node.State}
		if node.Inherited {
			entry["source_task_id"] = node.SourceTaskID
			entry["inherited"] = true
		}
		if anchors, ok := payload["asset_ids"]; ok && anchors != nil {
			entry["asset_ids"] = anchors
		} else if anchors, ok := payload["target_ids"]; ok && anchors != nil {
			entry["asset_ids"] = anchors
		} else if anchor, ok := payload["target_id"]; ok && anchor != nil && anchor != "" {
			entry["asset_ids"] = []any{anchor}
		}
		if parents := parentsOf[node.ID]; len(parents) > 0 {
			entry["parents"] = parents
		}
		if yields := yieldsOf[node.ID]; len(yields) > 0 {
			entry["yields"] = yields
		}
		out = append(out, entry)
	}
	return out
}

// ToolSet is one run's view of the dual graph. Per-run callbacks live here too.
type ToolSet struct {
	findingRecorder FindingRecorder
	as              *db.AssetStore
	cs              *db.CompanyStore
	ts              *db.ExplorationStore
	worker          string
	taskID          int64
	// coverageDisabled is inverted: the zero value matches the DB default
	// (enabled). Disabling drops the coverage block and the coverage-only tool.
	coverageDisabled bool
	// ownerNode is the lineage anchor for asset writes; 0 = none.
	ownerNode int64
	GoalMet   bool
	Reason    string
	writes    WriteCounts
	// killWork/steerWork are engine callbacks for the planner's work controls.
	killWork  func(intentID int64) error
	steerWork func(intentID int64, msg string) error
	// enrich receives DNS/HTTP completion triggers.
	enrich EnrichTrigger
	// notify wakes the planner for a relevant graph change.
	notify func()
	// notifyFinding carries (intentID, summary) on a reported finding.
	notifyFinding func(intentID int64, summary string)
	// notifyGoal wakes the planner once with all texts added by one set_goals.
	notifyGoal func(texts []string)
	// notifyHint is the same batch-aware wake for add_hint.
	notifyHint func(texts []string)
	// resumeTask revives a terminal task when a runtime goal is added.
	resumeTask func()
}

func (t *ToolSet) SetNotifyGoal(fn func([]string)) { t.notifyGoal = fn }
func (t *ToolSet) SetNotifyHint(fn func([]string)) { t.notifyHint = fn }
func (t *ToolSet) SetResumeTask(fn func())         { t.resumeTask = fn }
func (t *ToolSet) SetNotify(fn func())             { t.notify = fn }
func (t *ToolSet) SetNotifyFinding(fn func(int64, string)) {
	t.notifyFinding = fn
}

// EnrichTrigger is the enrichment engine as seen from the tool layer.
type EnrichTrigger interface {
	ResolveDomain(id int64, host string)
	ProbeSite(id int64, url string)
}

// WriteCounts breaks persisted work down by node kind.
type WriteCounts struct {
	Facts    int
	Assets   int
	Findings int
}

func (w WriteCounts) Total() int { return w.Facts + w.Assets + w.Findings }

func (w WriteCounts) String() string {
	return fmt.Sprintf("facts=%d assets=%d findings=%d", w.Facts, w.Assets, w.Findings)
}

func (t *ToolSet) Writes() WriteCounts { return t.writes }

func NewToolSet(ts *db.ExplorationStore, worker string) *ToolSet {
	return &ToolSet{ts: ts, worker: worker}
}

func (t *ToolSet) SetTaskID(id int64) { t.taskID = id }

// SetCoverageEnabled stores the inverse so the zero value means enabled.
func (t *ToolSet) SetCoverageEnabled(enabled bool) { t.coverageDisabled = !enabled }

func (t *ToolSet) CoverageDisabled() bool { return t.coverageDisabled }

// coverageOnlyTools only make sense with a coverage denominator.
var coverageOnlyTools = map[string]bool{"list_untested_assets": true}

func (t *ToolSet) DropCoverageTools(tools []actool.CoreTool) []actool.CoreTool {
	if !t.coverageDisabled {
		return tools
	}
	out := tools[:0:0]
	for _, tool := range tools {
		if coverageOnlyTools[tool.Name()] {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// Cross-task accessors bind the tool logic to this store for host-side calls.
func (t *ToolSet) GraphOverviewTool() actool.CoreTool      { return t.graphOverview() }
func (t *ToolSet) ListFindingsTool() actool.CoreTool       { return t.listFindings() }
func (t *ToolSet) GetWorkerTraceTool() actool.CoreTool     { return t.getWorkerTrace() }
func (t *ToolSet) ListWorkerTracesTool() actool.CoreTool   { return t.listWorkerTraces() }
func (t *ToolSet) SearchWorkerTracesTool() actool.CoreTool { return t.searchAllWorkerTraces() }
func (t *ToolSet) NodeDetailTool() actool.CoreTool         { return t.nodeDetail() }
func (t *ToolSet) AddHintTool() actool.CoreTool            { return t.addHint() }

func (t *ToolSet) SetEnrich(e EnrichTrigger) { t.enrich = e }

func (t *ToolSet) SetOwnerNode(id int64) { t.ownerNode = id }

func (t *ToolSet) anchorOwner(assetID int64) {
	if t.ts != nil && t.ownerNode > 0 && assetID > 0 {
		_ = t.ts.Anchor(t.ownerNode, assetID)
	}
}

// pid parses an id given as a number or numeric string.
func pid(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return v
	}
	return 0
}

func pidList(raw []json.RawMessage) []int64 {
	var out []int64
	for _, item := range raw {
		if id := pid(item); id > 0 {
			out = append(out, id)
		}
	}
	return out
}

func obj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func intp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func idp(desc string) map[string]any { return intp(desc) }

func readTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		ReadOnly:    func(json.RawMessage) bool { return true },
		Concurrent:  func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return run(ctx, in)
		},
	})
}

func writeTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return run(ctx, in)
		},
	})
}

// readExpTool/writeExpTool add the nil-store guard. A nil store is possible for
// the seed-only shell and for the server-level registry, which can bind domain
// tools to agents that never run inside a task.
func (t *ToolSet) readExpTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return readTool(name, desc, schema, t.needExploration(name, run))
}

func (t *ToolSet) writeExpTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return writeTool(name, desc, schema, t.needExploration(name, run))
}

func (t *ToolSet) needExploration(name string, run func(context.Context, json.RawMessage) (actool.Result, error)) func(context.Context, json.RawMessage) (actool.Result, error) {
	return func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		if t.ts == nil {
			return actool.Errorf(name + " requires a task context (exploration graph): the current agent is not running inside a task, so the task's exploration graph is unavailable and this tool cannot be used. Use it inside a task, or switch to a cross-task read tool that takes a task_id (get_task_node_detail / list_task_findings / get_task_graph etc.)."), nil
		}
		return run(ctx, in)
	}
}

func jsonResult(v any) (actool.Result, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return actool.Text(string(b)), nil
}

// graphOverview is the planner's first situational read.
func (t *ToolSet) graphOverview() actool.CoreTool {
	return t.readExpTool("graph_overview",
		"(Exploration graph) distilled situational summary: asset counts, sites without endpoints, frontier, findings, hints (strategic hints from the human/main agent — must be incorporated when generating intents). Call it first when planning.",
		obj(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			return jsonResult(t.graphOverviewData())
		})
}

// graphOverviewData shapes the snapshot shared by the tool and by prompts.
func (t *ToolSet) graphOverviewData() map[string]any {
	out := map[string]any{}

	goals, _ := t.ts.ListByKind(db.KindGoal, 100)
	goalSummary := make([]map[string]any, 0, len(goals))
	for _, goal := range goals {
		var payload map[string]any
		_ = json.Unmarshal(goal.Payload, &payload)
		goalSummary = append(goalSummary, map[string]any{"id": goal.ID, "state": goal.State, "text": payload["text"]})
	}
	out["goals"] = goalSummary

	hints, _ := t.ts.ListByKind(db.KindHint, 50)
	hintSummary := make([]map[string]any, 0, len(hints))
	for _, hint := range hints {
		var payload map[string]any
		_ = json.Unmarshal(hint.Payload, &payload)
		entry := map[string]any{"id": hint.ID, "state": hint.State, "text": payload["text"]}
		if findingTrafficBindingEnabled() && payload["traffic_refs"] != nil {
			entry["traffic_refs"] = payload["traffic_refs"]
		}
		hintSummary = append(hintSummary, entry)
	}
	out["hints"] = hintSummary

	edges, _ := t.ts.Edges(5000)
	parentsOf := map[int64][]int64{}
	yieldsOf := map[int64][]int64{}
	factFrom := map[int64]int64{}
	for _, edge := range edges {
		switch edge.Rel {
		case db.RelDerivedFrom, db.RelSpawns:
			parentsOf[edge.To] = append(parentsOf[edge.To], edge.From)
		case db.RelYields:
			yieldsOf[edge.From] = append(yieldsOf[edge.From], edge.To)
			factFrom[edge.To] = edge.From
		}
	}

	// A covered member folds out only while it stays cold. A revived member is
	// hot again and must render this round.
	covered, _ := t.ts.CoveredMembers()
	var hotAtRender map[int64]bool
	if coldGraph, _, err := loadColdGraph(t.ts); err == nil {
		hotAtRender = coldGraph.hotSet()
	}
	hidden := func(id int64) bool { _, isCovered := covered[id]; return isCovered && !hotAtRender[id] }

	const openIntentsCap = 30
	frontier, _ := t.ts.Frontier(openIntentsCap)
	out["open_intents"] = compactIntents(frontier, parentsOf, yieldsOf)

	allIntents, _ := t.ts.ListByKind(db.KindIntent, 300)
	var running, recentDone []*db.Node
	for _, node := range allIntents {
		switch node.State {
		case "running":
			running = append(running, node)
		case "done", "blocked", "exhausted":
			if hidden(node.ID) {
				continue
			}
			recentDone = append(recentDone, node)
		}
	}
	out["running_intents"] = compactIntents(running, parentsOf, yieldsOf)
	if finished, err := t.ts.CountFinishedIntents(); err == nil {
		out["done_intents_total"] = finished
	}
	if open, err := t.ts.CountOpenIntents(); err == nil {
		out["frontier_open"] = open
	} else {
		out["frontier_open"] = len(frontier)
	}

	findingNodes, _ := t.ts.ListByKind(db.KindFinding, 1000)
	factNodes, _ := t.ts.ListByKind(db.KindFact, 1000)
	out["findings_total"] = len(findingNodes)
	out["facts"] = len(factNodes)

	if stale := detectStagnation(recentDone, findingNodes); len(stale) > 0 {
		out["stagnation_warning"] = map[string]any{
			"directions":  stale,
			"instruction": "these directions were dispatched repeatedly with zero findings produced since their first attempt — do NOT re-dispatch the same approach again; open a materially different direction, or judge the goal on the existing evidence instead of grinding",
		}
	}

	const findingListCap = 10
	findingList := make([]map[string]any, 0, findingListCap)
	for _, node := range findingNodes {
		if len(findingList) >= findingListCap {
			break
		}
		var payload map[string]any
		_ = json.Unmarshal(node.Payload, &payload)
		entry := map[string]any{"id": node.ID, "summary": payload["summary"]}
		if from := factFrom[node.ID]; from > 0 {
			entry["from_intent"] = from
		}
		findingList = append(findingList, entry)
	}
	out["finding_list"] = findingList

	const recentFactsCap = 20
	recentFacts := make([]map[string]any, 0, recentFactsCap)
	for _, node := range factNodes {
		if len(recentFacts) >= recentFactsCap {
			break
		}
		if hidden(node.ID) {
			continue
		}
		entry := compactNode(node)
		if from := factFrom[node.ID]; from > 0 {
			entry["from_intent"] = from
		}
		var payload map[string]any
		if json.Unmarshal(node.Payload, &payload) == nil {
			if confidence, ok := payload["confidence"].(string); ok && confidence != "" {
				entry["confidence"] = confidence
			}
		}
		recentFacts = append(recentFacts, entry)
	}
	out["recent_facts"] = recentFacts

	const recentDoneCap = 12
	if len(recentDone) > recentDoneCap {
		recentDone = recentDone[:recentDoneCap]
	}
	out["recent_done_intents"] = compactIntents(recentDone, parentsOf, yieldsOf)

	const coldDigestsCap = 15
	if digests, more := coldDigestsRecent(t.ts, coldDigestsCap); len(digests) > 0 {
		out["cold_digests"] = digests
		if len(more) > 0 {
			out["cold_digests_more"] = more
		}
	}

	if description, goal, err := t.ts.Root(); err == nil {
		out["task"] = map[string]any{"description": description, "goal": goal}
	}
	out["related_tasks"] = t.relatedTaskOverviews()

	if t.as != nil && t.ts != nil && t.taskID > 0 {
		coverage := map[string]any{}
		if !t.coverageDisabled {
			if cov, err := t.as.TaskCoverageWithSources(t.taskID); err == nil {
				coverage["denominator"] = cov.Denominator
				coverage["tested"] = cov.Tested
				coverage["by_type"] = cov.ByType
				coverage["note"] = "coverage = asset test coverage (including endpoints and all kinds of related assets), a rough estimate for reference only: includes the current task's and directly related tasks' scopes and fact anchors; related scopes are read-only. Container-type assets/mass enumeration skew it low — don't take it as fully tested; use add_task_scope to extend this task's scope, list_untested_assets to see untested assets [usually no need to call list_untested_assets; just proceed with the task];"
				if cov.Denominator == 0 {
					coverage["pct"] = nil
					coverage["status"] = "scope not anchored"
				} else {
					coverage["pct"] = cov.Pct
				}
			}
		}
		if hosts, err := t.as.HostsByTaskWithSources(t.taskID); err == nil {
			coverage["host_count"] = len(hosts)
		}
		if len(coverage) > 0 {
			out["coverage"] = coverage
		}
	}

	if credentials := t.taskCredentialOverview(); credentials != nil {
		out["task_credentials"] = credentials
		out["task_credentials_note"] = "test accounts for this task; use the matching entry for authenticated testing instead of registering a new account; entries with an empty password mean you must register that account first (strong unique password) and record it via save_task_credential; ALWAYS record accounts you register via save_task_credential"
	}
	return out
}

func inheritedMap(m map[string]any, sourceTaskID int64) map[string]any {
	m["source_task_id"] = sourceTaskID
	m["inherited"] = true
	return m
}

const (
	relatedOverviewTotalTextRunes      = 48_000
	relatedOverviewMaxTextPerSource    = 8_000
	relatedOverviewMaxGoalsPerSource   = 8
	relatedOverviewMaxHintsPerSource   = 6
	relatedOverviewMaxFactsPerSource   = 12
	relatedOverviewMaxFindingsPerTask  = 6
	relatedOverviewMaxIntentsPerTask   = 8
	relatedOverviewMaxScopePerSource   = 12
	relatedOverviewMaxDigestsPerSource = 6
)

// overviewTextBudget bounds inherited text and records whether anything was
// cut. Full evidence stays available through read tools.
type overviewTextBudget struct {
	remaining int
	truncated bool
}

func relatedOverviewBudgetForSources(sourceCount int) int {
	if sourceCount <= 0 {
		return 0
	}
	if sourceCount > db.MaxTaskSourceCount {
		sourceCount = db.MaxTaskSourceCount
	}
	perSource := relatedOverviewTotalTextRunes / sourceCount
	if perSource > relatedOverviewMaxTextPerSource {
		perSource = relatedOverviewMaxTextPerSource
	}
	return perSource
}

// take trims one field to min(fieldLimit, remaining) runes with an ellipsis.
// It never splits UTF-8.
func (b *overviewTextBudget) take(value any, fieldLimit int) string {
	var text string
	switch v := value.(type) {
	case string:
		text = strings.TrimSpace(v)
	case nil:
		return ""
	default:
		text = strings.TrimSpace(fmt.Sprint(v))
	}
	if text == "" {
		return ""
	}
	if b.remaining <= 0 || fieldLimit <= 0 {
		b.truncated = true
		return ""
	}
	runes := []rune(text)
	limit := fieldLimit
	if limit > b.remaining {
		limit = b.remaining
	}
	if len(runes) > limit {
		b.truncated = true
		if limit == 1 {
			text = "…"
		} else {
			text = string(runes[:limit-1]) + "…"
		}
		runes = []rune(text)
	}
	b.remaining -= len(runes)
	return text
}

func recentTerminalIntents(store *db.ExplorationStore, limit int) []*db.Node {
	if limit <= 0 {
		return []*db.Node{}
	}
	const batch = 300
	cursor := int64(0)
	out := make([]*db.Node, 0, limit)
	for len(out) < limit {
		page, more, err := store.ListByKindPage(db.KindIntent, cursor, batch)
		if err != nil || len(page) == 0 {
			break
		}
		for _, intent := range page {
			switch intent.State {
			case "done", "blocked", "exhausted", "stopped":
				out = append(out, intent)
			}
			if len(out) >= limit {
				break
			}
		}
		if !more {
			break
		}
		cursor = page[len(page)-1].ID
	}
	return out
}

// relatedTaskOverviews renders direct source tasks with their own fold rules.
// It never descends into a source's sources.
func (t *ToolSet) relatedTaskOverviews() []map[string]any {
	sources, err := t.ts.DirectSourceStores()
	if err != nil {
		return []map[string]any{}
	}
	if len(sources) > db.MaxTaskSourceCount {
		sources = sources[:db.MaxTaskSourceCount]
	}
	perSourceBudget := relatedOverviewBudgetForSources(len(sources))
	out := make([]map[string]any, 0, len(sources))
	for _, source := range sources {
		store := source.Store
		hidden := hiddenMembersFor(store)
		budget := overviewTextBudget{remaining: perSourceBudget}
		item := map[string]any{
			"source_task_id": source.Task.TaskID,
			"inherited":      true,
			"task": map[string]any{
				"description": budget.take(source.Task.Description, 800),
				"goal":        budget.take(source.Task.Goal, 800),
				"status":      source.Task.Status,
			},
		}
		stats, statsErr := store.Stats()

		edges, _ := store.Edges(5000)
		parentsOf := map[int64][]int64{}
		yieldsOf := map[int64][]int64{}
		factFrom := map[int64]int64{}
		for _, edge := range edges {
			switch edge.Rel {
			case db.RelDerivedFrom, db.RelSpawns:
				parentsOf[edge.To] = append(parentsOf[edge.To], edge.From)
			case db.RelYields:
				yieldsOf[edge.From] = append(yieldsOf[edge.From], edge.To)
				factFrom[edge.To] = edge.From
			}
		}

		goals, _ := store.ListByKind(db.KindGoal, relatedOverviewMaxGoalsPerSource)
		goalSummary := make([]map[string]any, 0, len(goals))
		for _, goal := range goals {
			var payload map[string]any
			_ = json.Unmarshal(goal.Payload, &payload)
			goalSummary = append(goalSummary, inheritedMap(map[string]any{
				"id": goal.ID, "state": goal.State, "text": budget.take(payload["text"], 400),
			}, source.Task.TaskID))
		}
		item["goals"] = goalSummary

		hints, _ := store.ListByKind(db.KindHint, relatedOverviewMaxHintsPerSource)
		hintSummary := make([]map[string]any, 0, len(hints))
		for _, hint := range hints {
			var payload map[string]any
			_ = json.Unmarshal(hint.Payload, &payload)
			hintSummary = append(hintSummary, inheritedMap(map[string]any{
				"id": hint.ID, "state": hint.State, "text": budget.take(payload["text"], 400),
			}, source.Task.TaskID))
		}
		item["hints"] = hintSummary

		facts, _ := store.ListByKind(db.KindFact, relatedOverviewMaxFactsPerSource)
		findings, _ := store.ListByKind(db.KindFinding, relatedOverviewMaxFindingsPerTask)
		intentNodes, _ := store.ListByKind(db.KindIntent, 300)
		terminal := make(map[int64]bool, len(intentNodes))
		for _, intent := range intentNodes {
			terminal[intent.ID] = inheritedIntentSummaryState(intent.State)
		}
		item["facts"] = len(facts)
		item["findings"] = len(findings)
		if statsErr == nil {
			item["facts"] = stats[db.KindFact]
			item["findings"] = stats[db.KindFinding]
			if stats[db.KindGoal] > len(goals) || stats[db.KindHint] > len(hints) ||
				stats[db.KindFact] > len(facts) || stats[db.KindFinding] > len(findings) {
				budget.truncated = true
			}
		}

		recentFindings := make([]map[string]any, 0, len(findings))
		for _, finding := range findings {
			entry := inheritedMap(compactFinding(finding), source.Task.TaskID)
			entry["summary"] = budget.take(entry["summary"], 400)
			recentFindings = append(recentFindings, entry)
		}
		item["recent_findings"] = recentFindings

		recentFacts := make([]map[string]any, 0, len(facts))
		for _, fact := range facts {
			if hidden(fact.ID) {
				continue
			}
			entry := inheritedMap(compactNode(fact), source.Task.TaskID)
			entry["summary"] = budget.take(entry["summary"], 400)
			if from := factFrom[fact.ID]; from > 0 && terminal[from] {
				entry["from_intent"] = from
			}
			var payload map[string]any
			if json.Unmarshal(fact.Payload, &payload) == nil {
				if confidence, ok := payload["confidence"].(string); ok && confidence != "" {
					entry["confidence"] = confidence
				}
			}
			recentFacts = append(recentFacts, entry)
		}
		item["recent_facts"] = recentFacts

		recentDoneRaw := recentTerminalIntents(store, relatedOverviewMaxIntentsPerTask)
		recentDone := recentDoneRaw[:0]
		for _, intent := range recentDoneRaw {
			if hidden(intent.ID) {
				continue
			}
			recentDone = append(recentDone, intent)
		}
		for _, intent := range recentDone {
			intent.Inherited = true
			intent.SourceTaskID = source.Task.TaskID
		}
		intentResults := compactIntents(recentDone, parentsOf, yieldsOf)
		for i, intent := range recentDone {
			intentResults[i]["summary"] = budget.take(intentResults[i]["summary"], 400)
			activities, _, err := store.ActivityPageForTerminalIntent(intent.ID, 0, 20)
			if err != nil {
				continue
			}
			var resultSummary, textFallback string
			for _, activity := range activities {
				switch activity.Kind {
				case "result":
					resultSummary = activity.Summary
				case "text":
					textFallback = activity.Summary
				}
			}
			if resultSummary == "" {
				resultSummary = textFallback
			}
			if resultSummary != "" {
				intentResults[i]["result_summary"] = budget.take(resultSummary, 800)
			}
		}
		item["recent_intent_results"] = intentResults

		if digests, more := coldDigestsRecent(store, relatedOverviewMaxDigestsPerSource); len(digests) > 0 {
			for _, digest := range digests {
				digest["inherited"] = true
				digest["source_task_id"] = source.Task.TaskID
			}
			item["cold_digests"] = digests
			if len(more) > 0 {
				item["cold_digests_more"] = more
			}
		}
		if statsErr == nil {
			item["node_stats"] = stats
		}

		if t.as != nil {
			if scopeRows, err := t.as.ListTaskScope(source.Task.TaskID); err == nil && len(scopeRows) > 0 {
				scopeCount := len(scopeRows)
				if len(scopeRows) > relatedOverviewMaxScopePerSource {
					scopeRows = scopeRows[:relatedOverviewMaxScopePerSource]
					budget.truncated = true
				}
				scope := make([]map[string]any, 0, len(scopeRows))
				for _, row := range scopeRows {
					entry := map[string]any{"kind": row.Kind, "source": budget.take(row.Source, 300)}
					switch {
					case row.Domain != "":
						entry["value"] = budget.take(row.Domain, 400)
					case row.Net != "":
						entry["value"] = budget.take(row.Net, 400)
					case row.Value != "":
						entry["value"] = budget.take(row.Value, 400)
					case row.CompanyID != nil:
						entry["company_id"] = *row.CompanyID
					}
					scope = append(scope, entry)
				}
				item["asset_scope"] = scope
				item["asset_scope_count"] = scopeCount
			}
			if coverage, err := t.as.TaskCoverage(source.Task.TaskID, source.Task.ExplorationID); err == nil {
				item["asset_coverage"] = map[string]any{
					"denominator": coverage.Denominator,
					"tested":      coverage.Tested,
					"pct":         coverage.Pct,
					"by_type":     coverage.ByType,
				}
			}
		}
		if budget.truncated {
			item["summary_truncated"] = true
		}
		out = append(out, item)
	}
	return out
}

func inheritedIntentSummaryState(state string) bool {
	switch state {
	case "done", "blocked", "exhausted", "stopped":
		return true
	default:
		return false
	}
}

// compactNode keeps the identity and summary, dropping payload detail.
func compactNode(node *db.Node) map[string]any {
	var payload map[string]any
	_ = json.Unmarshal(node.Payload, &payload)
	entry := map[string]any{"id": node.ID, "state": node.State, "summary": payload["summary"]}
	if node.Inherited {
		inheritedMap(entry, node.SourceTaskID)
	}
	return entry
}

// compactFinding adds the vulnerability-only fields.
func compactFinding(node *db.Node) map[string]any {
	var payload map[string]any
	_ = json.Unmarshal(node.Payload, &payload)
	entry := map[string]any{"id": node.ID, "state": node.State, "summary": payload["summary"]}
	if node.Inherited {
		inheritedMap(entry, node.SourceTaskID)
	}
	if vulnClass, ok := payload["vulnclass"]; ok && vulnClass != nil && vulnClass != "" {
		entry["vulnclass"] = vulnClass
	}
	if severity, ok := payload["severity"]; ok && severity != nil && severity != "" {
		entry["severity"] = severity
	}
	return entry
}

func (t *ToolSet) listFindings() actool.CoreTool {
	return t.readExpTool("list_findings", "List the [confirmed findings] of this task and directly related tasks (compact: id+task_id+intent_id+vulnclass+severity+summary+state). Related-task entries carry source_task_id/inherited=true and are read-only. Only findings here; for ordinary exploration facts use list_facts, for details node_detail(id).",
		obj(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			findings, _ := t.ts.ListByKindWithSources(db.KindFinding, 500)
			if err := t.ts.PopulateFindingTrafficIDs(findings); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			intentOf, _ := t.ts.FindingIntentsWithSources()
			taskID := t.taskID
			if taskID <= 0 {
				taskID, _ = t.ts.TaskID()
			}
			out := make([]map[string]any, 0, len(findings))
			for _, node := range findings {
				entry := compactFinding(node)
				if node.FindingID > 0 {
					entry["finding_id"], entry["finding_node_id"], entry["traffic_count"] = node.FindingID, node.ID, node.TrafficCount
				}
				if node.Inherited {
					entry["task_id"] = node.SourceTaskID
				} else {
					entry["task_id"] = taskID
				}
				if intentID, ok := intentOf[node.ID]; ok {
					entry["intent_id"] = intentID
				}
				out = append(out, entry)
			}
			return jsonResult(out)
		})
}

// factsPageSize is the default list_facts page size.
const factsPageSize = 20

func (t *ToolSet) listFacts() actool.CoreTool {
	return t.readExpTool("list_facts", "Page through the [exploration facts/conclusions] of this task and directly related tasks, newest first (compact: id+summary+state; overlong summaries are truncated — full text via node_detail(id)). All parameters optional: limit (default 20, max 100), before (cursor; pass the previous page's next_before for an older page; omit/0 = the newest page), q (filter by summary keyword). Returns {facts, total, has_more, next_before}: total is the filtered count; when has_more=true, keep paging with next_before. Related-task entries carry source_task_id/inherited=true and are read-only. For findings see list_findings.",
		obj(map[string]any{
			"limit":  intp("number of entries to return, default 20, max 100"),
			"before": intp("pagination cursor: return only older facts with id below this value; omit or 0 = the newest page"),
			"q":      str("filter facts by summary keyword (case-insensitive); omit = no filter"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Limit  int    `json:"limit"`
				Before int64  `json:"before"`
				Q      string `json:"q"`
			}
			_ = json.Unmarshal(in, &input)
			limit := input.Limit
			if limit <= 0 {
				limit = factsPageSize
			}
			if limit > 100 {
				limit = 100
			}
			facts, hasMore, total, err := t.ts.ListByKindPageWithSources(db.KindFact, input.Before, limit, strings.TrimSpace(input.Q))
			if err != nil {
				return actool.Result{}, err
			}
			out := make([]map[string]any, 0, len(facts))
			for _, node := range facts {
				out = append(out, compactFact(node))
			}
			result := map[string]any{"facts": out, "total": total, "has_more": hasMore}
			if hasMore && len(facts) > 0 {
				result["next_before"] = facts[len(facts)-1].ID
			}
			return jsonResult(result)
		})
}

// factSummaryMax caps one fact summary in list_facts.
const factSummaryMax = 160

func compactFact(node *db.Node) map[string]any {
	entry := compactNode(node)
	if summary, ok := entry["summary"].(string); ok && len([]rune(summary)) > factSummaryMax {
		entry["summary"] = string([]rune(summary)[:factSummaryMax]) + "…"
		entry["summary_truncated"] = true
	}
	return entry
}

func (t *ToolSet) nodeDetail() actool.CoreTool {
	return t.readExpTool("node_detail", "Fetch the full content of an [exploration graph node] by id from this task or a directly related task. Inherited nodes carry source_task_id/inherited=true and are read-only. Only for exploration node ids returned by list_facts/list_findings/graph_overview; for assets use list_assets/asset_neighbors.",
		obj(map[string]any{"id": idp("exploration graph node id (not an asset id)")}, "id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(in, &input)
			id := pid(input.ID)
			if id <= 0 {
				return actool.Errorf("id is required"), nil
			}
			node, err := t.ts.GetNodeWithSources(id)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if node == nil {
				return actool.Errorf(fmt.Sprintf("exploration node %d not found. If you meant an asset, use list_assets / asset_neighbors (assets and exploration nodes are different id spaces; an asset id cannot be passed to node_detail).", id)), nil
			}
			if err := t.ts.PopulateFindingTrafficIDs([]*db.Node{node}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(node)
		})
}

// intentItem is one direction of an add_intent call.
type intentItem struct {
	Summary   string            `json:"summary"`
	AssetIDs  []json.RawMessage `json:"asset_ids"`
	ParentIDs []json.RawMessage `json:"parent_ids"`
	Priority  int               `json:"priority"`
}

// addOneIntent creates one intent after validating its confirmed-knowledge
// anchors. Parents may only be fact/finding nodes; parentless intents attach to
// the origin fact.
func (t *ToolSet) addOneIntent(it intentItem) (int64, error) {
	if strings.TrimSpace(it.Summary) == "" {
		return 0, fmt.Errorf("summary must not be empty")
	}
	parents := pidList(it.ParentIDs)
	for _, parentID := range parents {
		node, err := t.ts.GetNodeWithSources(parentID)
		if err != nil || node == nil {
			return 0, fmt.Errorf("parent_id %d does not exist in this task or directly related tasks: parent_ids must be ids of existing [fact/finding] nodes; leave parent_ids empty for a top-level brand-new direction", parentID)
		}
		if node.Kind != db.KindFact && node.Kind != db.KindFinding {
			return 0, fmt.Errorf("parent_id %d is a %q node and cannot anchor an intent: intents can only anchor on confirmed [fact/finding] nodes, not on intents/goals/hints; leave parent_ids empty for a top-level brand-new direction", parentID, node.Kind)
		}
	}
	priority := it.Priority
	if priority == 0 {
		priority = 5
	}
	anchors := pidList(it.AssetIDs)
	if t.as != nil && len(anchors) > 0 {
		hits, err := t.as.CheckAssetsIntercept(t.taskID, anchors)
		if err != nil {
			return 0, fmt.Errorf("asset interception check failed: %w", err)
		}
		if len(hits) > 0 {
			var b strings.Builder
			fmt.Fprintf(&b, "the assets bound to intent \"%s\" failed the test-scope check; stop testing the related assets:", it.Summary)
			for _, hit := range hits {
				fmt.Fprintf(&b, "\n - %s", hit.Describe())
			}
			return 0, fmt.Errorf("%s", b.String())
		}
	}
	payload := map[string]any{"summary": it.Summary}
	if len(anchors) > 0 {
		payload["asset_ids"] = anchors
	}
	id, err := t.ts.AddIntent(payload, priority, anchors, "planner")
	if err != nil {
		return 0, err
	}
	for _, parentID := range parents {
		_ = t.ts.Link(parentID, db.RelDerivedFrom, id)
	}
	if len(parents) == 0 {
		if origin, _ := t.ts.OriginFactID(); origin > 0 {
			_ = t.ts.Link(origin, db.RelDerivedFrom, id)
		}
	}
	return id, nil
}

func (t *ToolSet) addIntent() actool.CoreTool {
	return t.writeExpTool("add_intent", "Generate [exploration directions] into the frontier and link them into the exploration graph. An intent is an open exploration direction, not a fixed type — describe freely in one summary sentence what to explore/verify/exploit.\n"+
		"★Batch preferred: put multiple new directions filtered in one round into the intents array in a single submission (saves round trips vs. one call per item). Returns an ids array, same length and order as intents (failed items get id=0, details in errors). For a single intent, omit intents and pass the top-level summary.",
		obj(map[string]any{
			"intents":    map[string]any{"type": "array", "description": "[Prefer this] array of exploration directions to add, processed in order. Each element has the same fields as the top-level ones below (summary/asset_ids/parent_ids/priority). The returned ids match this array in length and order.", "items": map[string]any{"type": "object"}},
			"summary":    str("[single] one sentence describing this exploration direction: what to do + why. Just write the direction clearly; asset ids are not required."),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "the [target asset ids] this direction tests/attacks (**pass whenever possible**, 0/1/many; these are asset ids from list_assets, not exploration node ids): which assets (sites/endpoints/parameters/hosts etc.) this direction targets. Whenever the direction revolves around concrete assets, be sure to pass them — it is the structured marker of 'which targets this exploration hits', used for coverage dedup and linking the intent into the asset lineage. Leave empty only for pure global recon with truly no concrete target assets."},
			"parent_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "upstream anchor ids (optional, 0/1/many): which [confirmed fact/finding] nodes this direction is synthesized from. **Only existing fact/finding node ids may be passed — not intents/goals/hints** — an intent must anchor on confirmed knowledge, finding-driven rather than planned out of thin air. Pass several when multiple facts jointly produce one new intent; leave empty for a top-level brand-new recon direction (it is automatically attached to the task's origin fact)."},
			"priority":   intp("priority 0-10, default 5"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Intents []intentItem `json:"intents"`
				intentItem
			}
			_ = json.Unmarshal(in, &input)
			batch := len(input.Intents) > 0
			items := input.Intents
			if !batch {
				items = []intentItem{input.intentItem}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			createdAny := false
			for i, it := range items {
				id, err := t.addOneIntent(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				createdAny = true
			}
			// A human adding an intent to a finished task revives it.
			if createdAny && t.resumeTask != nil {
				t.resumeTask()
			}
			if !batch {
				if message, bad := errs["0"]; bad {
					return actool.Errorf(message), nil
				}
				return actool.Text(fmt.Sprintf("intent created: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) listGoals() actool.CoreTool {
	return t.readExpTool("list_goals", "List this task's goal nodes and their states (open/met), for judging whether they are met.",
		obj(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			goals, _ := t.ts.ListByKind(db.KindGoal, 100)
			return jsonResult(goals)
		})
}

func (t *ToolSet) proveGoal() actool.CoreTool {
	return t.writeExpTool("prove_goal", "Call when you judge that a finding/fact proves a goal met: links the evidence node to the goal node and marks the goal met.",
		obj(map[string]any{
			"goal_id":     idp("goal node id"),
			"evidence_id": idp("id of the finding/fact node that proves it"),
			"reason":      str("why this evidence satisfies the goal"),
		}, "goal_id", "evidence_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				GoalID     json.RawMessage `json:"goal_id"`
				EvidenceID json.RawMessage `json:"evidence_id"`
				Reason     string          `json:"reason"`
			}
			_ = json.Unmarshal(in, &input)
			goalID, evidenceID := pid(input.GoalID), pid(input.EvidenceID)
			if goalID == 0 || evidenceID == 0 {
				return actool.Errorf("goal_id and evidence_id are required"), nil
			}
			goal, err := t.ts.GetNode(goalID)
			if err != nil || goal == nil || goal.Kind != db.KindGoal {
				return actool.Errorf("goal_id must be a goal node of this task (related-task goals are read-only)"), nil
			}
			evidence, err := t.ts.GetNodeWithSources(evidenceID)
			if err != nil || evidence == nil || evidence.Kind != db.KindFact && evidence.Kind != db.KindFinding {
				return actool.Errorf("evidence_id must be a fact/finding node of this task or a directly related task"), nil
			}
			_ = t.ts.Link(evidenceID, db.RelProves, goalID)
			_ = t.ts.SetNodeState(goalID, "met")
			if goals, err := t.ts.ListByKind(db.KindGoal, 1000); err == nil && len(goals) > 0 {
				allMet := true
				for _, item := range goals {
					if item.State != "met" {
						allMet = false
						break
					}
				}
				if allMet {
					t.GoalMet = true
					t.Reason = fmt.Sprintf("all %d goals are met (last triggered by goal %d)", len(goals), goalID)
					return actool.Text(fmt.Sprintf("goal %d marked met; all goals of this task are met — the task is automatically judged complete", goalID)), nil
				}
			}
			return actool.Text(fmt.Sprintf("goal %d marked met", goalID)), nil
		})
}

func (t *ToolSet) goalMet() actool.CoreTool {
	return writeTool("goal_met", "[End the entire task immediately] — call only when you are sure [all of the task's goals are truly met and it is complete overall] (note: the task as a [whole]; having met just one goal / one flag / one finding [does not count] — in that case mark that goal with prove_goal). ⚠️ It is NOT for \"ending this planning round\": if there is no new intent to dispatch this round, or you're waiting on worker output, [just end the round — do NOT call this tool] (0 intents is a perfectly normal outcome). Prefer prove_goal to prove goals one by one; goal_met is only a means to skip per-goal proofs and complete the task globally.",
		obj(map[string]any{"reason": str("grounds for completion (must be evidence that the goals are truly met, not a round-ending reason like 'no new directions this round')")}, "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct{ Reason string }
			_ = json.Unmarshal(in, &input)
			t.GoalMet = true
			t.Reason = input.Reason
			return actool.Text("acknowledged: goal marked met"), nil
		})
}

func (t *ToolSet) addFinding() actool.CoreTool {
	return writeTool("report_finding", "Record a candidate finding with executed, verifiable evidence such as command output and logs. Independent retesting controls machine confirmation; this call does not confirm the finding. In a task context, pass the current intent_id. The returned finding_id is the standalone finding record ID; finding_node_id is the exploration node ID (the first line keeps that node number).", obj(map[string]any{
		"vulnclass": str("vulnerability class"), "name": str("vulnerability name"), "severity": str("critical|high|medium|low"), "summary": str("finding summary"),
		"intent_id": idp("the current task's intent id"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "affected asset ids"},
		"evidence":         str("evidence/PoC text"),
		"evidence_hint_id": idp("optional: the hint node ID in this task corresponding to this finding; automatically carries its structured traffic_refs; cannot reference an inherited hint or another finding's hint"),
		"traffic_refs": map[string]any{"type": "array", "description": "optional; for HTTP/HTTPS findings, first search and verify entry by entry that the requests/responses actually support the finding's conclusion, then fill in real IDs in reproduction order. For TCP and other non-HTTP findings, or when nothing was captured or no exact record is found, omit or pass [] — it does not block reporting; explain why in evidence and provide other verifiable evidence. Don't guess IDs, infer association by domain/time, or re-probe just to pad the packet count. Roles: baseline = normal control / proof = vulnerability proof / verification = supplementary verification / supporting = auxiliary evidence.",
			"items": obj(map[string]any{"traffic_id": str("a real traffic ID returned by traffic_search"), "role": map[string]any{"type": "string", "enum": []string{"baseline", "proof", "verification", "supporting"}}, "note": str("how this traffic supports the finding's conclusion")}, "traffic_id")},
	}, "vulnclass", "severity", "summary"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		var input struct {
			VulnClass, Name, Severity, Summary, Evidence string
			IntentID                                     json.RawMessage   `json:"intent_id"`
			AssetIDs                                     []json.RawMessage `json:"asset_ids"`
			TrafficRefs                                  []db.TrafficRef   `json:"traffic_refs"`
			EvidenceHintID                               json.RawMessage   `json:"evidence_hint_id"`
		}
		if err := json.Unmarshal(in, &input); err != nil {
			return actool.Errorf(err.Error()), nil
		}
		if t.ts == nil {
			return actool.Errorf("report_finding requires a task context; from a platform conversation, hand the finding to the corresponding task via add_task_hint with the existing traffic_refs in the hint, and let the task agent register it. Already-registered findings can be bound later via bind_finding_traffic."), nil
		}
		// While binding is off the fields are ignored rather than rejected: the
		// schema no longer advertises them, but models still send them.
		if !findingTrafficBindingEnabled() {
			input.TrafficRefs, input.EvidenceHintID = nil, nil
		}
		if len(input.EvidenceHintID) > 0 && pid(input.EvidenceHintID) <= 0 {
			return actool.Errorf("evidence_hint_id must be a valid hint node ID; omit it when there is no handover hint"), nil
		}
		refs, err := t.findingRefsFromHint(pid(input.EvidenceHintID), input.TrafficRefs)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		recordInput := db.RecordFindingInput{TaskID: t.taskID, ExplorationID: t.ts.ID(), IntentID: pid(input.IntentID), VulnClass: input.VulnClass, Name: input.Name, Severity: input.Severity, Summary: input.Summary, Evidence: input.Evidence, Worker: t.worker, AssetIDs: pidList(input.AssetIDs)}
		var recorded *db.RecordedFinding
		if t.findingRecorder != nil {
			recorded, err = t.findingRecorder.Record(ctx, recordInput, refs)
		} else if len(refs) > 0 {
			return actool.Errorf("traffic evidence store unavailable; the finding was NOT registered"), nil
		} else {
			recorded, err = t.ts.RecordFinding(ctx, recordInput)
		}
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		if t.notifyFinding != nil {
			intentID := recordInput.IntentID
			if intentID <= 0 {
				intentID = t.ownerNode
			}
			t.notifyFinding(intentID, input.Summary)
		} else if t.notify != nil {
			t.notify()
		}
		t.writes.Findings++
		for i := range recorded.Traffic.Bindings {
			recorded.Traffic.Bindings[i].Snapshot.ReqHead = ""
			recorded.Traffic.Bindings[i].Snapshot.RespHead = ""
		}
		result := struct {
			*db.RecordedFinding
			EvidenceStatus string `json:"evidence_status"`
			EvidenceNote   string `json:"evidence_note,omitempty"`
		}{RecordedFinding: recorded, EvidenceStatus: "bound"}
		if len(recorded.Traffic.Bindings) == 0 {
			result.EvidenceStatus = "not_bound"
			result.EvidenceNote = "Finding saved without bound traffic. TCP/no-packet cases can proceed normally; if you already have verified HTTP traffic, bind it via the available bind_finding_traffic or the findings page before finishing the evidence handover. Do not create the finding again."
			if !findingTrafficBindingEnabled() {
				result.EvidenceNote = "Finding saved. Automatic agent traffic binding is off; you can link traffic manually on the page."
			}
		}
		raw, _ := json.Marshal(result)
		return actool.Text(fmt.Sprintf("finding recorded: %d\n%s", recorded.NodeID, raw)), nil
	})
}

// factItem is one conclusion of a record_fact call.
type factItem struct {
	Summary    string            `json:"summary"`
	Detail     string            `json:"detail"`
	Evidence   string            `json:"evidence"`
	Confidence string            `json:"confidence"`
	IntentID   json.RawMessage   `json:"intent_id"`
	AssetIDs   []json.RawMessage `json:"asset_ids"`
}

// recordOneFact writes one fact and links it to its producing intent.
func (t *ToolSet) recordOneFact(it factItem, defaultIntent int64) (int64, error) {
	if strings.TrimSpace(it.Summary) == "" {
		return 0, fmt.Errorf("summary must not be empty")
	}
	payload := map[string]any{"summary": it.Summary}
	if it.Detail != "" {
		payload["detail"] = it.Detail
	}
	if evidence := strings.TrimSpace(it.Evidence); evidence != "" {
		payload["evidence"] = evidence
	}
	if confidence := strings.TrimSpace(it.Confidence); confidence != "" {
		payload["confidence"] = confidence
	}
	intentID := pid(it.IntentID)
	if intentID <= 0 {
		intentID = defaultIntent
	}
	if intentID > 0 {
		node, err := t.ts.GetNode(intentID)
		if err != nil || node == nil || node.Kind != db.KindIntent {
			return 0, fmt.Errorf("intent_id must be an intent of this task (related-task intents are read-only)")
		}
	}
	id, err := t.ts.AddNode(db.KindFact, payload, 5, "confirmed", t.worker, pidList(it.AssetIDs))
	if err != nil {
		return 0, err
	}
	if intentID > 0 {
		_ = t.ts.Link(intentID, db.RelYields, id)
	}
	t.writes.Facts++
	return id, nil
}

func (t *ToolSet) recordFact() actool.CoreTool {
	return t.writeExpTool("record_fact", "Write an exploration [fact/conclusion] into the exploration graph, linked to the intent that produced it (intent_id). Used to record exploration results — both [positive conclusions] like fingerprinting/enumeration, and [negative conclusions] like 'port closed'/'parameter not injectable'/'no login entry found'.\n"+
		"⚠️Multiple observations from one exploration must be [consolidated into ONE fact], not split into many; whenever they can be merged into one fact, use one: summary = a one-sentence summary of this conclusion, detail = the related details (may contain multiple concrete items). Example: a fingerprinting intent → one fact {summary:'identified the tech stack and response characteristics of site X', detail:'nginx 1.25 / Vue3 / 200 / title=.. / body_len=..'}, rather than one fact each for status code, fingerprint, and title. One intent usually produces exactly one fact; splitting too finely bloats the graph endlessly.\n"+
		"★The facts array writes several [mutually distinct] conclusions at once (each may omit intent_id, defaulting to the top-level intent_id). Returns an ids array, same length and order as facts.\n"+
		"⚠️Write only conclusions you [actually saw] in tool output — don't extrapolate. evidence and confidence keep inaccurate conclusions from polluting the graph:\n"+
		"  · evidence = [one line] of key evidence supporting this conclusion (the command + the one or two most proving output lines), **keep it brief** — details belong in detail; don't paste large output blocks here.\n"+
		"  · confidence = observed (seen directly in output) | inferred (inferred from phenomena).\n"+
		"  · **Negative conclusions** (not injectable / port closed / no entry found, etc.) state only \"observation + tentative reading\" — state what you actually saw; whether to abandon the direction is for the planner to decide globally; always provide evidence, mark inferred when the means weren't exhausted or the evidence is weak (including probed only once, looks-like), and mark observed only when truly exhausted and directly seen.",
		obj(map[string]any{
			"facts":      map[string]any{"type": "array", "description": "[use when there are several distinct conclusions] array of facts; element fields same as the top-level fields below (summary/detail/evidence/confidence/intent_id/asset_ids); omitting intent_id falls back to the top-level intent_id. The returned ids match this array in length and order.", "items": map[string]any{"type": "object"}},
			"summary":    str("a [one-sentence summary] of this exploration's conclusion (a condensation of detail)"),
			"intent_id":  idp("the id of the intent that produced this fact (the intent you claimed; the default for each item in batch mode)"),
			"detail":     str("details related to this fact: write all of this exploration's observations here"),
			"evidence":   str("[one line] of key evidence: the command + the one or two most proving output lines. Keep it brief; don't paste large output blocks (details go in detail)."),
			"confidence": str("observed (seen directly in output) | inferred (inferred from phenomena). Always label negative conclusions honestly."),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "related asset ids (optional, 0/1/many): which assets this fact involves"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Facts []factItem `json:"facts"`
				factItem
			}
			_ = json.Unmarshal(in, &input)
			batch := len(input.Facts) > 0
			items := input.Facts
			if !batch {
				items = []factItem{input.factItem}
			}
			defaultIntent := pid(input.factItem.IntentID)
			ids := make([]int64, len(items))
			errs := map[string]string{}
			for i, it := range items {
				id, err := t.recordOneFact(it, defaultIntent)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
			}
			if !batch {
				if message, bad := errs["0"]; bad {
					return actool.Errorf(message), nil
				}
				return actool.Text(fmt.Sprintf("fact recorded: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

type hintItem struct {
	Text        string            `json:"text"`
	AssetIDs    []json.RawMessage `json:"asset_ids"`
	TrafficRefs []db.TrafficRef   `json:"traffic_refs"`
}

func (t *ToolSet) addOneHint(it hintItem) (int64, error) {
	if len(it.TrafficRefs) > 0 && !findingTrafficBindingEnabled() {
		return 0, fmt.Errorf("automatic agent traffic binding is off; the hint carrying traffic_refs was not saved — enable it in system settings, or hand over text only")
	}
	if strings.TrimSpace(it.Text) == "" {
		return 0, fmt.Errorf("text must not be empty")
	}
	var anchors []int64
	for _, raw := range it.AssetIDs {
		if id := pid(raw); id > 0 {
			anchors = append(anchors, id)
		}
	}
	refs, err := db.NormalizeTrafficRefs(it.TrafficRefs)
	if err != nil {
		return 0, err
	}
	payload := map[string]any{"text": it.Text}
	if len(refs) > 0 {
		payload["traffic_refs"] = refs
	}
	return t.ts.AddNode(db.KindHint, payload, 0, "active", "human", anchors)
}

type goalItem struct {
	Text      string `json:"text"`
	VulnClass string `json:"vulnclass"`
}

func (t *ToolSet) addOneGoal(it goalItem) (int64, error) {
	text := strings.TrimSpace(it.Text)
	if text == "" {
		return 0, fmt.Errorf("text must not be empty")
	}
	payload := map[string]any{"text": text}
	if vulnClass := strings.TrimSpace(it.VulnClass); vulnClass != "" {
		payload["vulnclass"] = vulnClass
	}
	origin := t.worker
	if origin == "" {
		origin = "system"
	}
	id, err := t.ts.AddNode(db.KindGoal, payload, 0, "open", origin, nil)
	if err != nil {
		return 0, err
	}
	if originFact, _ := t.ts.OriginFactID(); originFact > 0 && id > 0 {
		_ = t.ts.Link(originFact, db.RelSpawns, id)
	}
	return id, nil
}

func (t *ToolSet) setGoals() actool.CoreTool {
	return writeTool("set_goals",
		"Add exploration goals (goals) to [this task]. A goal = a final deliverable/verifiable result, not an attack step or recon action.\n"+
			"★Batch preferred: put multiple goals in the goals array in a single submission; the returned ids match it in length and order (failed items get id=0, details in errors). For a single goal, omit goals and pass the top-level text.\n"+
			"vulnclass is optional: the corresponding vulnerability class (e.g. SQLi/IDOR); leave empty for business-logic goals. Whether a goal is met is judged and marked met by the system; this tool only adds.",
		obj(map[string]any{
			"goals":     map[string]any{"type": "array", "description": "[Prefer this] array of goals to add, processed in order. Each element: text (required, an independently verifiable final goal) + vulnclass (optional). The returned ids match this array in length and order.", "items": map[string]any{"type": "object"}},
			"text":      str("[single] one independently verifiable final goal"),
			"vulnclass": str("[single] the corresponding vulnerability class (if clear), e.g. SQLi/IDOR; may be empty for business-logic goals"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_goals is not enabled: ExplorationStore is not initialized"), nil
			}
			var input struct {
				Goals []goalItem `json:"goals"`
				goalItem
			}
			_ = json.Unmarshal(in, &input)
			batch := len(input.Goals) > 0
			items := input.Goals
			if !batch {
				items = []goalItem{input.goalItem}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			var addedTexts []string
			for i, it := range items {
				id, err := t.addOneGoal(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				addedTexts = append(addedTexts, strings.TrimSpace(it.Text))
			}
			if len(addedTexts) > 0 {
				if t.notifyGoal != nil {
					t.notifyGoal(addedTexts)
				} else if t.notify != nil {
					t.notify()
				}
				if t.resumeTask != nil {
					t.resumeTask()
				}
			}
			if !batch {
				if message, bad := errs["0"]; bad {
					return actool.Errorf(message), nil
				}
				return actool.Text(fmt.Sprintf("goal added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

type constraintItem struct {
	Text string `json:"text"`
	Type string `json:"type"`
}

func (t *ToolSet) addOneConstraint(it constraintItem) (int64, error) {
	text := strings.TrimSpace(it.Text)
	if text == "" {
		return 0, fmt.Errorf("text must not be empty")
	}
	kind := strings.TrimSpace(strings.ToLower(it.Type))
	if kind == "" {
		kind = "deny"
	}
	if kind != "allow" && kind != "deny" {
		return 0, fmt.Errorf("type must be allow or deny")
	}
	return t.ts.AddConstraint(kind, text, t.worker)
}

func (t *ToolSet) setConstraints() actool.CoreTool {
	return writeTool("set_constraints",
		"Add operation constraints to [this task] to bound exploration: type=allow (operations permitted) or deny (operations forbidden).\n"+
			"A constraint = a rule about 'which operations may/may not be performed' (e.g. 'test only the current port, don't scan others' / 'no write operations on the production database' / 'passive reconnaissance only') — not a goal, not an attack step.\n"+
			"★Batch preferred: put multiple constraints in the constraints array in a single submission; the returned ids match it in length and order (failed items get id=0, details in errors). For a single constraint, omit constraints and pass the top-level text/type.\n"+
			"Register only constraints [explicitly stated] in the task goal/description — don't invent any; when unsure about the type, use deny (more conservative).",
		obj(map[string]any{
			"constraints": map[string]any{"type": "array", "description": "[Prefer this] array of constraints to add, processed in order. Each element: text (required, one constraint) + type (allow|deny). The returned ids match this array in length and order.", "items": map[string]any{"type": "object"}},
			"text":        str("[single] the content of one operation constraint"),
			"type":        str("[single] allow or deny; defaults to deny when omitted"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_constraints is not enabled: ExplorationStore is not initialized"), nil
			}
			var input struct {
				Constraints []constraintItem `json:"constraints"`
				constraintItem
			}
			_ = json.Unmarshal(in, &input)
			batch := len(input.Constraints) > 0
			items := input.Constraints
			if !batch {
				items = []constraintItem{input.constraintItem}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			for i, it := range items {
				id, err := t.addOneConstraint(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
			}
			if !batch {
				if message, bad := errs["0"]; bad {
					return actool.Errorf(message), nil
				}
				return actool.Text(fmt.Sprintf("constraint added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) addHint() actool.CoreTool {
	return t.writeExpTool("add_hint", "Attach a strategic hint from the human/main agent to the exploration graph; the planner reads it the next time it generates intents.\n"+
		"★Batch preferred: put multiple hints in the hints array in a single submission (saves round trips vs. one call per item). Returns an ids array, same length and order as hints (failed items get id=0, details in errors). For a single hint, omit hints and pass the top-level text.",
		obj(map[string]any{
			"hints":        map[string]any{"type": "array", "description": "[Prefer this] array of hints to add, processed in order. Each element has the same fields as the top-level ones below (text/asset_ids/traffic_refs). The returned ids match this array in length and order.", "items": obj(map[string]any{"text": str("hint content"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}, "traffic_refs": HintTrafficSchema()})},
			"text":         str("[single] hint content, e.g. 'focus on post-auth endpoints'"),
			"traffic_refs": HintTrafficSchema(),
			"asset_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "asset ids to anchor (optional, 0/1/many)"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Hints []hintItem `json:"hints"`
				hintItem
			}
			_ = json.Unmarshal(in, &input)
			batch := len(input.Hints) > 0
			items := input.Hints
			if !batch {
				items = []hintItem{input.hintItem}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			var addedTexts []string
			for i, it := range items {
				id, err := t.addOneHint(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				addedTexts = append(addedTexts, strings.TrimSpace(it.Text))
			}
			if len(addedTexts) > 0 {
				if t.notifyHint != nil {
					t.notifyHint(addedTexts)
				} else if t.notify != nil {
					t.notify()
				}
			}
			if !batch {
				if message, bad := errs["0"]; bad {
					return actool.Errorf(message), nil
				}
				return actool.Text(fmt.Sprintf("hint added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) killWorkTool() actool.CoreTool {
	return t.writeExpTool("kill_work", "Terminate a running intent (work). Used to stop off-track/meaningless exploration; the terminated intent is marked stopped and won't be re-claimed automatically. Check what it's doing with get_worker_output before deciding.",
		obj(map[string]any{"intent_id": idp("the id of the intent to terminate (= the work handle)")}, "intent_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.killWork == nil {
				return actool.Errorf("kill_work is currently unavailable"), nil
			}
			var input struct {
				IntentID json.RawMessage `json:"intent_id"`
			}
			_ = json.Unmarshal(in, &input)
			id := pid(input.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id is required"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindIntent {
				return actool.Errorf("intent_id must be an intent of this task (related-task intents are read-only)"), nil
			}
			if err := t.killWork(id); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("termination signal sent to the work of intent %d", id)), nil
		})
}

func (t *ToolSet) steerWorkTool() actool.CoreTool {
	return t.writeExpTool("steer_work", "Inject a course-correction instruction into a running intent (work) in real time, without interrupting it or losing progress: the worker receives your instruction before its next action and adjusts accordingly. For [in-intent] corrections like 'stop doing X, focus on Y'; if the whole direction is wrong, use kill_work and dispatch a new intent instead. Check what it's doing with get_worker_output first.",
		obj(map[string]any{
			"intent_id": idp("the id of the intent to steer (= the work handle)"),
			"message":   str("the course-correction instruction for the worker — state clearly what to stop and what to turn to"),
		}, "intent_id", "message"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.steerWork == nil {
				return actool.Errorf("steer_work is currently unavailable"), nil
			}
			var input struct {
				IntentID json.RawMessage `json:"intent_id"`
				Message  string          `json:"message"`
			}
			_ = json.Unmarshal(in, &input)
			id := pid(input.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id is required"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindIntent {
				return actool.Errorf("intent_id must be an intent of this task (related-task intents are read-only)"), nil
			}
			if strings.TrimSpace(input.Message) == "" {
				return actool.Errorf("message is required"), nil
			}
			if err := t.steerWork(id, input.Message); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("course-correction instruction injected into the work of intent %d (takes effect at its next step)", id)), nil
		})
}

func (t *ToolSet) getWorkerOutput() actool.CoreTool {
	return t.readExpTool("get_worker_output", "Fetch the final output conclusion of an intent (work) in this task or a directly related task. Related-task results carry source_task_id/inherited=true and are read-only. A normally finished work returns its summary; a terminated (stopped)/failed work returns its last output as of abort.",
		obj(map[string]any{"intent_id": idp("intent id (= the work handle)")}, "intent_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				IntentID json.RawMessage `json:"intent_id"`
			}
			_ = json.Unmarshal(in, &input)
			id := pid(input.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id is required"), nil
			}
			intent, err := t.ts.GetNodeWithSources(id)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if intent == nil || intent.Kind != db.KindIntent {
				return actool.Errorf("intent_id does not belong to this task or its directly related tasks"), nil
			}
			activities, _, err := t.ts.ActivityListWithSources(id, 0, 1000)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			var chosen, fallback *db.Activity
			for i := range activities {
				switch activities[i].Kind {
				case "result":
					chosen = &activities[i]
					fallback = &activities[i]
				case "text":
					fallback = &activities[i]
				}
			}
			pick := chosen
			if pick == nil {
				pick = fallback
			}
			if pick == nil {
				if intent.Inherited {
					return jsonResult(inheritedMap(map[string]any{"intent_id": id, "final_text": "(this work has no output yet)"}, intent.SourceTaskID))
				}
				return actool.Text("(this work has no output yet)"), nil
			}
			detail, _ := t.ts.ActivityDetailWithSources(pick.ID)
			if detail == "" {
				detail = pick.Summary
			}
			result := map[string]any{"intent_id": id, "final_text": detail, "summary": pick.Summary, "is_error": pick.IsError}
			if intent.Inherited {
				inheritedMap(result, intent.SourceTaskID)
			}
			return jsonResult(result)
		})
}

// traceSteps renders summary-only activity rows, tighter than the stored 200.
func traceSteps(activities []db.Activity) []map[string]any {
	steps := make([]map[string]any, 0, len(activities))
	for i := range activities {
		step := map[string]any{
			"step_id": activities[i].ID, "kind": activities[i].Kind, "tool": activities[i].Tool,
			"is_error": activities[i].IsError, "summary": firstLine(activities[i].Summary, 100),
		}
		if activities[i].Inherited {
			inheritedMap(step, activities[i].SourceTaskID)
		}
		steps = append(steps, step)
	}
	return steps
}

func (t *ToolSet) getWorkerTrace() actool.CoreTool {
	return t.readExpTool("get_worker_trace",
		"View an intent (work)'s [execution process] (unlike get_worker_output, which gives only the final conclusion). Three usages:\n"+
			"① intent_id only → returns a summary stream of the work's steps (summary≤100 chars, with step_id; just an action outline, no full output);\n"+
			"② intent_id + q → returns only the summaries of steps matching the keyword (searches both summaries and full output; still gives only summary — use ③ for content);\n"+
			"③ intent_id + step_ids → returns the full content (detail) of those steps; at most 5 per call — extras are dropped after the first 5 and reported in notice/omitted_step_ids.\n"+
			"Typical flow: locate suspicious steps' step_ids with ①/②, then fetch their full output with ③. Thinking steps are excluded. Historical traces of directly related tasks are supported; their results carry source_task_id/inherited=true and are read-only.",
		obj(map[string]any{
			"intent_id": idp("intent id (= the work handle)"),
			"q":         str("keyword: return only steps whose summary/full output matches it (optional; mutually exclusive with step_ids)"),
			"step_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "step_ids to fetch full content for (from ①/② returns; at most 5 per call — extras beyond the first 5 are listed in omitted_step_ids)"},
			"limit":     intp("return cap for the summary stream/search (optional)"),
		}, "intent_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				IntentID json.RawMessage   `json:"intent_id"`
				Q        string            `json:"q"`
				StepIDs  []json.RawMessage `json:"step_ids"`
				Limit    int               `json:"limit"`
			}
			_ = json.Unmarshal(in, &input)
			id := pid(input.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id is required"), nil
			}
			intent, err := t.ts.GetNodeWithSources(id)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if intent == nil || intent.Kind != db.KindIntent {
				return actool.Errorf("intent_id does not belong to this task or its directly related tasks"), nil
			}
			if len(input.StepIDs) > 0 {
				const maxStepIDs = 5
				var ids []int64
				seen := map[int64]bool{}
				for _, raw := range input.StepIDs {
					if id := pid(raw); id > 0 && !seen[id] {
						seen[id] = true
						ids = append(ids, id)
					}
				}
				var omitted []int64
				if len(ids) > maxStepIDs {
					omitted = append(omitted, ids[maxStepIDs:]...)
					ids = ids[:maxStepIDs]
				}
				activities, err := t.ts.ActivityByIDsWithSources(ids)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				steps := make([]map[string]any, 0, len(activities))
				for i := range activities {
					if activities[i].NodeID == nil || *activities[i].NodeID != id ||
						activities[i].Inherited != intent.Inherited ||
						activities[i].Inherited && activities[i].SourceTaskID != intent.SourceTaskID {
						continue
					}
					step := map[string]any{
						"step_id": activities[i].ID, "kind": activities[i].Kind, "tool": activities[i].Tool,
						"is_error": activities[i].IsError, "detail": activities[i].Detail,
					}
					if activities[i].Inherited {
						inheritedMap(step, activities[i].SourceTaskID)
					}
					steps = append(steps, step)
				}
				result := map[string]any{"intent_id": id, "steps": steps, "returned_step_ids": ids}
				if len(omitted) > 0 {
					result["omitted_step_ids"] = omitted
					result["notice"] = fmt.Sprintf(
						"At most %d steps' full content per call; this call returned the first %d (%v); the %d not fetched are %v."+
							"If these are enough to locate the issue, no need to fetch the rest; if you really need to continue, call again with those step_ids.",
						maxStepIDs, len(ids), ids, len(omitted), omitted)
				}
				if intent.Inherited {
					inheritedMap(result, intent.SourceTaskID)
				}
				return jsonResult(result)
			}
			var activities []db.Activity
			if strings.TrimSpace(input.Q) != "" {
				activities, err = t.ts.ActivityTraceSearchWithSources(id, input.Q, input.Limit)
			} else {
				activities, err = t.ts.ActivityTraceWithSources(id, input.Limit)
			}
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			result := map[string]any{"intent_id": id, "steps": traceSteps(activities)}
			if intent.Inherited {
				inheritedMap(result, intent.SourceTaskID)
			}
			return jsonResult(result)
		})
}

func (t *ToolSet) searchAllWorkerTraces() actool.CoreTool {
	return t.readExpTool("search_all_worker_traces",
		"[Usually not recommended — the system already provides most of the information] Keyword-search (q) across [the execution processes of this task's other works] — to recover something a worker saw but never wrote into a fact (a path/token/error etc.)."+
			"Your own intent's steps are automatically excluded (those are already in your context)."+
			"Returns only the matching steps' summaries (summary≤100 chars), each with its intent_id; then fetch full content via get_worker_trace(intent_id, step_ids=[...]).",
		obj(map[string]any{
			"q":     str("keyword (searched in all work steps' summaries + full output)"),
			"limit": intp("return cap, default 100 (optional)"),
		}, "q"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Q     string `json:"q"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &input)
			if strings.TrimSpace(input.Q) == "" {
				return actool.Errorf("q is required"), nil
			}
			activities, err := t.ts.ActivityTraceSearchAllWithSources(t.ownerNode, input.Q, input.Limit)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			hits := make([]map[string]any, 0, len(activities))
			for i := range activities {
				var intentID int64
				if activities[i].NodeID != nil {
					intentID = *activities[i].NodeID
				}
				hit := map[string]any{
					"intent_id": intentID, "step_id": activities[i].ID, "worker": activities[i].Worker,
					"kind": activities[i].Kind, "tool": activities[i].Tool, "is_error": activities[i].IsError,
					"summary": firstLine(activities[i].Summary, 100),
				}
				if activities[i].Inherited {
					inheritedMap(hit, activities[i].SourceTaskID)
				}
				hits = append(hits, hit)
			}
			return jsonResult(map[string]any{"query": input.Q, "hits": hits})
		})
}

func (t *ToolSet) listWorkerTraces() actool.CoreTool {
	return t.readExpTool("list_worker_traces",
		"[Usually not recommended — the system already provides most of the information] List the index of [works (intents) that have run] in this task: intent_id + one-line direction (summary) + state."+
			"You (worker) can't see the exploration graph; use it to discover which works are worth reviewing — then view their steps with get_worker_trace(intent_id) and fetch details with get_worker_trace(intent_id, step_ids=[...])."+
			"Only executed ones are listed (running/done/exhausted/blocked/stopped), not the not-yet-run open ones. Note: your task boundary is still the intent you claimed; looking at other works is only for reusing observations/avoiding duplicate work.",
		obj(map[string]any{
			"q":     str("filter by summary keyword (optional)"),
			"limit": intp("return cap, default 50 (optional)"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Q     string `json:"q"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &input)
			limit := input.Limit
			if limit <= 0 {
				limit = 50
			}
			all, err := t.ts.ListByKindWithSources(db.KindIntent, 500)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			q := strings.ToLower(strings.TrimSpace(input.Q))
			out := make([]map[string]any, 0, limit)
			for _, node := range all {
				if node.Inherited && node.State == "running" {
					continue
				}
				switch node.State {
				case "running", "done", "exhausted", "blocked", "stopped":
				default:
					continue
				}
				var payload map[string]any
				_ = json.Unmarshal(node.Payload, &payload)
				summary, _ := payload["summary"].(string)
				if q != "" && !strings.Contains(strings.ToLower(summary), q) {
					continue
				}
				entry := map[string]any{"intent_id": node.ID, "summary": summary, "state": node.State}
				if node.Inherited {
					inheritedMap(entry, node.SourceTaskID)
				}
				out = append(out, entry)
				if len(out) >= limit {
					break
				}
			}
			return jsonResult(map[string]any{"works": out})
		})
}

// PlannerTools is the read, intent-generation and goal-judgement set.
func (t *ToolSet) PlannerTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.graphOverview(), t.listFindings(), t.listFacts(), t.nodeDetail(),
		t.expandDigest(),
		t.getWorkerOutput(), t.getWorkerTrace(), t.searchAllWorkerTraces(), t.listGoals(), t.addIntent(), t.proveGoal(), t.goalMet(),
		t.killWorkTool(), t.steerWorkTool(),
		t.addFinding(),
		t.listCompanies(),
		t.listAssets(),
		t.addCompanyScope(),
		t.addTaskScope(),
		t.listUntestedAssets(),
		t.spawnAgent(), t.sendAgentMessage(), t.readAgentMessages(), t.ackAgentMessages(), t.awaitAgent(), t.awaitAgents(),
	}
}

