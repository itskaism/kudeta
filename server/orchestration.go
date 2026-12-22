// SPDX-License-Identifier: AGPL-3.0-or-later
// Cross-task orchestration host tools, their seeding/migrations, and the
// built-in reporter agent.

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/traffic"
)

// jsonResult serializes a value into a JSON text result.
func jsonResult(v any) (actool.Result, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return actool.Text(string(b)), nil
}

// These host tools operate across tasks: they need the Manager (any task's
// store), the Engine (pause) and the task-creation flow. Read tools delegate to
// the target task's own ToolSet so the in-task logic is reused; control tools
// call Manager/Engine. Like traffic tools they are seeded and bound per agent.

// hostTools is the runtime provider: manager host tools, orchestration tools,
// retest tools, platform tools and custom tools. The map lists deferred custom
// tool keys against the agents they are bound to; binding still filters.
//
//nolint:unused // installed as the host provider by wireAgentAugment
func (s *Server) hostTools(agentKey string) ([]actool.CoreTool, map[string][]string) {
	tools := append(s.m.HostTools(), s.orchestrationTools()...)
	tools = append(tools, s.findingRetestTools()...)
	if agentKey == db.FindingRetestAgentKey {
		tools = append(tools, s.toolRetestListTaskCredentials())
	}
	tools = append(tools, s.platformTools()...)
	tools = append(tools, agent.InspectImageToolWithOptions(agent.InspectImageOptions{
		ConfigProvider: s.resolveVisionLLMConfig,
		OnUsage:        s.recordVisionUsage,
	}))
	rows, err := cachedCustomTools(s.m.pg)
	if err != nil {
		log.Printf("[custom-tool] load failed: %v", err)
		return tools, nil
	}
	deferred := map[string][]string{}
	for _, row := range rows {
		if row.Kind != "shell" {
			tools = append(tools, s.buildCustomTool(row))
		}
		if row.Deferred && row.Enabled {
			deferred[row.Key] = row.Agents
		}
	}
	return tools, deferred
}

// resolveVisionLLMConfig resolves the active LLM config for the task or chat
// session carried on ctx (honoring agent bindings, task profile pins/active
// profile, and conversation profiles) before falling back to the global active
// profile.
func (s *Server) resolveVisionLLMConfig(ctx context.Context) (agent.Config, bool) {
	if s == nil || s.m == nil {
		return agent.Config{}, false
	}
	ri := agent.RunInfoFrom(ctx)
	if ri.AgentKey != "" && s.m.pg != nil {
		if eff := s.effectiveProfileForAgent(ri.AgentKey, nil); eff != nil {
			if cfg, ok := s.loadProfileConfig(*eff); ok {
				return cfg, true
			}
		}
	}
	if ri.TaskID > 0 {
		if t, ok := s.m.Task(strconv.FormatInt(ri.TaskID, 10)); ok && t != nil {
			if pin, pinned := llmProfilePinFrom(ctx); pinned && pin > 0 {
				if cfg, ok := s.loadProfileConfig(pin); ok {
					return cfg, true
				}
			}
			state := t.llmStateSnapshot()
			if state.ActiveID != nil && *state.ActiveID > 0 {
				if cfg, ok := s.loadProfileConfig(*state.ActiveID); ok {
					return cfg, true
				}
			}
			if state.ProfileID != nil && *state.ProfileID > 0 {
				if cfg, ok := s.loadProfileConfig(*state.ProfileID); ok {
					return cfg, true
				}
			}
			if len(state.ProfileIDs) > 0 && state.ProfileIDs[0] > 0 {
				if cfg, ok := s.loadProfileConfig(state.ProfileIDs[0]); ok {
					return cfg, true
				}
			}
		}
	}
	if strings.HasPrefix(ri.SessionID, "conv-") && s.m.pg != nil {
		if convID, err := strconv.ParseInt(strings.TrimPrefix(ri.SessionID, "conv-"), 10, 64); err == nil && convID > 0 {
			if conv, err := s.m.pg.GetConversation(convID); err == nil && conv != nil {
				if eff := s.effectiveProfileForAgent(conv.AgentKey, conv.LLMProfileID); eff != nil {
					if cfg, ok := s.loadProfileConfig(*eff); ok {
						return cfg, true
					}
				}
			}
		}
	}
	return s.loadLLMConfig()
}

// recordVisionUsage records inspect_image token usage into task activity when
// invoked inside a task (TaskID > 0), and best-effort into llm_usage.
func (s *Server) recordVisionUsage(ctx context.Context, res agent.VisionResult) {
	if s == nil || s.m == nil {
		return
	}
	ri := agent.RunInfoFrom(ctx)
	u := res.Usage
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadTokens == 0 && u.CacheWriteTokens == 0 {
		return
	}
	usageWorker := workerAttributionFrom(ctx)
	if usageWorker == "" {
		usageWorker = ri.AgentKey
	}
	if usageWorker == "" {
		usageWorker = "vision"
	}
	activityWorker := strings.TrimPrefix(usageWorker, "worker:")
	if ri.TaskID > 0 {
		taskIDStr := strconv.FormatInt(ri.TaskID, 10)
		if t, ok := s.m.Task(taskIDStr); ok && t != nil && t.Store != nil {
			var nodeID *int64
			if ri.IntentID > 0 {
				id := ri.IntentID
				nodeID = &id
			}
			act := db.Activity{
				NodeID:           nodeID,
				Worker:           activityWorker,
				Kind:             "usage",
				Tool:             "inspect_image",
				Summary:          fmt.Sprintf("vision (%s): %d in / %d out", res.Model, u.InputTokens, u.OutputTokens),
				InputTokens:      &u.InputTokens,
				OutputTokens:     &u.OutputTokens,
				CacheReadTokens:  &u.CacheReadTokens,
				CacheWriteTokens: &u.CacheWriteTokens,
			}
			if s.engine != nil {
				s.engine.emitActivity(t, act)
				s.engine.bumpLLMCallGen(t.ID)
			} else {
				_, _ = t.Store.AppendActivity(act)
			}
		}
		if s.m.pg != nil {
			_ = s.m.pg.InsertLLMUsage(&db.LLMUsage{
				TaskID:        taskIDStr,
				ExplorationID: ri.ExplorationID,
				Worker:        usageWorker,
				Model:         res.Model,
				InputTokens:   u.InputTokens,
				OutputTokens:  u.OutputTokens,
				CacheRead:     u.CacheReadTokens,
				CacheWrite:    u.CacheWriteTokens,
				Status:        "ok",
			})
		}
	}
}

// orchestrationTools is the cross-task set; nobody is bound by default.
func (s *Server) orchestrationTools() []actool.CoreTool {
	return []actool.CoreTool{
		s.toolListTasks(),
		s.toolListLLMProfiles(),
		s.toolSpawnTask(),
		s.toolPauseTask(),
		s.toolGetTaskGraph(),
		s.toolListTaskFindings(),
		s.toolAddHint(),
		s.toolGetWorkerTrace(),
		s.toolListWorkerTraces(),
		s.toolSearchWorkerTraces(),
		s.toolGetTaskNodeDetail(),
		s.toolUpdateFindingReport(),
		s.toolGetFindingTraffic(),
		s.toolBindFindingTraffic(),
	}
}

func strParam(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// parseProfileID accepts both JSON numbers and numeric strings; anything else
// (including absent) is 0.
func parseProfileID(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		v, _ := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		return v
	}
	return 0
}

func objSchema(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		req := make([]any, len(required))
		for i, r := range required {
			req[i] = r
		}
		m["required"] = req
	}
	return m
}

func roTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return run(ctx, in)
		},
	})
}

func wrTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return run(ctx, in)
		},
	})
}

// delegateToTask routes a cross-task read to the target task's own tool. It
// strips task_id from the payload and prepares the per-task callbacks so hints
// and generic writes wake the right planner.
func (s *Server) delegateToTask(ctx context.Context, in json.RawMessage, pick func(*agent.ToolSet) actool.CoreTool) (actool.Result, error) {
	var head struct {
		TaskID string `json:"task_id"`
	}
	_ = json.Unmarshal(in, &head)
	if strings.TrimSpace(head.TaskID) == "" {
		return actool.Errorf("task_id is required"), nil
	}
	t, ok := s.m.Task(head.TaskID)
	if !ok {
		return actool.Errorf("task not found: " + head.TaskID), nil
	}
	var body map[string]json.RawMessage
	_ = json.Unmarshal(in, &body)
	delete(body, "task_id")
	inner, _ := json.Marshal(body)
	ts := agent.NewToolSet(t.Store, "orchestrator")
	if s.m.Assets() != nil {
		ts.SetAssetStore(s.m.Assets(), s.m.Assets().Companies())
	}
	ts.SetNotify(t.Notify)
	ts.SetNotifyHint(t.NotifyHint)
	return pick(ts).Call(ctx, inner, nil)
}

func (s *Server) toolListTasks() actool.CoreTool {
	return roTool("list_tasks",
		"List all tasks (id/description/goal/status/run duration/parent task/LLM profile). The orchestration agent uses it to keep the big picture, see which tasks have been stuck too long, and which LLM each task uses. Run duration: running = created→now, terminal = created→last activity (seconds). llm_profile: the profile name used by the task's planner/worker; (active profile) = follows the global active one.",
		objSchema(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			lastActivity, _ := s.m.PG().LastActivityAll()
			profiles := map[int64]string{}
			if list, err := s.m.pg.ListProfiles(); err == nil {
				for _, p := range list {
					profiles[p.ID] = p.Name
				}
			}
			out := make([]map[string]any, 0)
			for _, t := range s.m.List() {
				status := s.deriveTaskStatus(t)
				end := lastActivity[t.ExpID]
				if live := s.engine.LastActivity(t.ID); live > end {
					end = live
				}
				duration := int64(0)
				if status == "running" {
					duration = time.Now().Unix() - t.CreatedAt
				} else if end > t.CreatedAt {
					duration = end - t.CreatedAt
				}
				row := map[string]any{
					"id": t.ID, "description": t.Description, "goal": t.Goal,
					"status": status, "run_seconds": duration,
				}
				if t.ParentRef != "" {
					row["parent_ref"] = t.ParentRef
				}
				state := t.llmStateSnapshot()
				if state.ProfileID == nil {
					row["llm_profile"] = "(active profile)"
				} else if name, ok := profiles[*state.ProfileID]; ok {
					row["llm_profile"] = name
				} else {
					row["llm_profile"] = fmt.Sprintf("#%d(deleted)", *state.ProfileID)
				}
				out = append(out, row)
			}
			return jsonResult(out)
		})
}

// list_llm_profiles exposes selectable profiles without any secret material.
func (s *Server) toolListLLMProfiles() actool.CoreTool {
	return roTool("list_llm_profiles",
		"List the available LLM profiles: id, name, model, format, and whether one is the currently active profile. Use the id for spawn_task's llm_profile_id parameter to give a subtask its own LLM (e.g. a cheap model for recon, a strong model for exploitation). Never includes API keys.",
		objSchema(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			profiles, err := s.m.pg.ListProfiles()
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			out := make([]map[string]any, 0, len(profiles))
			for _, p := range profiles {
				out = append(out, map[string]any{
					"id": p.ID, "name": p.Name, "model": p.Model,
					"format": p.Format, "is_active": p.IsDefault,
				})
			}
			return jsonResult(map[string]any{"profiles": out})
		})
}

