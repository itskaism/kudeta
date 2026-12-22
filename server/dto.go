// SPDX-License-Identifier: AGPL-3.0-or-later
// API DTOs: db rows reshaped into the exact frontend contract (web/src/lib/types.ts).

package server

import (
	"encoding/json"
	"net"
	"strconv"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/traffic"
)

// Every handler emits one of these shapes. The db structs plus the frontend
// types are canonical; this file only maps between them, so internal columns
// never leak verbatim.

func i64s(v int64) string { return strconv.FormatInt(v, 10) }

func rfc3339(t time.Time) string { return t.Format(time.RFC3339) }

// rawString keeps raw JSON as text and maps empty/nil to "" for omitempty.
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	return string(raw)
}

// ---- task ----

// TaskDTO is the list/detail task shape. Dates are RFC3339; unix fields feed
// duration calculations; status is derived by the caller.
type TaskDTO struct {
	ID                 string             `json:"id"`
	ExplorationID      int64              `json:"exploration_id"`
	Name               string             `json:"name"`
	CategoryID         *int64             `json:"category_id,omitempty"`
	CategoryName       string             `json:"category_name,omitempty"`
	Pinned             bool               `json:"pinned"`
	PinnedAt           string             `json:"pinned_at,omitempty"`
	Description        string             `json:"description"`
	Goal               string             `json:"goal"`
	Status             string             `json:"status"`
	CreatedAt          string             `json:"created_at"`
	CreatedUnix        int64              `json:"created_unix"`
	CompletedAt        string             `json:"completed_at"`
	CompletedUnix      int64              `json:"completed_unix"`
	LastActivity       int64              `json:"last_activity_unix"`
	Paused             bool               `json:"paused"`
	Queued             bool               `json:"queued"`
	Tokens             TokenTotalDTO      `json:"tokens"`
	GoalsTotal         int                `json:"goals_total"`
	GoalsMet           int                `json:"goals_met"`
	InFlight           int                `json:"in_flight"`
	Findings           FindingSeverityDTO `json:"findings"`
	LLMProfileID       *int64             `json:"llm_profile_id,omitempty"`
	LLMProfileIDs      []int64            `json:"llm_profile_ids"`
	ActiveLLMProfileID *int64             `json:"active_llm_profile_id,omitempty"`
	LLMRotate          bool               `json:"llm_rotate"`
	LLMFailoverState   string             `json:"llm_failover_state"`
	LLMFailoverReason  string             `json:"llm_failover_reason,omitempty"`
	SourceTaskIDs      []string           `json:"source_task_ids"`
	ArchiveBlockedBy   string             `json:"archive_blocked_by_task_id,omitempty"`
	CompanyIDs         []int64            `json:"company_ids"`
	CoverageEnabled    bool               `json:"coverage_enabled"`
	PlanQuietMode      bool               `json:"plan_quiet_mode"`
	CreatedBy          string             `json:"created_by,omitempty"`
}

// FindingSeverityDTO groups a task's finding count by severity.
type FindingSeverityDTO struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

// applyTaskArchiveBlocker stamps the dependent task that blocks archiving.
func applyTaskArchiveBlocker(dto *TaskDTO, blockers map[int64]int64) {
	if dto == nil || len(blockers) == 0 {
		return
	}
	id, err := strconv.ParseInt(dto.ID, 10, 64)
	if err != nil {
		return
	}
	if dependent := blockers[id]; dependent > 0 {
		dto.ArchiveBlockedBy = strconv.FormatInt(dependent, 10)
	}
}

// TokenTotalDTO is a whole-task token aggregate across all agents.
type TokenTotalDTO struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

