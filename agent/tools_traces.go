// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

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