func (s *Server) toolSpawnTask() actool.CoreTool {
	return wrTool("spawn_task",
		"Create a subtask and start its exploration engine; returns task_id. Use it to spin one piece of work (e.g. a challenge/a goal) off into an independent task. parent_ref is optional: set the parent task id of the current orchestration to link parent and child.",
		objSchema(map[string]any{
			"description":            strParam("task description (short title)"),
			"goal":                   strParam("task goal (what to achieve)"),
			"parent_ref":             strParam("optional: parent task id (for parent-child linking)"),
			"source_task_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": fmt.Sprintf("optional: ids of source tasks to inherit read-only (at most %d). The subtask may read the assets/conclusions those tasks already explored as its starting point; unlike parent_ref's plain parent-child pointer, this is content inheritance.", db.MaxTaskSourceCount)},
			"llm_profile_id":         map[string]any{"type": "integer", "description": "optional: the LLM profile id this subtask's planner/worker uses (see list_llm_profiles); empty inherits the parent task, then falls back to the global active profile"},
			"timeout_seconds":        map[string]any{"type": "integer", "description": "optional: task-level timeout (seconds). When it fires, a graceful wrap-up runs and the task enters the timeout terminal state; empty or 0 = no time limit"},
			"plan_heartbeat_seconds": map[string]any{"type": "integer", "description": "optional: planner heartbeat interval (seconds). When this much time has passed since the last planning round ended/the task started with no trigger in between → run one planning round (deadlock backstop + wakes the planner to supervise in-flight workers). Empty or 0 = default 600 (10min);"},
			"seed_first_intent":      map[string]any{"type": "boolean", "description": "optional: enable for simple tasks to issue one seed intent at creation (content = description + goal) so a worker can start testing right away without waiting for the first planner round; default false (the standard plan-then-execute flow)."},
		}, "description", "goal"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				Description          string          `json:"description"`
				Goal                 string          `json:"goal"`
				ParentRef            string          `json:"parent_ref"`
				SourceTaskIDs        []string        `json:"source_task_ids"`
				LLMProfileID         json.RawMessage `json:"llm_profile_id"`
				TimeoutSeconds       int             `json:"timeout_seconds"`
				PlanHeartbeatSeconds int             `json:"plan_heartbeat_seconds"`
				SeedFirstIntent      bool            `json:"seed_first_intent"`
			}
			_ = json.Unmarshal(in, &args)
			// A subtask belongs to the caller's owner, never to whoever the
			// model names, and it can only inherit that owner's tasks.
			actor := ""
			if ri := agent.RunInfoFrom(ctx); ri.TaskID != 0 {
				if caller, ok := s.m.Task(strconv.FormatInt(ri.TaskID, 10)); ok {
					actor = caller.CreatedBy
				}
			}
			// Admin agents see every task; operator agents are confined to their
			// owner's tasks.
			restricted := false
			if actor != "" && s.m.PG() != nil {
				if op, err := s.m.PG().GetOperatorByUsername(actor); err == nil {
					restricted = op.Role != db.RoleAdmin
				}
			}
			if strings.TrimSpace(args.Description) == "" {
				args.Description = "Unnamed task"
			}
			if strings.TrimSpace(args.Goal) == "" {
				return actool.Errorf("goal is required"), nil
			}
			if args.TimeoutSeconds < 0 {
				args.TimeoutSeconds = 0
			}
			if len(args.SourceTaskIDs) > db.MaxTaskSourceCount {
				return actool.Errorf(fmt.Sprintf("at most %d source tasks may be selected", db.MaxTaskSourceCount)), nil
			}
			sourceIDs := make([]int64, 0, len(args.SourceTaskIDs))
			seen := map[int64]bool{}
			for _, raw := range args.SourceTaskIDs {
				id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
				if err != nil || id <= 0 || seen[id] {
					return actool.Errorf("invalid or duplicate source task id"), nil
				}
				source, ok := s.m.Task(strconv.FormatInt(id, 10))
				if !ok {
					return actool.Errorf(fmt.Sprintf("source task #%d not found", id)), nil
				}
				if restricted && source.CreatedBy != actor {
					return actool.Errorf(fmt.Sprintf("source task #%d belongs to another user", id)), nil
				}
				seen[id] = true
				sourceIDs = append(sourceIDs, id)
			}

			// Explicit profile wins; otherwise inherit the parent's pin.
			var pin *int64
			if id := parseProfileID(args.LLMProfileID); id > 0 {
				if _, ok := s.loadProfileConfig(id); !ok {
					return actool.Errorf(fmt.Sprintf("LLM profile #%d not found or not usable (no API key for the key-requiring formats)", id)), nil
				}
				pin = &id
			} else if args.ParentRef != "" {
				if parent, ok := s.m.Task(args.ParentRef); ok {
					if restricted && parent.CreatedBy != actor {
						return actool.Errorf(fmt.Sprintf("parent task #%s belongs to another user", args.ParentRef)), nil
					}
					pin = parent.llmStateSnapshot().ProfileID
				}
			}
			var llmIDs []int64
			if pin != nil {
				llmIDs = []int64{*pin}
			}
			t, err := s.m.CreateTaskWithOptions(args.Description, args.Goal, db.TaskCreateOptions{
				SourceTaskIDs:        sourceIDs,
				LLMProfileIDs:        llmIDs,
				TimeoutSeconds:       args.TimeoutSeconds,
				PlanHeartbeatSeconds: args.PlanHeartbeatSeconds,
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if id, e := strconv.ParseInt(t.ID, 10, 64); e == nil {
				if actor != "" {
					if err := s.m.PG().SetTaskCreatedBy(t.ID, actor); err != nil {
						log.Printf("[task] created_by for subtask %s: %v", t.ID, err)
					} else {
						t.CreatedBy = actor
					}
				}
				if args.ParentRef != "" {
					t.ParentRef = args.ParentRef
					_ = s.m.PG().SetParentRef(id, args.ParentRef)
				}
			}
			hasScope := false
			if s.m != nil && s.m.pg != nil {
				if src, _, scErr := s.m.pg.GetTaskScope(t.ExpID); scErr == nil && strings.TrimSpace(src) != "" {
					if p, pErr := scope.Compile(src); pErr == nil && !p.Open() {
						hasScope = true
					}
				}
			}
			seedText := args.Description + " " + args.Goal
			if !hasScope {
				// Never auto-authorize scope from an AI tool call. Seed root asset
				// metadata only and keep the task paused so Planner/Workers do not
				// burn tokens against the scope gate before an operator confirms scope.
				if s.engine != nil && s.engine.beginTaskOperation(t.ID) {
					s.seed(t, seedText)
					s.engine.decInflight(t.ID)
				}
				if s.engine != nil {
					s.engine.Pause(t.ID, agent.Causef(
						"awaiting_authorized_scope",
						"Task paused awaiting operator authorized scope",
						"Agent-created tasks remain paused until an operator pins explicit authorized_scope rules.",
					))
				}
				if err := s.m.SetTaskPaused(t.ID, true); err != nil {
					log.Printf("[task] pause scope-pending subtask %s: %v", t.ID, err)
				}
				s.notifyTaskEvents(t.ID)
				return actool.Text(formatScopePendingSpawnReply(t.ID, extractScopeCandidates(seedText, s.llmHost()))), nil
			}
			s.launchTask(t, seedText, args.SeedFirstIntent)
			return actool.Text(fmt.Sprintf("task created: %s", t.ID)), nil
		})
}

var (
	reScopeCandidateURL  = regexp.MustCompile(`https?://[^\s<>"'()\[\]{}]+`)
	reScopeCandidateCIDR = regexp.MustCompile(`\b(\d{1,3}(?:\.\d{1,3}){3}(?:/\d{1,2})?)\b`)
	reScopeCandidateHost = regexp.MustCompile(`(?:\*\.)?(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,24}`)
)

var scopeSkipFileExts = map[string]bool{
	"apk": true, "asp": true, "aspx": true, "bak": true, "bin": true, "cfg": true,
	"class": true, "conf": true, "cpp": true, "css": true, "csv": true, "db": true,
	"dll": true, "doc": true, "docx": true, "env": true, "exe": true, "gif": true,
	"go": true, "gz": true, "har": true, "htm": true, "html": true, "ico": true,
	"ini": true, "jar": true, "java": true, "jpeg": true, "jpg": true, "js": true,
	"json": true, "jsp": true, "jsx": true, "key": true, "lock": true, "log": true,
	"map": true, "md": true, "mjs": true, "pdf": true, "pem": true, "php": true,
	"pl": true, "png": true, "py": true, "rb": true, "rs": true, "sh": true,
	"so": true, "sql": true, "svg": true, "tar": true, "tgz": true, "tmp": true,
	"toml": true, "ts": true, "tsx": true, "txt": true, "war": true, "wasm": true,
	"webp": true, "xml": true, "yaml": true, "yml": true, "zip": true,
}

func extractScopeCandidates(text, excludeHost string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	excludeHost = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(excludeHost), "."))
	seen := map[string]bool{}
	var out []string
	add := func(cand string) {
		cand = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(cand), "."))
		if cand == "" || cand == excludeHost || seen[cand] || len(out) >= 5 {
			return
		}
		if p, err := scope.Compile("allow " + cand); err != nil || p.Open() {
			return
		}
		seen[cand] = true
		out = append(out, cand)
	}

	buf := []byte(text)
	mask := func(start, end int) {
		for i := start; i < end && i < len(buf); i++ {
			buf[i] = ' '
		}
	}

	for _, loc := range reScopeCandidateURL.FindAllStringIndex(text, -1) {
		raw := strings.TrimRight(text[loc[0]:loc[1]], ".,;:!?)}\\]")
		if u, err := url.Parse(raw); err == nil {
			if host := u.Hostname(); host != "" {
				add(host)
				mask(loc[0], loc[1])
			}
		}
	}

	afterURL := string(buf)
	for _, loc := range reScopeCandidateCIDR.FindAllStringIndex(afterURL, -1) {
		cand := afterURL[loc[0]:loc[1]]
		if strings.Contains(cand, "/") {
			if _, ipNet, err := net.ParseCIDR(cand); err == nil && ipNet != nil {
				add(cand)
				mask(loc[0], loc[1])
			}
		} else if ip := net.ParseIP(cand); ip != nil && ip.To4() != nil {
			add(ip.String())
			mask(loc[0], loc[1])
		}
	}

	afterIP := string(buf)
	for _, loc := range reScopeCandidateHost.FindAllStringIndex(afterIP, -1) {
		if loc[0] > 0 {
			prev := afterIP[loc[0]-1]
			if prev == '@' || prev == '/' || prev == '\\' {
				continue
			}
		}
		cand := strings.ToLower(afterIP[loc[0]:loc[1]])
		if dot := strings.LastIndexByte(cand, '.'); dot >= 0 {
			tld := cand[dot+1:]
			if scopeSkipFileExts[tld] {
				continue
			}
		}
		add(cand)
	}
	return out
}

