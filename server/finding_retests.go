// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/evidence"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/traffic"
)

const maxRetestNotesRunes = 4000

var retestToolKeys = []string{"get_finding_retest_context", "list_retest_traffic", "get_retest_traffic", "record_finding_retest_result"}

// maxRetestBody bounds one captured body returned to the retester model.
const maxRetestBody = 64 << 10

func (s *Server) retestForContext(ctx context.Context) (*db.FindingRetest, error) {
	retest, err := s.m.pg.FindingRetestForConversation(ctx, intercept.ConvIDFromContext(ctx))
	if err != nil {
		return nil, err
	}
	if retest == nil {
		return nil, errors.New("the current session is not associated with a retest record; start a retest from the finding details")
	}
	return retest, nil
}

func retestAssertionSchema() map[string]any {
	header := func() map[string]any {
		return objSchema(map[string]any{
			"name":  strParam("response header name (case-insensitive)"),
			"value": strParam("optional case-insensitive substring of the header value; omit to require presence"),
		}, "name")
	}
	statuses := func(desc string) map[string]any {
		return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "integer"}}
	}
	needles := func(desc string) map[string]any {
		return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "string"}}
	}
	return objSchema(map[string]any{
		"status":              statuses("response status must equal one of these codes"),
		"status_not":          statuses("response status must not equal any of these codes"),
		"body_contains":       needles("case-insensitive substrings that must appear in the captured response body"),
		"body_not_contains":   needles("case-insensitive substrings that must be absent from the captured response body"),
		"header_contains":     map[string]any{"type": "array", "items": header()},
		"header_not_contains": map[string]any{"type": "array", "items": header()},
	})
}

func retestRefsSchema(desc string) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": objSchema(map[string]any{
		"traffic_id": strParam("real traffic id returned by list_retest_traffic"),
		"assertions": retestAssertionSchema(),
	}, "traffic_id", "assertions")}
}

// listActiveFindingRetests feeds the poller on the findings list with the
// compact pending/running rows only; bodies and reports are not included.
func (s *Server) listActiveFindingRetests(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	items, err := pg.ListActiveFindingRetests(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"retests": items})
}

func (s *Server) listFindingRetests(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	finding, err := pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if finding == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	items, err := pg.ListFindingRetests(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"retests": items})
}

