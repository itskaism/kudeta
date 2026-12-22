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

// stagnationMinRepeats is the number of similar directions that makes the
// planner look stuck.
const stagnationMinRepeats = 3

var stagnationStopWords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "on": true, "in": true,
	"to": true, "for": true, "and": true, "or": true, "with": true, "from": true,
	"by": true, "at": true, "is": true, "are": true, "this": true, "that": true,
	"into": true, "via": true, "against": true,
}

func stagnationTokens(summary string) map[string]bool {
	norm := normalizeDirection(summary)
	tokens := map[string]bool{}
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tok) < 2 || stagnationStopWords[tok] {
			return
		}
		tokens[tok] = true
	}
	for _, r := range norm {
		if (r >= 'a' && r <= 'z') || r == '#' || r == '_' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func tokenJaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func payloadAssetIDSet(payload map[string]any) map[int64]bool {
	var raw any
	if v, ok := payload["asset_ids"]; ok && v != nil {
		raw = v
	} else if v, ok := payload["target_ids"]; ok && v != nil {
		raw = v
	} else if v, ok := payload["target_id"]; ok && v != nil {
		raw = []any{v}
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := map[int64]bool{}
	for _, el := range arr {
		switch v := el.(type) {
		case float64:
			if id := int64(v); id > 0 {
				out[id] = true
			}
		case int64:
			if v > 0 {
				out[v] = true
			}
		case string:
			if id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && id > 0 {
				out[id] = true
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func assetSetsOverlap(a, b map[int64]bool) bool {
	for id := range a {
		if b[id] {
			return true
		}
	}
	return false
}

// detectStagnation reports up to three directions repeated at least
// stagnationMinRepeats times among finished intents without any finding newer
// than the first attempt. It clusters by exact normalized direction or token
// Jaccard similarity combined with asset_ids overlap.
func detectStagnation(done, findings []*db.Node) []map[string]any {
	type cluster struct {
		firstID     int64
		repeats     int
		summary     string
		fingerprint string
		tokens      map[string]bool
		assets      map[int64]bool
	}
	var clusters []*cluster
	for _, node := range done {
		var payload map[string]any
		_ = json.Unmarshal(node.Payload, &payload)
		summary, _ := payload["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			continue
		}
		fp := normalizeDirection(summary)
		if fp == "" {
			continue
		}
		toks := stagnationTokens(summary)
		assets := payloadAssetIDSet(payload)

		var matched *cluster
		for _, c := range clusters {
			bothHaveAssets := len(c.assets) > 0 && len(assets) > 0
			if bothHaveAssets && !assetSetsOverlap(c.assets, assets) {
				// Distinct concrete targets are not the same stagnating direction.
				continue
			}
			if c.fingerprint == fp {
				matched = c
				break
			}
			if len(c.tokens) >= 3 && len(toks) >= 3 {
				sim := tokenJaccard(c.tokens, toks)
				if (bothHaveAssets && sim >= 0.6) || (!bothHaveAssets && sim >= 0.7) {
					matched = c
					break
				}
			}
		}
		if matched == nil {
			matched = &cluster{
				firstID:     node.ID,
				summary:     summary,
				fingerprint: fp,
				tokens:      toks,
				assets:      map[int64]bool{},
			}
			clusters = append(clusters, matched)
		}
		for id := range assets {
			matched.assets[id] = true
		}
		if node.ID < matched.firstID {
			matched.firstID = node.ID
			matched.summary = summary
		}
		matched.repeats++
	}
	var out []map[string]any
	for _, c := range clusters {
		if c.repeats < stagnationMinRepeats {
			continue
		}
		yielded := false
		for _, finding := range findings {
			if finding.ID > c.firstID {
				yielded = true
				break
			}
		}
		if yielded {
			continue
		}
		out = append(out, map[string]any{"direction": c.summary, "repeats": c.repeats, "since": c.firstID})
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

// graphOverview is the situational read for task exploration state.
func (t *ToolSet) graphOverview() actool.CoreTool {
	return t.readExpTool("graph_overview",
		"(Exploration graph) distilled situational summary: task description/goal, goals and states, hints (strategic hints from the operator/main agent), open/running/recent_done intents, facts, findings, coverage, and task credentials.",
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
			"instruction": "these directions were dispatched repeatedly with zero findings produced since their first attempt; do NOT re-dispatch the same approach again, open a materially different direction, or judge the goal on the existing evidence instead of grinding",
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
	seenRecent := make(map[int64]bool, recentFactsCap)
	for _, node := range factNodes {
		if len(recentFacts) >= recentFactsCap {
			break
		}
		if hidden(node.ID) {
			continue
		}
		seenRecent[node.ID] = true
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

	// Preserve key task decisions and incomplete automatic checkpoints even
	// after newer facts push them past the recent_facts window.
	const keyDecisionsCap = 15
	keyDecisions := make([]map[string]any, 0, keyDecisionsCap)
	for _, node := range factNodes {
		if len(keyDecisions) >= keyDecisionsCap {
			break
		}
		if seenRecent[node.ID] || node.State == "dismissed" {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(node.Payload, &payload) != nil {
			continue
		}
		_, hasDecision := payload["decision"]
		_, hasDecisions := payload["decisions"]
		incomplete, _ := payload["incomplete"].(bool)
		if !hasDecision && !hasDecisions && !incomplete && node.Origin != AutoCheckpointOrigin {
			continue
		}
		entry := compactNode(node)
		if from := factFrom[node.ID]; from > 0 {
			entry["from_intent"] = from
		}
		keyDecisions = append(keyDecisions, entry)
	}
	if len(keyDecisions) > 0 {
		out["key_decisions"] = keyDecisions
	}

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
				coverage["note"] = "coverage = asset test coverage (including endpoints and related assets), a rough estimate for reference only: includes the current task's and directly related tasks' asset-coverage scopes and fact anchors; related scopes are read-only. Container-type assets/mass enumeration skew it low, so do not take it as fully tested; use add_task_scope to extend this task's asset-coverage tracking scope (this does NOT change the operator-pinned authorized execution scope), and list_untested_assets to see untested assets."
				if cov.Denominator == 0 {
					coverage["pct"] = nil
					coverage["status"] = "scope not anchored"
				} else {
					coverage["pct"] = cov.Pct
				}
			}
		}
		if scopeRows, err := t.as.ListTaskScopeWithSources(t.taskID); err == nil && len(scopeRows) > 0 {
			coverage["scope"] = t.expandTaskScopeOverview(scopeRows)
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

// expandTaskScopeOverview renders task_scope rows for graphOverviewData,
// expanding company rows into their company_scope rules and company_keywords.
func (t *ToolSet) expandTaskScopeOverview(rows []db.TaskScope) []map[string]any {
	cs := t.cs
	if cs == nil && t.as != nil {
		cs = t.as.Companies()
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		entry := map[string]any{
			"scope_row_id": row.ID,
			"kind":         row.Kind,
			"source":       row.Source,
		}
		if row.Reason != "" {
			entry["reason"] = row.Reason
		}
		if row.TaskID > 0 && row.TaskID != t.taskID {
			entry["inherited"] = true
			entry["source_task_id"] = row.TaskID
		}
		switch {
		case row.Domain != "":
			entry["value"] = row.Domain
		case row.Net != "":
			entry["value"] = row.Net
		case row.Value != "":
			entry["value"] = row.Value
		case row.CompanyID != nil && *row.CompanyID > 0:
			entry["company_id"] = *row.CompanyID
			if row.CompanyName != "" {
				entry["company_name"] = row.CompanyName
			}
			if cs != nil {
				if rules, err := cs.GetScope(*row.CompanyID); err == nil && len(rules) > 0 {
					companyScope := make([]map[string]any, 0, len(rules))
					var keywords []string
					for _, rule := range rules {
						val := strings.TrimSpace(rule.Raw)
						if val == "" {
							switch {
							case rule.Domain != "":
								val = rule.Domain
							case rule.Net != "":
								val = rule.Net
							default:
								val = rule.Value
							}
						}
						ruleEntry := map[string]any{
							"kind":  rule.Kind,
							"value": val,
						}
						if rule.Reason != "" {
							ruleEntry["reason"] = rule.Reason
						}
						companyScope = append(companyScope, ruleEntry)
						if rule.Kind == "keyword" && val != "" {
							keywords = append(keywords, val)
						}
					}
					entry["company_scope"] = companyScope
					if len(keywords) > 0 {
						entry["company_keywords"] = keywords
					}
				}
			}
		}
		out = append(out, entry)
	}
	return out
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
		existing, err := t.as.GetByIDs(anchors)
		if err != nil {
			return 0, fmt.Errorf("validate asset_ids failed: %w", err)
		}
		found := make(map[int64]bool, len(existing))
		for _, a := range existing {
			found[a.ID] = true
		}
		var missing []int64
		for _, aid := range anchors {
			if !found[aid] {
				missing = append(missing, aid)
			}
		}
		if len(missing) > 0 {
			return 0, fmt.Errorf("invalid asset_ids %v: not found in assets table (use asset ids from list_assets, never scope_row_id or exploration node ids)", missing)
		}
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
	return t.writeExpTool("add_intent", "Submit new exploration intents into the frontier. Prefer one batch call via intents (max 4 items); returns matching ids array and errors map. For a single intent, pass top-level summary.",
		obj(map[string]any{
			"intents":    map[string]any{"type": "array", "description": "Batch array of intents (each: summary, asset_ids, parent_ids, priority).", "items": map[string]any{"type": "object"}},
			"summary":    str("[single] one sentence describing the target, action, and why"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Target asset ids from list_assets (never scope_row_id or exploration node ids). Pass whenever targeting concrete assets."},
			"parent_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Optional upstream fact/finding node ids only (never intents/goals/hints). Omit for top-level recon."},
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
				res, err := jsonResult(out)
				if err == nil {
					res.IsError = true
				}
				return res, err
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
			"message":   str("the course-correction instruction for the worker: state clearly what to stop and what to turn to"),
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

// PlannerTools is the read, intent-generation and goal-judgement set.
// graph_overview and list_goals are omitted because the planner receives the
// fresh overview (including all goals and states) directly in each round input.
func (t *ToolSet) PlannerTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.listFindings(), t.listFacts(), t.nodeDetail(),
		t.expandDigest(),
		t.getWorkerOutput(), t.getWorkerTrace(), t.searchAllWorkerTraces(), t.addIntent(), t.proveGoal(), t.goalMet(),
		t.killWorkTool(), t.steerWorkTool(),
		t.addFinding(),
		t.listCompanies(),
		t.listAssets(),
		t.addCompanyScope(),
		t.addTaskScope(),
		t.listUntestedAssets(),
		t.dnsLookup(),
		t.listAgents(), t.spawnAgent(), t.sendAgentMessage(), t.readAgentMessages(), t.ackAgentMessages(), t.awaitAgent(), t.awaitAgents(),
	}
}