func formatScopePendingSpawnReply(taskID string, candidates []string) string {
	if len(candidates) == 0 {
		return fmt.Sprintf("task created: %s (paused awaiting operator authorized_scope; operator must confirm scope rules in UI before tools can run)", taskID)
	}
	if len(candidates) == 1 {
		return fmt.Sprintf("task created: %s (paused awaiting operator authorized_scope; suggested rule: allow %s; operator must confirm in UI before tools can run)", taskID, candidates[0])
	}
	rules := make([]string, len(candidates))
	for i, c := range candidates {
		rules[i] = "allow " + c
	}
	return fmt.Sprintf("task created: %s (paused awaiting operator authorized_scope; suggested rules: %s; operator must confirm in UI before tools can run)", taskID, strings.Join(rules, ", "))
}

func (s *Server) toolPauseTask() actool.CoreTool {
	return wrTool("pause_task", "Pause the given task (stops its planner/worker loops).",
		objSchema(map[string]any{"task_id": strParam("the id of the task to pause")}, "task_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				TaskID string `json:"task_id"`
			}
			_ = json.Unmarshal(in, &args)
			t, ok := s.m.Task(args.TaskID)
			if !ok {
				return actool.Errorf("task not found: " + args.TaskID), nil
			}
			if _, err := s.applyTaskControlWithCause(t, "pause", agent.AbortPausedByOrchestrator); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text("task paused: " + args.TaskID), nil
		})
}

func (s *Server) toolGetTaskGraph() actool.CoreTool {
	return roTool("get_task_graph", "Read the exploration-graph overview of the given task (asset counts, frontier, findings, coverage, plus authorized_scope status, pending operator questions, and paused workers), selecting the task via task_id.",
		objSchema(map[string]any{"task_id": strParam("task id")}, "task_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			res, err := s.delegateToTask(ctx, in, (*agent.ToolSet).GraphOverviewTool)
			if err != nil || res.IsError {
				return res, err
			}
			var args struct {
				TaskID string `json:"task_id"`
			}
			_ = json.Unmarshal(in, &args)
			t, ok := s.m.Task(strings.TrimSpace(args.TaskID))
			if !ok || s.m.pg == nil || len(res.Content) == 0 {
				return res, nil
			}
			var overview map[string]any
			if json.Unmarshal([]byte(res.Content[0].Text), &overview) != nil || overview == nil {
				return res, nil
			}
			hasScope := false
			if src, _, scErr := s.m.pg.GetTaskScope(t.ExpID); scErr == nil && strings.TrimSpace(src) != "" {
				hasScope = true
			}
			overview["authorized_scope_configured"] = hasScope
			if tid, pErr := strconv.ParseInt(t.ID, 10, 64); pErr == nil && tid > 0 {
				if qs, qErr := s.m.pg.ListOperatorQuestions(ctx, tid, 0); qErr == nil {
					pendingQ := 0
					for _, q := range qs {
						if q.State == "pending" {
							pendingQ++
						}
					}
					overview["pending_operator_questions"] = pendingQ
				}
			}
			if roster, rErr := t.Store.ListRuntimeAgents(); rErr == nil {
				pausedWorkers, runningWorkers := 0, 0
				for _, ag := range roster {
					if ag.AgentKey != db.RuntimeKeyWorker {
						continue
					}
					switch ag.State {
					case db.RuntimeStatePaused:
						pausedWorkers++
					case db.RuntimeStateRunning, db.RuntimeStateQueued:
						runningWorkers++
					}
				}
				overview["paused_workers"] = pausedWorkers
				overview["active_workers"] = runningWorkers
			}
			return jsonResult(overview)
		})
}

func (s *Server) toolListTaskFindings() actool.CoreTool {
	return roTool("list_task_findings", "Read the confirmed vulnerabilities of the given task (with flags/PoCs; each carries id/task_id/intent_id/vulnclass/severity/summary/status), selecting the task via task_id.",
		objSchema(map[string]any{"task_id": strParam("task id")}, "task_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			return s.delegateToTask(ctx, in, (*agent.ToolSet).ListFindingsTool)
		})
}

func (s *Server) toolAddHint() actool.CoreTool {
	return wrTool("add_task_hint", "Inject a strategic hint into the given task (that task's planner will read it when generating intents next round).\n"+
		"★Batch first: submit several hints at once in the hints array (returns an ids array, same length and order as hints, failed entries id=0); for a single hint, omit hints and pass the top-level text directly.",
		objSchema(map[string]any{
			"task_id":      strParam("task id"),
			"hints":        map[string]any{"type": "array", "description": "[Prefer this] Array of hints; each element has the same fields as the top level (text/asset_ids/traffic_refs).", "items": objSchema(map[string]any{"text": strParam("hint text"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}, "traffic_refs": agent.HintTrafficSchema()})},
			"text":         strParam("[single] hint text"),
			"traffic_refs": agent.HintTrafficSchema(),
			"asset_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "anchored asset ids (optional, 0/1/many; asset ids within that task)"},
		}, "task_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			return s.delegateToTask(ctx, in, (*agent.ToolSet).AddHintTool)
		})
}

func (s *Server) toolGetWorkerTrace() actool.CoreTool {
	return roTool("get_task_worker_trace",
		"View how one work (intent) in the given task ran: get_task_worker_trace(task_id, intent_id) shows step summaries; then pass step_ids=[...] to fetch the full content of those steps (at most 5 per call; passing more returns only the first 5).",
		objSchema(map[string]any{
			"task_id":   strParam("task id"),
			"intent_id": map[string]any{"type": "integer", "description": "intent id (the work within that task)"},
			"step_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "optional: step ids to fetch full content for (at most 5 per call; passing more returns only the first 5, the rest are listed in omitted_step_ids)"},
		}, "task_id", "intent_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			return s.delegateToTask(ctx, in, (*agent.ToolSet).GetWorkerTraceTool)
		})
}

func (s *Server) toolListWorkerTraces() actool.CoreTool {
	return roTool("list_task_worker_traces", "List which works (intents) have run in the given task + each one's step count, to find which works are worth reviewing (then use get_task_worker_trace).",
		objSchema(map[string]any{"task_id": strParam("task id")}, "task_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			return s.delegateToTask(ctx, in, (*agent.ToolSet).ListWorkerTracesTool)
		})
}

func (s *Server) toolSearchWorkerTraces() actool.CoreTool {
	return roTool("search_task_worker_traces", "Search the execution traces of all works in the given task by keyword (returns matching step summaries + intent_id).",
		objSchema(map[string]any{"task_id": strParam("task id"), "q": strParam("search keyword")}, "task_id", "q"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			return s.delegateToTask(ctx, in, (*agent.ToolSet).SearchWorkerTracesTool)
		})
}

func (s *Server) toolGetTaskNodeDetail() actool.CoreTool {
	return roTool("get_task_node_detail",
		"Read the full content of one exploration-graph node in the given task (finding/fact/intent/goal: summary + details/evidence/PoC). id is the exploration node id (e.g. as returned by report_finding, or the id in list_task_findings). Use it to fetch a vulnerability's full evidence before writing its report.",
		objSchema(map[string]any{
			"task_id": strParam("task id"),
			"id":      map[string]any{"type": "integer", "description": "exploration-graph node id (not an asset id)"},
		}, "task_id", "id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			return s.delegateToTask(ctx, in, (*agent.ToolSet).NodeDetailTool)
		})
}