// startFindingRetest starts (or rejoins) the single active retest of a finding.
// A duplicate request while one is pending/running returns it with 200.
func (s *Server) startFindingRetest(w http.ResponseWriter, r *http.Request) {
	if s.rejectIfEmergencyStopped(w) {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	var req struct {
		Notes string `json:"notes"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	req.Notes = strings.TrimSpace(req.Notes)
	if utf8.RuneCountInString(req.Notes) > maxRetestNotesRunes {
		writeErr(w, 400, errFindingRetestNotesTooLong)
		return
	}
	finding, err := pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if finding == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	if err := s.retestReady(); err != nil {
		code := 409
		if errors.Is(err, errRetestChatUnavailable) {
			code = 503
		}
		writeErr(w, code, err.Error())
		return
	}
	retest, conversation, created, err := pg.CreateFindingRetest(r.Context(), id, req.Notes)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "finding not found")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if created || retest.Status == "pending" || (retest.Status == "running" && retest.Origin == "manual") {
		switch {
		case retest.Origin == "auto":
			// A queued automatic retest enters the run through the pump only, so
			// the manual click and the pump cannot both launch the same row:
			// the DB claim is the single owner.
			go s.pumpAutoRetests()
		case retest.Status == "running":
			// A running row with an idle conversation lost its runner (for
			// example a failed finalization). The resumed run must own its
			// terminal seal; if a concurrent duplicate wins the busy claim, the
			// same marker lets its runner own the seal instead.
			retestOwned.Store(retest.ID, struct{}{})
			s.launchRetest(retest, conversation)
		default:
			s.launchRetest(retest, conversation)
		}
	}
	code := http.StatusOK
	if created {
		code = http.StatusAccepted
	}
	writeJSON(w, code, map[string]any{"retest": retest, "created": created})
}

var errRetestChatUnavailable = errors.New("retest model is unavailable")

// retestReady checks the operator configuration the manual and automatic paths
// share. It reads the current profile through resolveChatAgent, never an
// alternate provider.
func (s *Server) retestReady() error {
	pg := s.m.pg
	retester, err := pg.GetAgentByKey(db.FindingRetestAgentKey)
	if err != nil {
		return err
	}
	if retester == nil || !retester.Enabled {
		return errors.New(errFindingRetestAgentMissing)
	}
	for _, key := range retestToolKeys {
		tool, err := pg.GetTool(key)
		if err != nil {
			return err
		}
		if tool == nil || !tool.Enabled || !slices.Contains(tool.Agents, retester.Key) {
			return errors.New(errFindingRetestToolRequired + key)
		}
	}
	if s.resolveChatAgent(&db.Conversation{AgentKey: retester.Key}) == nil {
		return fmt.Errorf("%w: %s", errRetestChatUnavailable, s.chatUnavailableReason())
	}
	if s.ctx.Err() != nil {
		return errors.New(errFindingRetestServiceStopping)
	}
	return nil
}

const (
	settingFindingRetestAuto = "finding_retest_auto"
	maxConcurrentAutoRetests = 2
)

var (
	retestPumpMu sync.Mutex
	retestOwned  sync.Map // retest id claimed by this process's launcher, consumed by its runner
)

func (s *Server) findingRetestsEnabled() bool {
	return s != nil && s.m != nil && s.m.pg != nil && s.m.pg.GetBool(settingFindingRetestAuto, true)
}

// autoQueueFindingRetest durably queues exactly one retest for a fresh candidate
// when the operator enabled automatic verification. Queueing and launching are
// separate: pending rows wait for a bounded run slot.
func (s *Server) autoQueueFindingRetest(recorded *db.RecordedFinding) {
	if recorded == nil || recorded.FindingID <= 0 || s.m == nil || s.m.pg == nil || s.ctx.Err() != nil {
		return
	}
	findingID := recorded.FindingID
	if !s.findingRetestsEnabled() {
		recorded.AutoRetest = "disabled"
		return
	}
	finding, err := s.m.pg.GetFinding(findingID)
	if err != nil || finding == nil || finding.TaskID == nil || *finding.TaskID <= 0 {
		recorded.AutoRetest = "skipped:unassigned finding"
		return
	}
	if finding.VerificationState != "" && finding.VerificationState != db.VerificationCandidate && finding.VerificationState != db.VerificationLegacy {
		return
	}
	if err := s.retestReady(); err != nil {
		log.Printf("[retest] auto queue finding %d skipped: %v", findingID, err)
		recorded.AutoRetest = "skipped:" + err.Error()
		return
	}
	_, _, created, err := s.m.pg.CreateAutoFindingRetest(context.Background(), findingID)
	if err != nil {
		log.Printf("[retest] auto queue finding %d: %v", findingID, err)
		recorded.AutoRetest = "skipped:" + err.Error()
		return
	}
	if created {
		recorded.AutoRetest = "queued"
		go s.pumpAutoRetests()
		return
	}
	recorded.AutoRetest = "already-active"
}

// pumpAutoRetests atomically claims pending automatic retests (DB reservation
// counts as running) and launches them, re-checking the operator/role config so
// a disabled role leaves work queued instead of burning a failed run.
func (s *Server) pumpAutoRetests() {
	if guard.GlobalToolFreeze().Active || s.m == nil || s.m.pg == nil || s.ctx.Err() != nil {
		return
	}
	retestPumpMu.Lock()
	defer retestPumpMu.Unlock()
	for {
		if err := s.retestReady(); err != nil {
			return
		}
		retest, err := s.m.pg.ClaimPendingAutoRetest(s.ctx, maxConcurrentAutoRetests)
		if err != nil || retest == nil {
			return
		}
		var conversation *db.Conversation
		if retest.ConversationID != nil {
			conversation, _ = s.m.pg.GetConversation(*retest.ConversationID)
		}
		if conversation == nil || conversation.AgentKey != db.FindingRetestAgentKey {
			s.finishRetest(retest.ID, "failed", "retest conversation is unavailable")
			continue
		}
		retestOwned.Store(retest.ID, struct{}{})
		if !s.launchRetest(retest, conversation) {
			retestOwned.Delete(retest.ID)
			s.finishRetest(retest.ID, "failed", "retest conversation was already busy")
		}
	}
}

// launchRetest claims the conversation busy and starts the durable run. The
// claim is atomic, so a manual click and the pump cannot double-run one retest.
// The caller checks the cap for automatic runs.
func (s *Server) launchRetest(retest *db.FindingRetest, conversation *db.Conversation) bool {
	if guard.GlobalToolFreeze().Active || retest == nil || conversation == nil {
		return false
	}
	busyKey := s.convBusyKey(conversation.ID)
	s.chatMu.Lock()
	if s.chatBusy[busyKey] {
		s.chatMu.Unlock()
		return false
	}
	s.chatBusy[busyKey] = true
	s.chatMu.Unlock()
	s.runConversation(conversation, retest.InitialMessage(), busyKey)
	return true
}

// findingRetestTools exposes the session-bound tools. The conversation id comes
// from server-owned context, so a tool call cannot retarget the result.
func (s *Server) findingRetestTools() []actool.CoreTool {
	return []actool.CoreTool{
		roTool("get_finding_retest_context", "Read the vulnerability evidence snapshot, retest status, supplementary notes, current task constraints, and any staged verification receipt associated with the current retest session. No parameters; only the current session can be read.",
			objSchema(map[string]any{}), func(ctx context.Context, _ json.RawMessage) (actool.Result, error) {
				retest, err := s.retestForContext(ctx)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				var constraints []db.Constraint
				finding, err := s.m.pg.GetFinding(retest.FindingID)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if finding == nil {
					return actool.Errorf("the retested finding no longer exists"), nil
				}
				if finding.TaskID != nil {
					if task, ok := s.m.Task(strconv.FormatInt(*finding.TaskID, 10)); ok {
						constraints, err = task.Store.ListConstraints()
						if err != nil {
							return actool.Errorf(err.Error()), nil
						}
					}
				}
				return jsonResult(map[string]any{
					"retest": retest, "finding": finding, "current_constraints": constraints,
					"verification_state":   finding.VerificationState,
					"verification_receipt": finding.VerificationReceipt,
					"verification_scope":   "agent verdict bound to fresh gateway observations and explicit HTTP assertions; not universal vulnerability truth — read the receipt",
					"assertion_boundary":   "machine checks only: status/status_not, response header presence/value, and case-insensitive response body substring/absence over the captured bytes; negative body/header assertions require an untruncated response",
				})
			}),
		roTool("list_retest_traffic", "List HTTP exchanges the engagement gateway actually captured during the current retest run, oldest first. These ids are the only ids accepted as proof/baseline. Model prose or worker traffic from another run is not accepted. Returns metadata plus request/response SHA-256 hashes; use get_retest_traffic to read one body.",
			objSchema(map[string]any{"limit": map[string]any{"type": "integer", "description": "1-50, default 50"}}), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				retest, err := s.retestForContext(ctx)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if s.m.traffic == nil {
					return actool.Errorf("traffic recording store unavailable"), nil
				}
				var args struct {
					Limit int `json:"limit"`
				}
				_ = json.Unmarshal(in, &args)
				since := time.Time{}
				if retest.StartedAt != nil {
					since = *retest.StartedAt
				}
				items, err := s.m.traffic.ObservedExchanges(ctx, retest.ID, since, args.Limit)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{"retest_id": retest.ID, "started_at": retest.StartedAt, "traffic": items})
			}),
		roTool("get_retest_traffic", "Read one exchange captured by the current retest: request/response heads and up to 64 KiB of each body. `capture_truncated`/`capture_response_truncated` report the stored capture limit; `view_*_truncated` report only the 64 KiB view. The id must belong to this retest. Verify here that the response really shows the behavior before choosing it as proof or baseline.",
			objSchema(map[string]any{"traffic_id": strParam("id returned by list_retest_traffic")}, "traffic_id"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				retest, err := s.retestForContext(ctx)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				if s.m.traffic == nil {
					return actool.Errorf("traffic recording store unavailable"), nil
				}
				var args struct {
					TrafficID string `json:"traffic_id"`
				}
				if err := json.Unmarshal(in, &args); err != nil || strings.TrimSpace(args.TrafficID) == "" {
					return actool.Errorf("traffic_id is required"), nil
				}
				meta, err := s.m.traffic.ObservedExchange(ctx, retest.ID, args.TrafficID)
				if err != nil {
					return actool.Errorf(fmt.Sprintf("traffic %s does not belong to this retest: %v", args.TrafficID, err)), nil
				}
				out := map[string]any{
					"meta": meta, "capture_truncated": meta.CaptureTruncated,
					"capture_response_truncated": meta.ResponseTruncated,
				}
				err = s.m.traffic.ReadEvidence(ctx, []string{args.TrafficID}, func(e trafficEvidenceView) error {
					out["request_head"], out["response_head"] = e.ReqHead, e.RespHead
					out["request_body"], out["view_request_truncated"] = readRetestBody(e.Request)
					out["response_body"], out["view_response_truncated"] = readRetestBody(e.Response)
					return nil
				})
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(out)
			}),
		wrTool("record_finding_retest_result", "Save the single conclusion for the current retest session. A reproduced/fixed verdict is rejected without DISTINCT fresh proof_refs and healthy baseline_refs captured by THIS retest that satisfy explicit response assertions. The baseline must be 2xx/3xx on the same method+path (legitimate-actor control); an expired-session 401 is not a control. fixed additionally needs a negative assertion on the proof proving the original trigger no longer occurs. Assertions are limited to status/status_not, header presence/value and case-insensitive body substring/absence; they do not prove arbitrary vulnerability semantics. Negative body/header assertions are rejected on a truncated response capture. On successful completion, a valid receipt sets only verification_state (reproduced/fixed); human triage is never overwritten. inconclusive/stopped/failed never promote.",
			objSchema(map[string]any{
				"verdict":       map[string]any{"type": "string", "enum": []string{"reproduced", "fixed", "inconclusive"}},
				"summary":       strParam("short conclusion of this retest"),
				"evidence":      strParam("Markdown: actual steps, observations, assertion basis; when unconfirmable, what was checked and what blocked it"),
				"proof_refs":    retestRefsSchema("fresh exchanges from this retest proving the verdict; for fixed they must carry a negative assertion"),
				"baseline_refs": retestRefsSchema("distinct healthy 2xx/3xx legitimate control from this retest, same method+path; required for reproduced and fixed"),
			}, "verdict", "summary", "evidence"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				var args struct {
					Verdict   string `json:"verdict"`
					Summary   string `json:"summary"`
					Evidence  string `json:"evidence"`
					ProofRefs []struct {
						TrafficID  string              `json:"traffic_id"`
						Assertions db.RetestAssertions `json:"assertions"`
					} `json:"proof_refs"`
					BaselineRefs []struct {
						TrafficID  string              `json:"traffic_id"`
						Assertions db.RetestAssertions `json:"assertions"`
					} `json:"baseline_refs"`
				}
				if err := json.Unmarshal(in, &args); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				convID := intercept.ConvIDFromContext(ctx)
				proof := make([]evidence.RetestRefInput, 0, len(args.ProofRefs))
				for _, ref := range args.ProofRefs {
					proof = append(proof, evidence.RetestRefInput{TrafficID: ref.TrafficID, Assertions: ref.Assertions})
				}
				baseline := make([]evidence.RetestRefInput, 0, len(args.BaselineRefs))
				for _, ref := range args.BaselineRefs {
					baseline = append(baseline, evidence.RetestRefInput{TrafficID: ref.TrafficID, Assertions: ref.Assertions})
				}
				if err := s.evidenceStore().RecordRetestResult(ctx, convID, args.Verdict, args.Summary, args.Evidence, proof, baseline); err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(map[string]any{
					"saved": true, "verdict": args.Verdict, "proof": len(proof), "baseline": len(baseline),
					"note": "receipt-bound verification becomes final only after this run completes; it proves the checked HTTP assertions, not universal vulnerability truth",
				})
			}),
	}
}

// toolRetestListTaskCredentials exposes the owning task's stored test accounts
// strictly inside an active retest session so retesters can check credentials
// when a baseline returns 401/403 without leaking credentials across tasks.
func (s *Server) toolRetestListTaskCredentials() actool.CoreTool {
	return roTool("list_task_credentials",
		"List the test accounts stored for the finding's owning task (user-declared aliases plus accounts recorded during the task). Call this once if a baseline returns HTTP 401/403 due to missing credentials; never guess credentials.",
		objSchema(map[string]any{}),
		func(ctx context.Context, _ json.RawMessage) (actool.Result, error) {
			retest, err := s.retestForContext(ctx)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			finding, err := s.m.pg.GetFinding(retest.FindingID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if finding == nil {
				return actool.Errorf("the retested finding no longer exists"), nil
			}
			if finding.TaskID == nil || *finding.TaskID <= 0 {
				return jsonResult(map[string]any{"credentials": []db.TaskCredential{}})
			}
			taskID := *finding.TaskID
			var list []db.TaskCredential
			if task, ok := s.m.Task(strconv.FormatInt(taskID, 10)); ok && task != nil && task.Store != nil {
				list, err = task.Store.TaskCredentials(taskID)
			} else {
				list, err = s.m.pg.TaskCredentials(taskID)
			}
			if err != nil {
				return actool.Errorf("list_task_credentials failed: " + err.Error()), nil
			}
			if list == nil {
				list = []db.TaskCredential{}
			}
			return jsonResult(map[string]any{"task_id": taskID, "credentials": list})
		})
}

// trafficEvidenceView aliases the traffic callback type without importing it
// into every branch (the package name is already used by the field).
type trafficEvidenceView = traffic.EvidenceExchange

func readRetestBody(r io.Reader) (string, bool) {
	if r == nil {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(r, maxRetestBody+1))
	if err != nil {
		return "", false
	}
	if len(b) > maxRetestBody {
		return string(b[:maxRetestBody]), true
	}
	return string(b), false
}

// seedFindingRetester creates the editable retester agent exactly once. It is
// seeded without a discovery trigger; later user edits or deletion survive.
func (s *Server) seedFindingRetester() error {
	if err := s.seedFindingRetesterTools(); err != nil {
		return err
	}
	return s.runFindingRetesterMigrations()
}

func (s *Server) seedFindingRetesterTools() error {
	for _, tool := range s.findingRetestTools() {
		schema, _ := json.Marshal(tool.InputSchema())
		bindings, _ := json.Marshal([]string{db.FindingRetestAgentKey})
		if err := s.m.pg.SeedTool(tool.Name(), tool.Description(), schema, bindings); err != nil {
			return err
		}
	}
	return s.m.pg.AddAgentToToolBinding(db.FindingRetestAgentKey,
		[]string{"list_retest_traffic", "get_retest_traffic"})
}

func (s *Server) runFindingRetesterMigrations() error {
	if err := s.syncRetestToolDefinitions(); err != nil {
		log.Printf("[retest] sync tool definitions: %v", err)
	}
	if err := s.syncRetesterPrompt(); err != nil {
		log.Printf("[retest] sync prompt: %v", err)
	}
	if err := s.ensureFindingRetesterAgent(); err != nil {
		return err
	}
	s.reseedRetesterPrompt()
	if err := s.seedRetesterCredentialBinding(); err != nil {
		log.Printf("[retest] seed credential binding: %v", err)
	}
	return nil
}

func (s *Server) ensureFindingRetesterAgent() error {
	const flag = "finding_retester_seed_v1"
	tx, err := s.m.pg.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize the migration across concurrently starting servers.
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(7337741010)`); err != nil {
		return err
	}
	var done string
	err = tx.QueryRow(`SELECT value FROM settings WHERE key=$1`, flag).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if done == "true" {
		return nil
	}
	var agentID int64
	err = tx.QueryRow(`INSERT INTO agents(key,name,description,role,builtin,enabled,max_turns)
	VALUES ($1,'Vulnerability Retest','Started manually from finding details; reads the original evidence and saves an independent retest conclusion.','assistant',false,true,$2)
	ON CONFLICT (key) DO NOTHING RETURNING id`, db.FindingRetestAgentKey, db.DefaultBuiltinMaxTurns[db.FindingRetestAgentKey]).Scan(&agentID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if agentID > 0 {
		var promptID int64
		if err = tx.QueryRow(`INSERT INTO agent_prompts(agent_id,version,template_text,note,updated_by)
		VALUES ($1,1,$2,'built-in default','system') RETURNING id`, agentID, agent.RetesterDefaultPrompt).Scan(&promptID); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE agents SET current_prompt_id=$1 WHERE id=$2`, promptID, agentID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO settings(key,value) VALUES ($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, flag); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) reseedRetesterPrompt() {
	s.reseedPromptDefault("retester_prompt_wave5_6_v3", db.FindingRetestAgentKey, "Wave 5/6 6-turn retester contract")
}

func (s *Server) seedRetesterCredentialBinding() error {
	const flag = "retester_task_credentials_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return nil
	}
	if row, err := s.m.pg.GetTool("list_task_credentials"); err != nil || row == nil {
		return err
	}
	if err := s.m.pg.AddAgentToToolBinding(db.FindingRetestAgentKey, []string{"list_task_credentials"}); err != nil {
		return err
	}
	return s.m.pg.SetSetting(flag, "true")
}

// syncRetestToolDefinitions upgrades the shipped schemas once. A later user
// edit survives because the version flag is only set after the write.
func (s *Server) syncRetestToolDefinitions() error {
	const flag = "finding_retest_tools_v2_evidence"
	if value, _, _ := s.m.pg.GetSetting(flag); value == "true" {
		return nil
	}
	for _, tool := range s.findingRetestTools() {
		schema, _ := json.Marshal(tool.InputSchema())
		if _, err := s.m.pg.Exec(`UPDATE tools SET description=$2,schema=$3::jsonb,updated_at=now()
WHERE key=$1 AND system`, tool.Name(), tool.Description(), string(schema)); err != nil {
			return err
		}
	}
	return s.m.pg.SetSetting(flag, "true")
}

// syncRetesterPrompt replaces only an untouched V1 prompt so user edits survive.
func (s *Server) syncRetesterPrompt() error {
	const flag = "finding_retester_prompt_v2_evidence"
	if value, _, _ := s.m.pg.GetSetting(flag); value == "true" {
		return nil
	}
	if _, err := s.m.pg.Exec(`UPDATE agent_prompts p SET template_text=$2,note='built-in default'
FROM agents a WHERE a.current_prompt_id=p.id AND a.key=$1 AND p.template_text=$3`,
		db.FindingRetestAgentKey, agent.RetesterDefaultPrompt, agent.RetesterDefaultPromptV1); err != nil {
		return err
	}
	return s.m.pg.SetSetting(flag, "true")
}

// finishRetest records a terminal state. A failure is logged and surfaced to
// the conversation runner rather than replaced by an invented result.
func (s *Server) finishRetest(id int64, status, reason string) {
	retestOwned.Delete(id)
	if err := s.m.pg.FinishFindingRetest(id, status, reason); err != nil {
		log.Printf("[retest %d] finish: %v", id, err)
		return
	}
	s.maybeRefreshReporterAfterRetest(id)
}

func retestReporterRefreshKey(retestID int64) string {
	return fmt.Sprintf("retest_reporter_refresh_%d", retestID)
}

// maybeRefreshReporterAfterRetest enqueues a single post-retest reporter run
// when a retest seals with a terminal verdict (reproduced, fixed, or
// inconclusive), the reporter agent and trigger are enabled, and no refresh for
// this retest has been queued or already written to the report.
func (s *Server) maybeRefreshReporterAfterRetest(retestID int64) bool {
	if s == nil || s.m == nil || s.m.pg == nil || s.ctx == nil || s.ctx.Err() != nil {
		return false
	}
	if s.resolveChatAgent(&db.Conversation{AgentKey: "reporter"}) == nil {
		return false
	}
	retest, err := s.m.pg.GetFindingRetest(retestID)
	if err != nil || retest == nil || retest.Status != "completed" {
		return false
	}
	switch retest.Verdict {
	case "reproduced", "fixed", "inconclusive":
	default:
		return false
	}
	finding, err := s.m.pg.GetFinding(retest.FindingID)
	if err != nil || finding == nil || finding.TaskID == nil || *finding.TaskID <= 0 || finding.NodeID == nil || *finding.NodeID <= 0 {
		return false
	}
	switch finding.VerificationState {
	case db.VerificationReproduced, db.VerificationFixed, db.VerificationInconclusive:
	default:
		return false
	}
	reporter, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil || reporter == nil || !reporter.Enabled {
		return false
	}
	triggers, err := s.m.pg.ListTriggersFor("reporter")
	if err != nil {
		return false
	}
	hasEnabledTrigger := false
	for _, tr := range triggers {
		if tr.Enabled {
			hasEnabledTrigger = true
			break
		}
	}
	if !hasEnabledTrigger {
		return false
	}
	retestTag := fmt.Sprintf("retest #%d", retest.ID)
	if finding.Report != "" && strings.Contains(strings.ToLower(finding.Report), retestTag) {
		return false
	}
	// Atomic one-shot gate prevents duplicate runs and guarantees post-retest
	// refresh cannot loop across retries or restarts.
	inserted, err := s.m.pg.InsertSettingIfAbsent(retestReporterRefreshKey(retest.ID), "queued")
	if err != nil || !inserted {
		return false
	}

	taskDesc := finding.TaskDescription
	taskGoal := ""
	if live, ok := s.m.Task(strconv.FormatInt(*finding.TaskID, 10)); ok && live != nil {
		if taskDesc == "" {
			taskDesc = live.Description
		}
		taskGoal = live.Goal
	} else if row, err := s.m.pg.GetTask(*finding.TaskID); err == nil && row != nil {
		if taskDesc == "" {
			taskDesc = row.Description
		}
		taskGoal = row.Goal
	}

	title := fmt.Sprintf("Post-retest report · finding#%d · %s", finding.ID, retest.Verdict)
	msg := reporterPostRetestMessage(finding, retest)
	s.StartTriggeredRun("reporter", title, msg, *finding.TaskID, false, taskDesc, taskGoal)
	return true
}