func tokenTotalDTO(u db.TokenUsage) TokenTotalDTO {
	return TokenTotalDTO{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
}

// taskDTO snapshots the task under its lifecycle/LLM locks and copies the
// slices so later mutation cannot leak into the response.
func taskDTO(t *Task, status string) TaskDTO {
	lifecycle := t.lifecycleSnapshot()
	llmState := t.llmStateSnapshot()
	sources := make([]string, 0, len(lifecycle.SourceTaskIDs))
	for _, id := range lifecycle.SourceTaskIDs {
		sources = append(sources, i64s(id))
	}
	profiles := append(make([]int64, 0, len(llmState.ProfileIDs)), llmState.ProfileIDs...)
	return TaskDTO{
		ID:                 t.ID,
		ExplorationID:      t.ExpID,
		Name:               lifecycle.Name,
		CategoryID:         lifecycle.CategoryID,
		CategoryName:       lifecycle.CategoryName,
		Pinned:             lifecycle.PinnedAt > 0,
		PinnedAt:           completedRFC(lifecycle.PinnedAt),
		Description:        t.Description,
		Goal:               t.Goal,
		Status:             status,
		CreatedAt:          rfc3339(time.Unix(t.CreatedAt, 0)),
		CreatedUnix:        t.CreatedAt,
		CompletedAt:        completedRFC(lifecycle.CompletedAt),
		CompletedUnix:      lifecycle.CompletedAt,
		Paused:             lifecycle.Paused,
		Queued:             lifecycle.Queued,
		LLMProfileID:       llmState.ProfileID,
		LLMProfileIDs:      profiles,
		ActiveLLMProfileID: llmState.ActiveID,
		LLMRotate:          t.LLMRotate,
		LLMFailoverState:   llmState.FailoverState,
		LLMFailoverReason:  llmState.FailoverReason,
		SourceTaskIDs:      sources,
		CompanyIDs:         lifecycle.CompanyIDs,
		CoverageEnabled:    t.CoverageEnabled,
		PlanQuietMode:      t.PlanQuietMode,
		CreatedBy:          t.CreatedBy,
	}
}

// completedRFC renders a unix time as RFC3339, or "" while unset.
func completedRFC(unix int64) string {
	if unix == 0 {
		return ""
	}
	return rfc3339(time.Unix(unix, 0))
}

// ---- traffic ----

type TrafficExchangeDTO struct {
	ID          string `json:"id"`
	TS          string `json:"ts"`
	Host        string `json:"host"`
	Method      string `json:"method"`
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	RespLen     int    `json:"resp_len"`
}

func trafficDTOs(ex []traffic.ExchangeMeta) []TrafficExchangeDTO {
	out := make([]TrafficExchangeDTO, 0, len(ex))
	for _, e := range ex {
		out = append(out, TrafficExchangeDTO{
			ID:          e.ID,
			TS:          rfc3339(time.Unix(e.TS, 0)),
			Host:        e.Host,
			Method:      e.Method,
			URL:         e.URL,
			Status:      e.Status,
			ContentType: e.ContentType,
			RespLen:     e.RespLen,
		})
	}
	return out
}

// ---- exploration nodes, goals, constraints, edges ----

type TaskNodeDTO struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	Payload      string `json:"payload,omitempty"`
	Priority     int    `json:"priority"`
	State        string `json:"state"`
	Origin       string `json:"origin"`
	TS           string `json:"ts"`
	SourceTaskID string `json:"source_task_id,omitempty"`
	Inherited    bool   `json:"inherited,omitempty"`
	DeleteReason string `json:"delete_reason,omitempty"`
}

func taskNodeDTO(n *db.Node) TaskNodeDTO {
	d := TaskNodeDTO{
		ID:           i64s(n.ID),
		Type:         n.Kind,
		Payload:      rawString(n.Payload),
		DeleteReason: n.DeleteReason,
		Priority:     n.Priority,
		State:        n.State,
		Origin:       n.Origin,
		TS:           rfc3339(n.CreatedAt),
		Inherited:    n.Inherited,
	}
	if n.SourceTaskID > 0 {
		d.SourceTaskID = i64s(n.SourceTaskID)
	}
	return d
}

// GoalDTO unpacks a goal node payload for the goal-management card.
type GoalDTO struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	VulnClass string `json:"vulnclass,omitempty"`
	State     string `json:"state"`
	Origin    string `json:"origin,omitempty"`
	TS        string `json:"ts"`
}