// update_finding_report is task-agnostic: the write is keyed by node id.
func (s *Server) toolUpdateFindingReport() actool.CoreTool {
	return wrTool("update_finding_report",
		"Write/update the [detailed report] of a registered vulnerability (full Markdown text, replaces the old content wholesale). Pass as finding_id the id report_finding returned (the number in \"finding recorded: <id>\"). A report should cover: vulnerability overview, impact and harm, reproduction steps, evidence/PoC, and fix recommendations.",
		objSchema(map[string]any{
			"finding_id":       map[string]any{"type": "integer", "description": "target vulnerability id (the id returned by report_finding)"},
			"report":           strParam("full report text, Markdown format"),
			"evidence_version": map[string]any{"type": "integer", "description": "evidence version returned by get_finding_traffic; prevents the report from overwriting newer evidence changes"},
		}, "finding_id", "report"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				EvidenceVersion *int64          `json:"evidence_version"`
				FindingID       json.RawMessage `json:"finding_id"`
				Report          string          `json:"report"`
			}
			_ = json.Unmarshal(in, &args)
			nodeID := parseProfileID(args.FindingID)
			if nodeID <= 0 {
				return actool.Errorf("invalid finding_id"), nil
			}
			n, err := s.m.pg.SetFindingReportVersionByNodeID(ctx, nodeID, args.Report, args.EvidenceVersion)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if n == 0 {
				return actool.Errorf(fmt.Sprintf("no vulnerability record found for finding_id=%d (register it with report_finding first)", nodeID)), nil
			}
			return actool.Text(fmt.Sprintf("finding %d report updated (%d chars)", nodeID, len(args.Report))), nil
		})
}

// deriveTaskStatus mirrors the list endpoint's status precedence.
func (s *Server) deriveTaskStatus(t *Task) string {
	lifecycle := t.lifecycleSnapshot()
	switch {
	case isTerminalStatus(lifecycle.Status):
		return lifecycle.Status
	case lifecycle.Paused || s.engine.IsPaused(t.ID):
		return "paused"
	case s.engine.ReadyFor(t) && s.engine.Started(t.ID):
		return "running"
	}
	return "created"
}

const catalogSeedDigestSettingKey = "catalog_seed_digest"

func defaultTrafficToolAgents(toolName string) []string {
	if toolName == "traffic_passive_scan" {
		return []string{"worker", "planner", "pentest"}
	}
	return []string{"worker"}
}

func defaultOrchestrationToolAgents(toolName string) []string {
	if toolName == "bind_finding_traffic" {
		return []string{"reporter"}
	}
	return []string{"auto"}
}

func defaultPlatformToolAgents(toolName string) []string {
	switch toolName {
	case "mcp_status":
		return []string{"auto", "worker", "pentest"}
	case "ask_operator":
		return []string{"planner", "mainagent", "worker", "auto", "pentest", "reporter", "retester"}
	default:
		return []string{"auto"}
	}
}

func defaultRetestToolAgents(_ string) []string {
	return []string{db.FindingRetestAgentKey}
}

// catalogSeedDigest returns a deterministic SHA-256 hex digest over all
// built-in tool seeds, runtime tool seeds, default tool-agent bindings,
// built-in prompt seeds, built-in agent specs, and built-in skill visibility
// maps. Any change to a shipped definition shifts the digest and triggers
// immediate re-seeding on startup.
func (s *Server) catalogSeedDigest() string {
	h := sha256.New()
	fmt.Fprintf(h, "db_builtins:%s\n", db.BuiltinCatalogDigest())

	writeToolSeeds := func(tag string, list []agent.ToolSeed) {
		sorted := append([]agent.ToolSeed(nil), list...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
		for _, seed := range sorted {
			schema, _ := json.Marshal(seed.Schema)
			agents := append([]string(nil), seed.Agents...)
			sort.Strings(agents)
			fmt.Fprintf(h, "%s:%s\x00%s\x00%s\x00%s\n", tag, seed.Key, seed.Desc, schema, strings.Join(agents, ","))
		}
	}
	writeToolSeeds("builtin_tool", agent.BuiltinToolSeeds())
	writeToolSeeds("runtime_tool", agent.RuntimeBuiltinToolSeeds())

	writeCoreTools := func(tag string, list []actool.CoreTool, agentsFor func(string) []string) {
		sorted := append([]actool.CoreTool(nil), list...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name() < sorted[j].Name() })
		for _, tool := range sorted {
			schema, _ := json.Marshal(tool.InputSchema())
			var agents []string
			if agentsFor != nil {
				agents = append([]string(nil), agentsFor(tool.Name())...)
				sort.Strings(agents)
			}
			fmt.Fprintf(h, "%s:%s\x00%s\x00%s\x00%s\n", tag, tool.Name(), tool.Description(), schema, strings.Join(agents, ","))
		}
	}
	writeCoreTools("traffic_tool", traffic.SeedToolMetas(), defaultTrafficToolAgents)
	writeCoreTools("orch_tool", s.orchestrationTools(), defaultOrchestrationToolAgents)
	writeCoreTools("platform_tool", s.platformTools(), defaultPlatformToolAgents)
	writeCoreTools("retest_tool", s.findingRetestTools(), defaultRetestToolAgents)

	prompts := agent.BuiltinPromptSeeds()
	promptKeys := make([]string, 0, len(prompts))
	for k := range prompts {
		promptKeys = append(promptKeys, k)
	}
	sort.Strings(promptKeys)
	for _, k := range promptKeys {
		fmt.Fprintf(h, "prompt:%s\x00%s\n", k, prompts[k])
	}
	fmt.Fprintf(h, "prompt:reporter\x00%s\n", agent.ReporterDefaultPrompt)
	fmt.Fprintf(h, "prompt:retester\x00%s\n", agent.RetesterDefaultPrompt)
	return hex.EncodeToString(h.Sum(nil))
}

// seedCatalog installs the runtime tool resolver, skips redundant idempotent
// tool/prompt/skill-visibility seed round-trips when catalog_seed_digest already
// matches and at least one agent exists, and always executes explicit one-time
// migration flags cleanly. Reports whether full catalog seeding ran.
func (s *Server) seedCatalog(domainReg map[string]actool.CoreTool) bool {
	pg := s.m.pg
	var recorder toolUsageRecorder = pg
	if s.toolUsage != nil {
		recorder = s.toolUsage
	}
	installToolResolver(pg, domainReg, recorder)

	wantDigest := s.catalogSeedDigest()
	fastPath := false
	if stored, ok, err := pg.GetSetting(catalogSeedDigestSettingKey); err == nil && ok && stored == wantDigest {
		if hasAgents, err := pg.HasAnyAgent(); err == nil && hasAgents {
			fastPath = true
		}
	}
	if fastPath {
		s.runOrchestrationMigrations()
		if err := s.runFindingRetesterMigrations(); err != nil {
			log.Printf("[retester] migrations: %v", err)
		}
		return false
	}

	seedOK := true
	if err := seedBuiltinAndTrafficTools(pg); err != nil {
		seedOK = false
	}
	if err := seedPromptsErr(pg); err != nil {
		seedOK = false
	}
	if err := s.seedOrchestrationAndPlatformToolRows(); err != nil {
		seedOK = false
	}
	s.runOrchestrationMigrations()
	if err := s.seedFindingRetesterTools(); err != nil {
		log.Printf("[retester] seed tools: %v", err)
		seedOK = false
	}
	if err := s.runFindingRetesterMigrations(); err != nil {
		log.Printf("[retester] seed: %v", err)
		seedOK = false
	}
	if err := pg.SeedBuiltinSkillVisibility(); err != nil {
		log.Printf("[skills] seed visibility: %v", err)
		seedOK = false
	}
	if seedOK {
		if err := pg.SetSetting(catalogSeedDigestSettingKey, wantDigest); err != nil {
			log.Printf("[catalog] save digest: %v", err)
		}
	}
	return true
}

