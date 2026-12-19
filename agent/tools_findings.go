// SPDX-License-Identifier: AGPL-3.0-or-later
// Finding, fact, hint, goal, constraint and node-detail tool constructors.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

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