func goalDTO(n *db.Node) GoalDTO {
	var p struct {
		Text      string `json:"text"`
		VulnClass string `json:"vulnclass"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return GoalDTO{
		ID:        i64s(n.ID),
		Text:      p.Text,
		VulnClass: p.VulnClass,
		State:     n.State,
		Origin:    n.Origin,
		TS:        rfc3339(n.CreatedAt),
	}
}

func goalDTOs(in []*db.Node) []GoalDTO {
	out := make([]GoalDTO, 0, len(in))
	for _, n := range in {
		out = append(out, goalDTO(n))
	}
	return out
}

// ConstraintDTO is one allow/deny operation constraint.
type ConstraintDTO struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Origin string `json:"origin,omitempty"`
	TS     string `json:"ts,omitempty"`
}

func taskNodeDTOs(in []*db.Node) []TaskNodeDTO {
	out := make([]TaskNodeDTO, 0, len(in))
	for _, n := range in {
		out = append(out, taskNodeDTO(n))
	}
	return out
}

type EdgeDTO struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
	Rel string `json:"rel"`
}

func edgeDTO(e db.Edge) EdgeDTO {
	return EdgeDTO{Src: i64s(e.From), Dst: i64s(e.To), Rel: e.Rel}
}

func edgeDTOs(in []db.Edge) []EdgeDTO {
	out := make([]EdgeDTO, 0, len(in))
	for _, e := range in {
		out = append(out, edgeDTO(e))
	}
	return out
}

// ---- coverage references ----

type CoverageAssetRefDTO struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	State        string `json:"state"`
	Summary      string `json:"summary"`
	SourceTaskID string `json:"source_task_id,omitempty"`
	Inherited    bool   `json:"inherited,omitempty"`
}

func coverageAssetRefDTO(ref db.AssetRef) CoverageAssetRefDTO {
	out := CoverageAssetRefDTO{
		ID: ref.ID, Kind: ref.Kind, State: ref.State, Summary: ref.Summary, Inherited: ref.Inherited,
	}
	if ref.SourceTaskID > 0 {
		out.SourceTaskID = i64s(ref.SourceTaskID)
	}
	return out
}

// ---- findings ----

type FindingDTO struct {
	TrafficCount          int                        `json:"traffic_count"`
	EvidenceVersion       int64                      `json:"evidence_version"`
	ReportEvidenceVersion int64                      `json:"report_evidence_version"`
	ReportStale           bool                       `json:"report_stale"`
	TrafficBindings       []db.FindingTrafficBinding `json:"traffic_bindings,omitempty"`
	VerificationState     string                     `json:"verification_state"`
	VerificationRetestID  string                     `json:"verification_retest_id,omitempty"`
	VerifiedAt            string                     `json:"verified_at,omitempty"`
	VerificationReceipt   json.RawMessage            `json:"verification_receipt,omitempty"`

	ID         string   `json:"id"`
	FindingID  string   `json:"finding_id,omitempty"`
	VulnClass  string   `json:"vulnclass"`
	Name       string   `json:"name,omitempty"`
	Severity   string   `json:"severity"`
	Status     string   `json:"status"`
	CVSSVector string   `json:"cvss_vector,omitempty"`
	CVSSScore  *float64 `json:"cvss_score,omitempty"`
	CWEID      string   `json:"cwe_id,omitempty"`
	Summary    string   `json:"summary"`
	Evidence   string   `json:"evidence"`
	Report     string   `json:"report,omitempty"`

	IntentID        string            `json:"intent_id,omitempty"`
	ParamID         string            `json:"param_id,omitempty"`
	TaskID          string            `json:"task_id,omitempty"`
	TaskDescription string            `json:"task_description,omitempty"`
	SourceTaskID    string            `json:"source_task_id,omitempty"`
	Inherited       bool              `json:"inherited,omitempty"`
	Assets          []FindingAssetDTO `json:"assets,omitempty"`
	TS              string            `json:"ts"`
}

type FindingAssetDTO struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// assetLabel picks the most identifying display field of an asset.
func assetLabel(a *db.Asset) string {
	switch {
	case a.URL != "":
		if a.Method != "" {
			return a.Method + " " + a.URL
		}
		return a.URL
	case a.Domain != "":
		if a.Port != nil && *a.Port > 0 {
			return net.JoinHostPort(a.Domain, strconv.Itoa(*a.Port))
		}
		return a.Domain
	case a.IP != "":
		if a.Port != nil && *a.Port > 0 {
			return net.JoinHostPort(a.IP, strconv.Itoa(*a.Port))
		}
		return a.IP
	case a.AppName != "":
		return a.AppName
	case a.BundleID != "":
		return a.BundleID
	case a.ServiceName != "":
		return a.ServiceName
	case a.RootDomain != "":
		return a.RootDomain
	default:
		return "#" + i64s(a.ID)
	}
}

// findingPayload mirrors the JSON report_finding writes into a node.
type findingPayload struct {
	VulnClass string          `json:"vulnclass"`
	Name      string          `json:"name"`
	Severity  string          `json:"severity"`
	Summary   string          `json:"summary"`
	Evidence  json.RawMessage `json:"evidence"`
}

func findingDTO(n *db.Node) FindingDTO {
	var p findingPayload
	_ = json.Unmarshal(n.Payload, &p)
	d := FindingDTO{
		ID:                i64s(n.ID),
		VulnClass:         p.VulnClass,
		Name:              p.Name,
		Severity:          p.Severity,
		Status:            db.FindingPending,
		VerificationState: db.VerificationLegacy,
		Summary:           p.Summary,
		Evidence:          rawString(p.Evidence),
		TS:                rfc3339(n.CreatedAt),
		Inherited:         n.Inherited,
	}
	if n.SourceTaskID > 0 {
		d.SourceTaskID = i64s(n.SourceTaskID)
	}
	return d
}

func findingDTOsForTask(t *Task, in []*db.Node, meta map[int64]db.FindingMeta, assets map[int64]*db.Asset) []FindingDTO {
	return findingDTOsForOwner(t.ID, t.Description, in, meta, assets)
}

// findingDTOsForOwner stamps owner context and any triage metadata/assets on
// each node-derived finding. Missing metadata leaves the pending default.
func findingDTOsForOwner(taskID, description string, in []*db.Node, meta map[int64]db.FindingMeta, assets map[int64]*db.Asset) []FindingDTO {
	out := make([]FindingDTO, 0, len(in))
	for _, n := range in {
		d := findingDTO(n)
		d.TaskID = taskID
		d.TaskDescription = description
		if m, ok := meta[n.ID]; ok {
			d.FindingID = i64s(m.ID)
			d.Status = m.Status
			d.TrafficCount = m.TrafficCount
			d.VerificationState = m.VerificationState
			d.Assets = findingAssetDTOs(m.AssetIDs, assets)
			d.CVSSVector = m.CVSSVector
			if m.CVSSScore != nil {
				score := *m.CVSSScore
				d.CVSSScore = &score
			}
			d.CWEID = m.CWEID
		}
		out = append(out, d)
	}
	return out
}

// findingAssetDTOs resolves anchored ids and drops deleted assets.
func findingAssetDTOs(ids []int64, assets map[int64]*db.Asset) []FindingAssetDTO {
	var out []FindingAssetDTO
	for _, aid := range ids {
		if a := assets[aid]; a != nil {
			out = append(out, FindingAssetDTO{ID: i64s(a.ID), Type: a.Type, Label: assetLabel(a)})
		}
	}
	return out
}

func nzVerification(v string) string {
	if v == "" {
		return db.VerificationLegacy
	}
	return v
}

// findingFromDB maps a standalone finding row; an empty status defaults to
// pending and a missing task leaves the owner fields empty.
func findingFromDB(f *db.DBFinding, assets map[int64]*db.Asset) FindingDTO {
	status := f.Status
	if status == "" {
		status = db.FindingPending
	}
	d := FindingDTO{
		ID:                    i64s(f.ID),
		FindingID:             i64s(f.ID),
		TrafficCount:          f.TrafficCount,
		EvidenceVersion:       f.EvidenceVersion,
		ReportEvidenceVersion: f.ReportEvidenceVersion,
		ReportStale:           f.Report != "" && f.EvidenceVersion != f.ReportEvidenceVersion,
		TrafficBindings:       f.TrafficBindings,
		VerificationState:     nzVerification(f.VerificationState),
		VerificationReceipt:   f.VerificationReceipt,
		VulnClass:             f.VulnClass,
		Name:                  f.Name,
		Severity:              f.Severity,
		Status:                status,
		CVSSVector:            f.CVSSVector,
		CWEID:                 f.CWEID,
		Summary:               f.Summary,
		Evidence:              f.Evidence,
		Report:                f.Report,
		TS:                    rfc3339(f.CreatedAt),
		Assets:                findingAssetDTOs(f.AssetIDs, assets),
	}
	if f.CVSSScore != nil {
		score := *f.CVSSScore
		d.CVSSScore = &score
	}
	if f.VerificationRetestID != nil {
		d.VerificationRetestID = i64s(*f.VerificationRetestID)
	}
	if f.VerifiedAt != nil {
		d.VerifiedAt = rfc3339(*f.VerifiedAt)
	}
	if f.TaskID != nil {
		d.TaskID = i64s(*f.TaskID)
		d.TaskDescription = f.TaskDescription
	}
	return d
}

// ---- activity ----

type ActivityDTO struct {
	Seq              int64           `json:"seq"`
	IntentID         string          `json:"intent_id,omitempty"`
	Worker           string          `json:"worker"`
	TS               string          `json:"ts"`
	Kind             string          `json:"kind"`
	Tool             string          `json:"tool,omitempty"`
	ToolUseID        string          `json:"tool_use_id,omitempty"`
	IsError          bool            `json:"is_error"`
	Summary          string          `json:"summary"`
	Detail           string          `json:"detail,omitempty"`
	Metadata         json.RawMessage `json:"metadata,omitempty"`
	SourceTaskID     string          `json:"source_task_id,omitempty"`
	Inherited        bool            `json:"inherited,omitempty"`
	MainSeg          *int            `json:"main_seg,omitempty"`
	InputTokens      *int            `json:"input_tokens,omitempty"`
	OutputTokens     *int            `json:"output_tokens,omitempty"`
	CacheReadTokens  *int            `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int            `json:"cache_write_tokens,omitempty"`
}

func activityDTO(a db.Activity) ActivityDTO {
	var intent string
	if a.NodeID != nil {
		intent = i64s(*a.NodeID)
	}
	d := ActivityDTO{
		Seq:              a.ID,
		IntentID:         intent,
		Worker:           a.Worker,
		TS:               rfc3339(a.CreatedAt),
		Kind:             a.Kind,
		Tool:             a.Tool,
		ToolUseID:        a.ToolUseID,
		IsError:          a.IsError,
		Summary:          a.Summary,
		Detail:           a.Detail,
		Metadata:         a.Metadata,
		InputTokens:      a.InputTokens,
		OutputTokens:     a.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens,
		MainSeg:          a.MainSeg,
		Inherited:        a.Inherited,
	}
	if a.SourceTaskID > 0 {
		d.SourceTaskID = i64s(a.SourceTaskID)
	}
	return d
}

func activityDTOs(in []db.Activity) []ActivityDTO {
	out := make([]ActivityDTO, 0, len(in))
	for _, a := range in {
		out = append(out, activityDTO(a))
	}
	return out
}

// ---- agents ----

type AgentDTO struct {
	ID                 string `json:"id"`
	Key                string `json:"key"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	Role               string `json:"role"`
	Builtin            bool   `json:"builtin"`
	Enabled            bool   `json:"enabled"`
	MaxTurns           int    `json:"max_turns"`
	RunSecs            int    `json:"run_seconds"`
	WebSearch          bool   `json:"web_search"`
	InteractiveShell   bool   `json:"interactive_shell"`
	LLMProfileID       *int64 `json:"llm_profile_id"`
	TriggerRunMode     string `json:"trigger_run_mode"`
	TriggerMergeMode   string `json:"trigger_merge_mode"`
	TriggerMaxParallel int    `json:"trigger_max_parallel"`
	McpCount           int    `json:"mcp_count"`
	SkillCount         int    `json:"skill_count"`
	ToolCount          int    `json:"tool_count"`
}

func agentDTO(a *db.Agent) AgentDTO {
	return AgentDTO{
		ID:                 i64s(a.ID),
		Key:                a.Key,
		Name:               a.Name,
		Description:        a.Description,
		Role:               a.Role,
		Builtin:            a.Builtin,
		Enabled:            a.Enabled,
		MaxTurns:           a.MaxTurns,
		RunSecs:            a.RunSecs,
		WebSearch:          a.WebSearch,
		InteractiveShell:   a.InteractiveShell,
		LLMProfileID:       a.LLMProfileID,
		TriggerRunMode:     a.TriggerRunMode,
		TriggerMergeMode:   a.TriggerMergeMode,
		TriggerMaxParallel: a.TriggerMaxParallel,
	}
}

func agentDTOs(in []*db.Agent) []AgentDTO {
	out := make([]AgentDTO, 0, len(in))
	for _, a := range in {
		out = append(out, agentDTO(a))
	}
	return out
}

// ---- LLM profiles ----

// LLMProfileDTO never carries a key, only the hint (and the edit path adds it).
type LLMProfileDTO struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	Format           string           `json:"format"`
	BaseURL          string           `json:"base_url,omitempty"`
	Proxy            string           `json:"proxy,omitempty"`
	Model            string           `json:"model"`
	APIKeyHint       string           `json:"api_key_hint,omitempty"`
	RatePerSecond    float64          `json:"rate_per_second"`
	RatePerMinute    float64          `json:"rate_per_minute"`
	MaxConcurrency   int              `json:"max_concurrency"`
	ContextWindowK   int              `json:"context_window_k"`
	ThinkingType     string           `json:"thinking_type"`
	ReasoningEffort  string           `json:"reasoning_effort"`
	IsDefault        bool             `json:"is_default"`
	Priority         int              `json:"priority"`
	PoolExclude      bool             `json:"pool_exclude"`
	Streaming        bool             `json:"streaming"`
	MaxTokens        int              `json:"max_tokens"`
	MaxTokensField   string           `json:"max_tokens_field"`
	SessionHeaderKey string           `json:"session_header_key"`
	Retry            db.RetryOverride `json:"retry"`
	OAuthProvider    string           `json:"oauth_provider,omitempty"`
	OAuthAuthMode    string           `json:"oauth_auth_mode,omitempty"`
	OAuthEmail       string           `json:"oauth_email,omitempty"`
	OAuthAccountID   string           `json:"oauth_account_id,omitempty"`
	OAuthExpiresAt   string           `json:"oauth_expires_at,omitempty"`
	OAuthRefreshable bool             `json:"oauth_refreshable,omitempty"`
}

func llmProfileDTO(p *db.LLMProfile) LLMProfileDTO {
	var oauthExpires string
	if p.OAuthExpiresAt != nil && !p.OAuthExpiresAt.IsZero() {
		oauthExpires = p.OAuthExpiresAt.UTC().Format(time.RFC3339)
	}
	return LLMProfileDTO{
		ID:               i64s(p.ID),
		Name:             p.Name,
		Format:           p.Format,
		BaseURL:          p.BaseURL,
		Proxy:            p.Proxy,
		Model:            p.Model,
		APIKeyHint:       p.APIKeyHint,
		RatePerSecond:    p.RatePerSecond,
		RatePerMinute:    p.RatePerMinute,
		MaxConcurrency:   p.MaxConcurrency,
		ContextWindowK:   p.ContextWindowK,
		ThinkingType:     p.ThinkingType,
		ReasoningEffort:  p.ReasoningEffort,
		IsDefault:        p.IsDefault,
		Priority:         p.Priority,
		PoolExclude:      p.PoolExclude,
		Streaming:        p.Streaming,
		MaxTokens:        p.MaxTokens,
		MaxTokensField:   p.MaxTokensField,
		SessionHeaderKey: p.SessionHeaderKey,
		Retry:            p.Retry,
		OAuthProvider:    p.OAuthProvider,
		OAuthAuthMode:    p.OAuthAuthMode,
		OAuthEmail:       p.OAuthEmail,
		OAuthAccountID:   p.OAuthAccountID,
		OAuthExpiresAt:   oauthExpires,
		OAuthRefreshable: p.OAuthRefreshable,
	}
}


func llmProfileDTOs(in []*db.LLMProfile) []LLMProfileDTO {
	out := make([]LLMProfileDTO, 0, len(in))
	for _, p := range in {
		out = append(out, llmProfileDTO(p))
	}
	return out
}

// idStrings renders visibility ids as strings.
func idStrings(in []int64) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		out = append(out, i64s(v))
	}
	return out
}