// seedOrchestrationTools first-inserts the host tools and runs every binding
// migration. Rows seeded in old databases are repaired by the flag-guarded
// helpers below; fresh databases already match the code defaults.
func (s *Server) seedOrchestrationTools() {
	_ = s.seedOrchestrationAndPlatformToolRows()
	s.runOrchestrationMigrations()
}

func (s *Server) seedOrchestrationAndPlatformToolRows() error {
	var firstErr error
	for _, t := range s.orchestrationTools() {
		schema, _ := json.Marshal(t.InputSchema())
		bindings, _ := json.Marshal(defaultOrchestrationToolAgents(t.Name()))
		if err := s.m.PG().SeedTool(t.Name(), t.Description(), schema, bindings); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, t := range s.platformTools() {
		schema, _ := json.Marshal(t.InputSchema())
		bindings, _ := json.Marshal(defaultPlatformToolAgents(t.Name()))
		if err := s.m.PG().SeedTool(t.Name(), t.Description(), schema, bindings); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Server) runOrchestrationMigrations() {
	s.seedOperatorQuestionBindings()
	s.refreshBuiltinToolSchemas()
	s.seedAutoDefaultBindings()
	s.seedPlannerDefaultBindings()
	s.seedPlannerListAssetsBinding()
	s.seedCompanyScopeRebind()
	s.seedWorkerReadToolsUnbind()
	s.seedWorkerReadbackRebind()
	s.seedTaskCredentialBindings()
	s.seedTrafficPassiveScanBindings()
	s.seedWorkerWritebackBindings()
	s.seedMainAgentRuntimeBindings()
	s.unbindAutoReportFindingDefault()
	s.unbindGoalMetDefault()
	s.unbindStaleBuiltinTools()
	s.reseedGoalsPrompt()
	s.reseedMainAgentPrompt()
	s.reseedPlannerPrompt()
	s.reseedWorkerPrompt()
	s.reseedAutoPrompt()
	s.reseedPentestPrompt()
	s.seedReporterAgent()
	s.reseedReporterPrompt()
	s.upgradeReporterTriggerMessage()
	s.seedFindingTrafficTools()
	s.seedFindingWorkflowTools()
}

// refreshBuiltinToolSchemas copies code schemas/descriptions into seeded rows
// once per version, leaving bindings and enabled state intact. Bump the flag
// whenever those definitions change.
func (s *Server) refreshBuiltinToolSchemas() {
	const flag = "tool_schema_refresh_v10_wave5_6_slim"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	tools := append(s.orchestrationTools(), s.platformTools()...)
	for _, t := range tools {
		schema, _ := json.Marshal(t.InputSchema())
		if err := s.m.pg.RefreshToolDefaults(t.Name(), t.Description(), schema); err != nil {
			log.Printf("[tools] refresh %s schema failed: %v", t.Name(), err)
		}
	}
	refreshBuiltin := map[string]bool{
		"goal_met":             true,
		"insert_assets":        true,
		"list_facts":           true,
		"record_fact":          true,
		"add_intent":           true,
		"report_finding":       true,
		"spawn_agent":          true,
		"traffic_passive_scan": true,
		"WebFetch":             true,
		"web_fetch":            true,
		"web_search":           true,
		"Bash":                 true,
		"add_task_scope":       true,
		"checkpoint_context":   true,
		"dns_lookup":           true,
		"TaskOutput":           true,
	}
	allSeeds := append(agent.BuiltinToolSeeds(), agent.RuntimeBuiltinToolSeeds()...)
	for _, t := range traffic.SeedToolMetas() {
		allSeeds = append(allSeeds, agent.ToolSeed{Key: t.Name(), Desc: t.Description(), Schema: t.InputSchema()})
	}
	for _, seed := range allSeeds {
		if !refreshBuiltin[seed.Key] {
			continue
		}
		schema, _ := json.Marshal(seed.Schema)
		if err := s.m.pg.RefreshToolDefaults(seed.Key, seed.Desc, schema); err != nil {
			log.Printf("[tools] refresh %s desc failed: %v", seed.Key, err)
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
	log.Printf("[tools] refreshed orchestration/platform tool schemas to code defaults (one-time)")
}

func (s *Server) seedOperatorQuestionBindings() {
	const flag = "operator_question_bindings_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	// Only migrate the old shipped binding; preserve custom bindings and disables.
	if _, err := s.m.pg.Exec(`UPDATE tools SET agents='["planner","mainagent","worker","auto","pentest","reporter","retester"]'::jsonb WHERE key='ask_operator' AND jsonb_array_length(agents)=2 AND agents ?& ARRAY['worker','pentest']`); err != nil {
		log.Printf("[tools] operator-question binding migration: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// unbindGoalMetDefault drops goal_met's old planner default once; users can
// re-bind it themselves because it bypasses per-goal proof.
func (s *Server) unbindGoalMetDefault() {
	const flag = "goal_met_unbind_default_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if err := s.m.pg.RemoveAgentFromTool("planner", "goal_met"); err != nil {
		log.Printf("[tools] failed to unbind goal_met from planner: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// unbindStaleBuiltinTools removes retired default bindings on upgraded
// databases once while keeping later operator re-bindings intact.
func (s *Server) unbindStaleBuiltinTools() {
	const flag = "unbind_stale_builtin_tools_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	removals := []struct {
		agentKey string
		toolKeys []string
	}{
		{"planner", []string{"graph_overview", "list_goals", "checkpoint_context"}},
		{"reporter", []string{"checkpoint_context"}},
		{db.FindingRetestAgentKey, []string{"checkpoint_context"}},
		{"goals", []string{"checkpoint_context"}},
	}
	for _, r := range removals {
		for _, toolKey := range r.toolKeys {
			if err := s.m.pg.RemoveAgentFromTool(r.agentKey, toolKey); err != nil {
				log.Printf("[tools] failed to unbind %s from %s: %v", toolKey, r.agentKey, err)
				return
			}
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedTrafficPassiveScanBindings adds planner and pentest to
// traffic_passive_scan once on upgraded databases so they match fresh installs.
func (s *Server) seedTrafficPassiveScanBindings() {
	const flag = "bind_traffic_passive_scan_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if row, err := s.m.pg.GetTool("traffic_passive_scan"); err != nil || row == nil {
		return
	}
	for _, agentKey := range []string{"worker", "planner", "pentest"} {
		if err := s.m.pg.AddAgentToToolBinding(agentKey, []string{"traffic_passive_scan"}); err != nil {
			log.Printf("[%s] traffic_passive_scan default binding failed: %v", agentKey, err)
			return
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

func defaultPromptForAgent(agentKey string) string {
	if tmpl := agent.BuiltinPromptSeeds()[agentKey]; tmpl != "" {
		return tmpl
	}
	switch agentKey {
	case "reporter":
		return agent.ReporterDefaultPrompt
	case db.FindingRetestAgentKey:
		return agent.RetesterDefaultPrompt
	default:
		return ""
	}
}

// reseedPromptDefault appends the current builtin default as a new version and
// activates it once, unless the agent is absent, the template empty, or the
// current version already equals the template. Old versions stay recoverable.
// The migration flag is persisted only when every DB lookup and write succeeds.
func (s *Server) reseedPromptDefault(flag, agentKey, label string) {
	if v, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[prompts] failed to read reseed flag %s for %s: %v", flag, agentKey, err)
		return
	} else if v == "true" {
		return
	}
	a, err := s.m.pg.GetAgentByKey(agentKey)
	if err != nil {
		log.Printf("[prompts] failed to load agent %s for prompt reseed: %v", agentKey, err)
		return
	}
	if a == nil {
		return
	}
	tmpl := defaultPromptForAgent(agentKey)
	if tmpl == "" {
		return
	}
	cur, err := s.m.pg.CurrentPrompt(a.ID)
	if err != nil {
		log.Printf("[prompts] failed to read current prompt for %s: %v", agentKey, err)
		return
	}
	if cur != tmpl {
		if _, err := s.m.pg.ResetPromptToDefault(a.ID, tmpl); err != nil {
			log.Printf("[prompts] failed to refresh %s prompt to the new default: %v", agentKey, err)
			return
		}
		log.Printf("[prompts] %s prompt: appended a new default version (%s, one-time)", agentKey, label)
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[prompts] failed to save reseed flag %s for %s: %v", flag, agentKey, err)
	}
}

func (s *Server) reseedGoalsPrompt() {
	s.reseedPromptDefault("goals_prompt_wave5_6_v2", "goals", "Wave 5/6 slimmed goals prompt")
}

func (s *Server) reseedMainAgentPrompt() {
	s.reseedPromptDefault("mainagent_prompt_wave5_6_v3", "mainagent", "Wave 5/6 slimmed mainagent prompt")
}

func (s *Server) reseedPlannerPrompt() {
	s.reseedPromptDefault("planner_prompt_wave5_6_v4", "planner", "Wave 5/6 slimmed planner prompt and passive traffic guidance")
}

func (s *Server) reseedWorkerPrompt() {
	s.reseedPromptDefault("worker_prompt_wave5_6_v6", "worker", "Wave 5/6 slimmed worker prompt and passive traffic guidance")
}

func (s *Server) reseedAutoPrompt() {
	s.reseedPromptDefault("auto_prompt_wave5_6_v1", "auto", "Wave 5/6 slimmed auto prompt")
}

func (s *Server) reseedPentestPrompt() {
	s.reseedPromptDefault("pentest_prompt_wave5_6_v1", "pentest", "Wave 5/6 slimmed pentest prompt")
}

func (s *Server) reseedReporterPrompt() {
	s.reseedPromptDefault("reporter_prompt_wave5_6_v1", "reporter", "Wave 5/6 slimmed 2-turn reporter prompt")
}

// reporterToolCallMessage now always requires reading get_finding_traffic first.
// The read works whether auto-binding is on or off; without the version the
// report would stay permanently stale (legacy -1 semantics).
const reporterToolCallMessage = "A vulnerability was just registered via report_finding. Read finding_id (the standalone vulnerability record ID) and finding_node_id (the exploration node ID) from the returned JSON, " +
	"then read the current evidence list and its version with get_finding_traffic(finding_id) first (an empty list is normal — write the report as usual); " +
	"if your run instructions enable auto-binding, verify and associate this vulnerability's traffic before reading. Use finding_node_id for node details." +
	"Finally call update_finding_report(finding_id=finding_node_id, report, evidence_version=the version actually read) to save; " +
	"evidence_version must be passed, or the report will be permanently marked as needing an update. Do not mix up the two kinds of id."

// reporterToolCallMessageV1 is the pre-0.3.9 copy; only exact matches migrate.
const reporterToolCallMessageV1 = "A vulnerability was just registered via report_finding. Take finding_id out of the trigger context" +
	" (the number in the tool's returned \"finding recorded: <id>\") and the task id, write that vulnerability's detailed report per your duties," +
	" and finally call update_finding_report(finding_id, report) to save it."

// reporterPostRetestMessage builds the one-shot post-retest prompt sent to the
// reporter agent so the finding's detailed report reflects the independent
// verification verdict without re-calling report_finding.
func reporterPostRetestMessage(finding *db.DBFinding, retest *db.FindingRetest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Independent retest #%d completed for finding_id=%d (finding_node_id=%d) with verdict=%q and verification_state=%q.\n",
		retest.ID, finding.ID, *finding.NodeID, retest.Verdict, finding.VerificationState)
	if title := strings.TrimSpace(finding.Name); title != "" {
		fmt.Fprintf(&b, "Finding title: %s\n", title)
	} else if finding.VulnClass != "" {
		fmt.Fprintf(&b, "Vulnerability class: %s\n", finding.VulnClass)
	}
	if summary := strings.TrimSpace(retest.Summary); summary != "" {
		fmt.Fprintf(&b, "Retest summary: %s\n", trunc(summary, 1000))
	}
	action := "Refresh"
	if strings.TrimSpace(finding.Report) == "" {
		action = "Write"
	}
	b.WriteString("\n" + action + " this finding's detailed report to include the independent verification outcome (mention `retest #")
	b.WriteString(strconv.FormatInt(retest.ID, 10))
	b.WriteString("` and its verdict). First call get_finding_traffic(finding_id=")
	b.WriteString(strconv.FormatInt(finding.ID, 10))
	b.WriteString(") to read the current evidence_version, optionally inspect node details with get_task_node_detail, and then call update_finding_report(finding_id=")
	b.WriteString(strconv.FormatInt(*finding.NodeID, 10))
	b.WriteString(", report, evidence_version=the version read). Do not call report_finding or start another retest.")
	return b.String()
}

// parseReportFindingAutoRetest extracts the auto_retest status from the JSON
// payload emitted by report_finding, or "" when absent.
func parseReportFindingAutoRetest(output string) string {
	idx := strings.IndexByte(output, '{')
	if idx < 0 {
		return ""
	}
	var payload struct {
		AutoRetest string `json:"auto_retest"`
	}
	if err := json.Unmarshal([]byte(output[idx:]), &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.AutoRetest)
}

// shouldDeferCandidateReporter reports whether the immediate report_finding
// trigger for reporter should be skipped so maybeRefreshReporterAfterRetest
// runs one authoritative pass after automatic retesting completes.
func (s *Server) shouldDeferCandidateReporter(event db.TaskEvent) bool {
	if s == nil || s.m == nil || s.m.pg == nil || event.TaskID <= 0 {
		return false
	}
	autoStatus := parseReportFindingAutoRetest(event.ToolOutput)
	switch {
	case autoStatus == "disabled", strings.HasPrefix(autoStatus, "skipped:"):
		return false
	case autoStatus == "queued", autoStatus == "already-active":
		return s.retestReady() == nil
	default:
		return s.findingRetestsEnabled() && s.retestReady() == nil
	}
}

// upgradeReporterTriggerMessage rewrites untouched legacy trigger copy once,
// leaving user-modified triggers alone.
func (s *Server) upgradeReporterTriggerMessage() {
	const flag = "reporter_trigger_evidence_version_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	defer func() { _ = s.m.pg.SetSetting(flag, "true") }()
	triggers, err := s.m.pg.ListTriggersFor("reporter")
	if err != nil {
		log.Printf("[reporter] failed to read triggers: %v", err)
		return
	}
	for _, t := range triggers {
		if !t.OnToolCall || t.ToolCallMessage != reporterToolCallMessageV1 {
			continue
		}
		t.ToolCallMessage = reporterToolCallMessage
		if err := s.m.pg.UpdateTrigger(t); err != nil {
			log.Printf("[reporter] failed to upgrade trigger message: %v", err)
			return
		}
		log.Printf("[reporter] trigger message upgraded to read and return evidence_version")
	}
}

// seedReporterAgent installs the report-writer agent with its trigger. It is
// created once; deleting it later never recreates it.
func (s *Server) seedReporterAgent() {
	const flag = "reporter_agent_seed_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	defer func() { _ = s.m.pg.SetSetting(flag, "true") }()

	if exist, _ := s.m.pg.GetAgentByKey("reporter"); exist != nil {
		return
	}
	a, err := s.m.pg.CreateAgent("reporter", reporterAgentName, reporterAgentDescription)
	if err != nil {
		log.Printf("[reporter] failed to create agent: %v", err)
		return
	}
	if err := s.m.pg.SeedPromptIfEmpty(a.ID, agent.ReporterDefaultPrompt); err != nil {
		log.Printf("[reporter] seed prompt failed: %v", err)
	}
	if defTurns := db.DefaultBuiltinMaxTurns["reporter"]; defTurns > 0 {
		_ = s.m.pg.SetAgentMaxTurns("reporter", defTurns)
	}
	// Parallel with no merge: one run per finding. The cap bounds LLM calls.
	if err := s.m.pg.SetAgentTriggerBehavior("reporter", "parallel", "none", 5); err != nil {
		log.Printf("[reporter] failed to set trigger run policy: %v", err)
	}
	if err := s.m.pg.AddAgentToToolBinding("reporter", []string{
		"update_finding_report", "get_task_node_detail", "list_task_findings",
		"get_task_worker_trace", "list_task_worker_traces", "search_task_worker_traces",
		"get_task_graph",
	}); err != nil {
		log.Printf("[reporter] failed to bind tools: %v", err)
	}
	if _, err := s.m.pg.CreateTrigger(&db.AgentTrigger{
		AgentKey:        "reporter",
		Enabled:         true,
		OnToolCall:      true,
		ToolNames:       []string{"report_finding"},
		ToolCallMessage: reporterToolCallMessage,
	}); err != nil {
		log.Printf("[reporter] failed to create trigger: %v", err)
	}
	log.Printf("[reporter] seeded the report-writer agent + finding trigger")
}

// unbindAutoReportFindingDefault retires the legacy default binding of
// report_finding on task-less auto once while leaving later manual rebinds
// intact.
func (s *Server) unbindAutoReportFindingDefault() {
	const flag = "auto_report_finding_unbind_v1"
	if v, _, err := s.m.pg.GetSetting(flag); err != nil || v == "true" {
		return
	}
	if err := s.m.pg.RemoveAgentFromTool("auto", "report_finding"); err != nil {
		log.Printf("[auto] failed to unbind report_finding: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

func (s *Server) seedPlannerDefaultBindings() {
	const flag = "planner_report_finding_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if err := s.m.pg.AddAgentToToolBinding("planner", []string{"report_finding"}); err != nil {
		log.Printf("[planner] report_finding default binding failed: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

func (s *Server) seedPlannerListAssetsBinding() {
	const flag = "planner_list_assets_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if err := s.m.pg.AddAgentToToolBinding("planner", []string{"list_assets"}); err != nil {
		log.Printf("[planner] list_assets default binding failed: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedCompanyScopeRebind moves add_company_scope from worker to planner once.
func (s *Server) seedCompanyScopeRebind() {
	const flag = "company_scope_rebind_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if err := s.m.pg.AddAgentToToolBinding("planner", []string{"add_company_scope"}); err != nil {
		log.Printf("[planner] add_company_scope default binding failed: %v", err)
		return
	}
	if err := s.m.pg.RemoveAgentFromTool("worker", "add_company_scope"); err != nil {
		log.Printf("[worker] failed to unbind add_company_scope: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedWorkerReadToolsUnbind strips context reads that belong to planning from
// the worker default once. Cross-work look-back and drill-down stay bound.
func (s *Server) seedWorkerReadToolsUnbind() {
	const flag = "worker_readtools_unbind_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	for _, key := range []string{"list_facts", "list_companies", "list_worker_traces"} {
		if err := s.m.pg.RemoveAgentFromTool("worker", key); err != nil {
			log.Printf("[worker] failed to unbind %s from worker: %v", key, err)
			return
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedWorkerReadbackRebind repairs an earlier migration that wrongly removed
// the worker's look-back/detail tools.
func (s *Server) seedWorkerReadbackRebind() {
	const flag = "worker_readback_rebind_v2"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if err := s.m.pg.AddAgentToToolBinding("worker", []string{
		"search_all_worker_traces", "get_worker_trace", "node_detail",
	}); err != nil {
		log.Printf("[worker] failed to re-bind look-back/detail tools: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedWorkerWritebackBindings restores the worker's own tool set for databases
// that never received it. Orchestration tools are seeded for `auto` only, so a
// fresh install kept them out of the worker while spawn_agent still advertised
// them; the call then failed with `unknown tool`.
func (s *Server) seedWorkerWritebackBindings() {
	const flag = "worker_writeback_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	ts := agent.NewToolSet(nil, "")
	names := make([]string, 0, 16)
	for _, tool := range ts.WorkerTools() {
		names = append(names, tool.Name())
	}
	if err := s.m.pg.AddAgentToToolBinding("worker", names); err != nil {
		log.Printf("[worker] write-back binding failed: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedMainAgentRuntimeBindings grants MainAgent direct OMP-style subagent
// delegation and IRC mailbox tools, and grants list_agents across MainAgent,
// Planner, and Worker on existing databases.
func (s *Server) seedMainAgentRuntimeBindings() {
	const flag = "mainagent_runtime_tools_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	runtimeTools := []string{
		"list_agents", "spawn_agent", "send_agent_message",
		"read_agent_messages", "ack_agent_messages", "await_agent", "await_agents",
	}
	if err := s.m.pg.AddAgentToToolBinding("mainagent", runtimeTools); err != nil {
		log.Printf("[mainagent] runtime delegation binding failed: %v", err)
		return
	}
	for _, role := range []string{"planner", "worker"} {
		if err := s.m.pg.AddAgentToToolBinding(role, []string{"list_agents"}); err != nil {
			log.Printf("[%s] list_agents binding failed: %v", role, err)
			return
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

func (s *Server) seedTaskCredentialBindings() {
	if _, err := s.m.pg.Exec(`UPDATE tools SET schema=schema-'required'
WHERE key='list_task_credentials' AND system AND kind='builtin'
  AND schema->>'type'='object' AND schema->'properties'='{}'::jsonb
  AND schema->'required'='[""]'::jsonb`); err != nil {
		log.Printf("[credentials] no-argument schema migration failed: %v", err)
		return
	}
	const flag = "task_credential_bindings_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	for _, agentKey := range []string{"worker", "pentest"} {
		if err := s.m.pg.AddAgentToToolBinding(agentKey, []string{"save_task_credential", "list_task_credentials"}); err != nil {
			log.Printf("[%s] task-credential default binding failed: %v", agentKey, err)
			return
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

// seedAutoDefaultBindings backfills Auto's default toolset once without
// re-adding tools a user deliberately unbound.
func (s *Server) seedAutoDefaultBindings() {
	const flag = "auto_default_bindings_v3"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	keys := make([]string, 0, len(platformToolKeys)+12)
	for _, t := range s.orchestrationTools() {
		keys = append(keys, t.Name())
	}
	keys = append(keys, platformToolKeys...)
	keys = append(keys, "insert_assets", "add_company_scope", "list_assets")
	if err := s.m.pg.AddAgentToToolBinding("auto", keys); err != nil {
		log.Printf("[auto] default binding failed: %v", err)
		return
	}
	_ = s.m.pg.SetSetting(flag, "true")
}
