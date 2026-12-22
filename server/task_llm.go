// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmpool"
	"github.com/itskaism/kudeta/llmrec"
)

// Task LLM routing.
//
// A task role reaches its endpoint through one of three levels, in order: an
// explicit Agent binding, the task's own profile chain, or the global active
// configuration. The chain is a failover list: a quota-exhausted profile moves
// the cursor to the next ready entry, and a profile that keeps failing ordinary
// calls is treated the same way after a short streak. Every move is persisted
// with a revision so a racing task cannot move the cursor backwards.
//
// Streaming may only replay a request before the first output event reaches
// the caller; afterwards the error is reported so tool side effects cannot run
// twice. Non-streaming calls are atomic and may always be replayed.

type taskAgentBundle struct {
	runtime          *taskLLMRuntime
	plannerRuntime   *taskLLMRuntime
	workerRuntime    *taskLLMRuntime
	mainRuntime      *taskLLMRuntime
	compactorRuntime *taskLLMRuntime
	pl               *agent.Planner
	wk               *agent.Worker
	main             *agent.MainAgent
}

type llmAuditProfile struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Format string `json:"format"`
	Model  string `json:"model"`
}

type llmTransitionAudit struct {
	Mode     string           `json:"mode"` // automatic | manual | exhausted
	Reason   string           `json:"reason"`
	Previous *llmAuditProfile `json:"previous,omitempty"`
	Next     *llmAuditProfile `json:"next,omitempty"`
}

type llmActivityMetadata struct {
	LLMTransition llmTransitionAudit `json:"llm_transition"`
}

type taskLLMRuntime struct {
	s        *Server
	taskID   string
	agentKey string
}

// taskLLMError marks a failure the router already handled. engine.go uses it
// to keep the worker from replaying an intent whose side effects may be live.
type taskLLMError struct {
	taskID         string
	chainExhausted bool
	cause          error
}

func (e *taskLLMError) Error() string {
	if e.chainExhausted {
		return fmt.Sprintf("task %s LLM profile chain exhausted: %v", e.taskID, e.cause)
	}
	return e.cause.Error()
}

func (e *taskLLMError) Unwrap() error { return e.cause }

func isTaskLLMRuntimeError(err error) bool {
	var target *taskLLMError
	return errors.As(err, &target)
}

func isTaskLLMChainExhausted(err error) bool {
	var target *taskLLMError
	return errors.As(err, &target) && target.chainExhausted
}

// isQuotaExhaustedError reports a spent account, not a passing rate limit: the
// provider must say so explicitly (quota, credit, billing, payment).
func isQuotaExhaustedError(err error) bool {
	return err != nil && agent.IsQuotaExhaustedMessage(err.Error())
}

// Consecutive-failure escalation. Quota failures advance the chain by
// themselves; a broken key, a persistent 5xx or ruined model output would
// otherwise burn the same-provider budget on every call. After this many
// consecutive failures the chain advances with the real error as the reason.
// No downgrade happens in the other direction; an operator resets the chain.
const (
	llmFailStreakThreshold  = 3
	maxLLMFailStreakEntries = 1024
	llmFailStreakTTL        = 30 * time.Minute
)

type llmFailStreakEntry struct {
	count     int
	updatedAt time.Time
}

var llmFailStreaks = struct {
	sync.Mutex
	m   map[string]llmFailStreakEntry
	now func() time.Time
}{
	m:   map[string]llmFailStreakEntry{},
	now: time.Now,
}

func llmFailKey(taskID string, profileID int64) string {
	return taskID + ":" + strconv.FormatInt(profileID, 10)
}

func pruneLLMFailStreaksLocked(now time.Time) {
	for k, e := range llmFailStreaks.m {
		if now.Sub(e.updatedAt) >= llmFailStreakTTL {
			delete(llmFailStreaks.m, k)
		}
	}
	for len(llmFailStreaks.m) >= maxLLMFailStreakEntries {
		oldestKey := ""
		var oldestAt time.Time
		for k, e := range llmFailStreaks.m {
			if oldestKey == "" || e.updatedAt.Before(oldestAt) {
				oldestKey, oldestAt = k, e.updatedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(llmFailStreaks.m, oldestKey)
	}
}

// noteLLMCallFailure increments the streak and reports the trip, consuming the
// counter. Successes delete it, so it only counts consecutive failures. Stale
// entries expire and the map is bounded so completed/deleted tasks cannot leak.
func noteLLMCallFailure(taskID string, profileID int64) bool {
	llmFailStreaks.Lock()
	defer llmFailStreaks.Unlock()
	nowFn := llmFailStreaks.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	key := llmFailKey(taskID, profileID)
	cur, exists := llmFailStreaks.m[key]
	if exists && now.Sub(cur.updatedAt) >= llmFailStreakTTL {
		cur.count = 0
	}
	cur.count++
	cur.updatedAt = now
	if cur.count >= llmFailStreakThreshold {
		delete(llmFailStreaks.m, key)
		return true
	}
	if !exists && len(llmFailStreaks.m) >= maxLLMFailStreakEntries {
		pruneLLMFailStreaksLocked(now)
	}
	llmFailStreaks.m[key] = cur
	return false
}

// resetLLMFailStreaksForTest clears the package-global counters.
func resetLLMFailStreaksForTest() {
	llmFailStreaks.Lock()
	llmFailStreaks.m = map[string]llmFailStreakEntry{}
	llmFailStreaks.now = time.Now
	llmFailStreaks.Unlock()
}

func resetLLMFailStreak(taskID string, profileID int64) {
	llmFailStreaks.Lock()
	defer llmFailStreaks.Unlock()
	delete(llmFailStreaks.m, llmFailKey(taskID, profileID))
}

type taskLLMSelection struct {
	task      *Task
	profileID int64
	revision  int64
	provider  llm.Provider
	// retry carries the parameters resolved for this selection; the replay
	// window follows them, so a profile switch also switches cadence.
	retry agent.RetryConfig
}

// llmProfilePin overrides the chain head for one run (per-intent rotation).
// A pin stays inside the task's chain.
type llmProfilePinKey struct{}

func withLLMProfilePin(ctx context.Context, profileID int64) context.Context {
	return context.WithValue(ctx, llmProfilePinKey{}, profileID)
}

func llmProfilePinFrom(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	id, ok := ctx.Value(llmProfilePinKey{}).(int64)
	return id, ok
}

type taskLLMStreamHooks struct {
	current    func(context.Context) (taskLLMSelection, error)
	exhaust    func(taskLLMSelection, error) (db.TaskLLMTransition, error)
	transition func(taskLLMSelection, db.TaskLLMTransition, error)
}

// current resolves under a background context.
func (r *taskLLMRuntime) current() (taskLLMSelection, error) {
	return r.currentFor(context.Background())
}

// currentFor resolves the level this call runs on using the authoritative
// in-memory llmStateSnapshot on Task instead of hitting 4-query pg.GetTask on
// every LLM turn. A binding wins, then the task chain, then the global
// configuration. Only the chain path reports a non-zero profile id, which is
// what allows a quota failure to move the cursor; binding and global failures
// leave chain state alone.
func (r *taskLLMRuntime) currentFor(ctx context.Context) (taskLLMSelection, error) {
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return taskLLMSelection{}, err
	}
	var (
		t          *Task
		profileIDs []int64
		activeID   *int64
		revision   int64
	)
	if live, ok := r.s.m.Task(r.taskID); ok && live != nil {
		t = live
		state := live.llmStateSnapshot()
		profileIDs = state.ProfileIDs
		activeID = state.ActiveID
		revision = state.ChainRevision
	} else {
		row, err := r.s.m.pg.GetTask(taskNum)
		if err != nil {
			return taskLLMSelection{}, err
		}
		if row == nil {
			return taskLLMSelection{}, fmt.Errorf("task %s not found", r.taskID)
		}
		r.s.syncTaskLLMState(row)
		profileIDs = row.LLMProfileIDs
		activeID = row.ActiveLLMProfileID
		revision = row.LLMChainRevision
	}

	selection := taskLLMSelection{task: t, revision: revision}
	if provider, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		effort, roleDefault := resolveContextEffort(ctx, cfg)
		selection.provider, selection.retry = r.s.applyEffortOverrideMode(provider, cfg, effort, roleDefault), cfg.Retry
		return selection, nil
	}
	if len(profileIDs) > 0 {
		if activeID == nil {
			return selection, &taskLLMError{taskID: r.taskID, chainExhausted: true, cause: errors.New("all selected profiles are quota exhausted")}
		}
		selection.profileID = *activeID
		if pin, ok := llmProfilePinFrom(ctx); ok && pin != selection.profileID {
			for _, id := range profileIDs {
				if id == pin {
					selection.profileID = pin
					break
				}
			}
		}
		provider, cfg, ok := r.s.providerForProfile(selection.profileID)
		if !ok {
			return selection, fmt.Errorf("LLM profile #%d is missing or invalid", selection.profileID)
		}
		if cfg.ProfileID == 0 {
			cfg.ProfileID = selection.profileID
		}
		effort, roleDefault := resolveContextEffort(ctx, cfg)
		selection.provider, selection.retry = r.s.applyEffortOverrideMode(provider, cfg, effort, roleDefault), cfg.Retry
		return selection, nil
	}
	provider, cfg, ok := r.s.globalProvider()
	if !ok {
		return selection, fmt.Errorf("task %s has no available fallback LLM provider", r.taskID)
	}
	if cfg.ProfileID == 0 && r.s.m != nil && r.s.m.pg != nil {
		if active, err := r.s.m.pg.ActiveProfile(); err == nil && active != nil && active.Model == cfg.Model && active.Format == cfg.Provider() {
			cfg.ProfileID = active.ID
		}
	}
	effort, roleDefault := resolveContextEffort(ctx, cfg)
	selection.provider, selection.retry = r.s.applyEffortOverrideMode(provider, cfg, effort, roleDefault), cfg.Retry
	return selection, nil
}

// resolveContextEffort resolves the effective effort override from ctx. An
// explicit RunInfo.ReasoningEffort always applies; a role-default fallback is
// returned with roleDefault=true so applyEffortOverrideMode checks each
// concrete provider or failover-pool member's cfg.ReasoningEffort per call.
func resolveContextEffort(ctx context.Context, _ agent.Config) (effort string, roleDefault bool) {
	if eff := strings.TrimSpace(agent.ReasoningEffortFrom(ctx)); eff != "" {
		return eff, false
	}
	if eff := strings.TrimSpace(agent.RoleDefaultEffortFrom(ctx)); eff != "" {
		return eff, true
	}
	return "", false
}

// effortProviderCache memoizes derived providers when a spawned child requests
// a different reasoning_effort than the profile's default. Entries evict by
// LRU instead of wiping the whole table, and sibling effort tiers for the same
// profile share one http.Transport and rate limiter so limits do not multiply.
type effortCacheEntry struct {
	key       string
	sharedKey string
	basePool  *llmpool.Pool
	prov      llm.Provider
	elem      *list.Element
}

type effortProfileShared struct {
	transport *http.Transport
	limiter   *agent.RateLimiter
	ownedTR   bool
	refs      int
}

type sharedProviderResources interface {
	SharedTransport() *http.Transport
	SharedRateLimiter() *agent.RateLimiter
}

// unwrapSharedProviderResources walks provider wrappers implementing
// Unwrap() llm.Provider before checking sharedProviderResources so derived
// effort providers reuse the base transport and rate limiter through wrappers
// such as llmrec.Wrap and bindSideProvider.
func unwrapSharedProviderResources(base llm.Provider) sharedProviderResources {
	for cur := base; cur != nil; {
		if sr, ok := cur.(sharedProviderResources); ok && sr != nil {
			return sr
		}
		u, ok := cur.(interface{ Unwrap() llm.Provider })
		if !ok {
			return nil
		}
		next := u.Unwrap()
		if next == cur {
			return nil
		}
		cur = next
	}
	return nil
}

func unwrapLLMPool(base llm.Provider) *llmpool.Pool {
	for cur := base; cur != nil; {
		if pool, ok := cur.(*llmpool.Pool); ok {
			return pool
		}
		u, ok := cur.(interface{ Unwrap() llm.Provider })
		if !ok {
			return nil
		}
		next := u.Unwrap()
		if next == cur {
			return nil
		}
		cur = next
	}
	return nil
}

type resourcePreservingProvider struct {
	llm.Provider
	resources sharedProviderResources
}

func (p *resourcePreservingProvider) Unwrap() llm.Provider { return p.Provider }

func (p *resourcePreservingProvider) SharedTransport() *http.Transport {
	if p.resources == nil {
		return nil
	}
	return p.resources.SharedTransport()
}

func (p *resourcePreservingProvider) SharedRateLimiter() *agent.RateLimiter {
	if p.resources == nil {
		return nil
	}
	return p.resources.SharedRateLimiter()
}

func preserveSharedResources(wrapped, raw llm.Provider) llm.Provider {
	sr := unwrapSharedProviderResources(raw)
	if sr == nil || wrapped == nil {
		return wrapped
	}
	return &resourcePreservingProvider{Provider: wrapped, resources: sr}
}

// chatEffortProvider exposes effort derivation and operator-configured effort
// detection on top of recorded/side-bound/pooled chat providers without
// dropping wrappers when role-based effort tiers are derived.
type chatEffortProvider struct {
	llm.Provider
	s   *Server
	cfg agent.Config
}

func (p *chatEffortProvider) Unwrap() llm.Provider { return p.Provider }

func (p *chatEffortProvider) ConfiguredEffort() string {
	return strings.TrimSpace(p.cfg.ReasoningEffort)
}

func (p *chatEffortProvider) HasConfiguredEffort() bool {
	return p.ConfiguredEffort() != ""
}

func (p *chatEffortProvider) ProviderForEffort(effort string) llm.Provider {
	if p == nil || p.s == nil {
		return p.Provider
	}
	return p.s.applyEffortOverride(p.Provider, p.cfg, effort)
}

var effortProviderCache = struct {
	sync.Mutex
	m      map[string]*effortCacheEntry
	lru    *list.List
	shared map[string]*effortProfileShared
}{
	m:      map[string]*effortCacheEntry{},
	lru:    list.New(),
	shared: map[string]*effortProfileShared{},
}

const maxEffortProviderCacheEntries = 64

// ClearEffortProviderCache drops all cached derived effort providers so
// profile edits, credential rotations, or OAuth pool changes take effect
// immediately, closing idle connections on cache-owned transports.
func ClearEffortProviderCache() {
	effortProviderCache.Lock()
	var ownedTransports []*http.Transport
	for _, sh := range effortProviderCache.shared {
		if sh.ownedTR && sh.transport != nil {
			ownedTransports = append(ownedTransports, sh.transport)
		}
	}
	effortProviderCache.m = map[string]*effortCacheEntry{}
	effortProviderCache.lru = list.New()
	effortProviderCache.shared = map[string]*effortProfileShared{}
	effortProviderCache.Unlock()

	for _, tr := range ownedTransports {
		tr.CloseIdleConnections()
	}
}

func effortProfileResourceKey(cfg agent.Config) string {
	keyHash := sha256.Sum256([]byte(cfg.APIKey))
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%g\x00%g\x00%d\x00%t\x00%t\x00%s",
		cfg.ProfileID, cfg.Format, cfg.BaseURL, cfg.Proxy,
		cfg.RatePerSecond, cfg.RatePerMinute, cfg.MaxConcurrency,
		cfg.AuthInjector != nil, cfg.TransportWrapper != nil,
		hex.EncodeToString(keyHash[:16]))
}

func effortProviderKey(cfg agent.Config, effort string, recorded bool) string {
	keyHash := sha256.Sum256([]byte(cfg.APIKey))
	return fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%g\x00%g\x00%d\x00%t\x00%t\x00%t\x00%d:%d:%d:%d:%d:%d\x00%s",
		cfg.ProfileID, cfg.Format, cfg.BaseURL, cfg.Model, cfg.Proxy, cfg.ThinkingType,
		cfg.MaxTokensField, cfg.SessionHeaderKey, effort,
		cfg.RatePerSecond, cfg.RatePerMinute, cfg.MaxConcurrency,
		cfg.AuthInjector != nil, cfg.TransportWrapper != nil, recorded,
		cfg.Retry.ConnectAttempts, cfg.Retry.ConnectInterval,
		cfg.Retry.EmptyAttempts, cfg.Retry.EmptyInterval,
		cfg.Retry.StreamAttempts, cfg.Retry.StreamInterval,
		hex.EncodeToString(keyHash[:16]))
}

func acquireEffortProfileShared(base llm.Provider, cfg agent.Config, cacheable bool) (sharedKey string, tr *http.Transport, lim *agent.RateLimiter, err error) {
	var baseTR *http.Transport
	var baseLim *agent.RateLimiter
	if sr := unwrapSharedProviderResources(base); sr != nil {
		baseTR = sr.SharedTransport()
		baseLim = sr.SharedRateLimiter()
	}
	if !cacheable {
		return "", baseTR, baseLim, nil
	}

	sharedKey = effortProfileResourceKey(cfg)
	effortProviderCache.Lock()
	if sh, ok := effortProviderCache.shared[sharedKey]; ok {
		sh.refs++
		tr, lim = sh.transport, sh.limiter
		effortProviderCache.Unlock()
		return sharedKey, tr, lim, nil
	}
	effortProviderCache.Unlock()

	ownedTR := false
	tr = baseTR
	if tr == nil {
		tr, err = agent.NewHTTPTransport(cfg.Proxy)
		if err != nil {
			return "", nil, nil, err
		}
		ownedTR = true
	}
	lim = baseLim
	if lim == nil && (cfg.RatePerSecond > 0 || cfg.RatePerMinute > 0 || cfg.MaxConcurrency > 0) {
		lim = agent.NewRateLimiterWithConcurrency(cfg.RatePerSecond, cfg.RatePerMinute, cfg.MaxConcurrency)
	}

	effortProviderCache.Lock()
	if sh, ok := effortProviderCache.shared[sharedKey]; ok {
		sh.refs++
		existingTR, existingLim := sh.transport, sh.limiter
		effortProviderCache.Unlock()
		if ownedTR && tr != nil {
			tr.CloseIdleConnections()
		}
		return sharedKey, existingTR, existingLim, nil
	}
	effortProviderCache.shared[sharedKey] = &effortProfileShared{
		transport: tr,
		limiter:   lim,
		ownedTR:   ownedTR,
		refs:      1,
	}
	effortProviderCache.Unlock()
	return sharedKey, tr, lim, nil
}

func releaseEffortProfileSharedLocked(sharedKey string) *http.Transport {
	if sharedKey == "" {
		return nil
	}
	sh, ok := effortProviderCache.shared[sharedKey]
	if !ok {
		return nil
	}
	sh.refs--
	if sh.refs > 0 {
		return nil
	}
	delete(effortProviderCache.shared, sharedKey)
	if sh.ownedTR {
		return sh.transport
	}
	return nil
}

func evictOldestEffortCacheEntryLocked() *http.Transport {
	oldest := effortProviderCache.lru.Back()
	if oldest == nil {
		return nil
	}
	entry := oldest.Value.(*effortCacheEntry)
	effortProviderCache.lru.Remove(oldest)
	delete(effortProviderCache.m, entry.key)
	return releaseEffortProfileSharedLocked(entry.sharedKey)
}

func (s *Server) effortProfileName(profileID int64) string {
	if profileID > 0 && s.m != nil && s.m.pg != nil {
		if p, err := s.m.pg.ProfileByID(profileID); err == nil && p != nil && p.Name != "" {
			return p.Name
		}
		return fmt.Sprintf("profile #%d", profileID)
	}
	s.cfgMu.Lock()
	name := s.llmProf
	s.cfgMu.Unlock()
	return name
}

func (s *Server) applyEffortOverride(base llm.Provider, cfg agent.Config, effort string) llm.Provider {
	return s.applyEffortOverrideMode(base, cfg, effort, false)
}

func (s *Server) applyEffortOverrideMode(base llm.Provider, cfg agent.Config, effort string, roleDefault bool) llm.Provider {
	var wrap func(llm.Provider, agent.Config) llm.Provider
	if s != nil && s.m != nil && s.m.PG() != nil {
		wrap = func(p llm.Provider, derived agent.Config) llm.Provider {
			profName := s.effortProfileName(derived.ProfileID)
			var wrapped llm.Provider = llmrec.Wrap(p, s.m.PG(), derived.Model, profName, derived.ThinkingType, derived.ReasoningEffort, s.m.LLMRecordEnabled)
			wrapped = bindSideProvider(wrapped, derived, derived.ProfileID, profName)
			return preserveSharedResources(wrapped, p)
		}
	}
	var health *llmpool.Registry
	var memberCfg func(int64) (agent.Config, bool)
	if s != nil {
		health = s.llmHealth
		if s.m != nil && s.m.pg != nil {
			memberCfg = s.loadProfileConfig
		}
	}
	return applyEffortOverrideInternalMode(base, cfg, effort, roleDefault, health, memberCfg, wrap)
}

func applyEffortOverride(base llm.Provider, cfg agent.Config, effort string) llm.Provider {
	return applyEffortOverrideWithWrap(base, cfg, effort, nil)
}

func applyEffortOverrideWithWrap(base llm.Provider, cfg agent.Config, effort string, wrap func(llm.Provider, agent.Config) llm.Provider) llm.Provider {
	return applyEffortOverrideInternal(base, cfg, effort, nil, nil, wrap)
}

func applyEffortOverrideInternal(
	base llm.Provider,
	cfg agent.Config,
	effort string,
	health *llmpool.Registry,
	memberCfg func(int64) (agent.Config, bool),
	wrap func(llm.Provider, agent.Config) llm.Provider,
) llm.Provider {
	return applyEffortOverrideInternalMode(base, cfg, effort, false, health, memberCfg, wrap)
}

func applyEffortOverrideInternalMode(
	base llm.Provider,
	cfg agent.Config,
	effort string,
	roleDefault bool,
	health *llmpool.Registry,
	memberCfg func(int64) (agent.Config, bool),
	wrap func(llm.Provider, agent.Config) llm.Provider,
) llm.Provider {
	norm, err := db.NormalizeRuntimeEffort(effort)
	if err != nil || norm == "" {
		return base
	}
	if pool := unwrapLLMPool(base); pool != nil {
		return applyEffortOverridePool(pool, cfg, norm, roleDefault, health, memberCfg, wrap)
	}
	return applySingleEffortOverrideMode(base, cfg, norm, roleDefault, wrap)
}

func applyEffortOverridePool(
	pool *llmpool.Pool,
	headCfg agent.Config,
	norm string,
	roleDefault bool,
	health *llmpool.Registry,
	memberCfg func(int64) (agent.Config, bool),
	wrap func(llm.Provider, agent.Config) llm.Provider,
) llm.Provider {
	members := pool.Members()
	if len(members) == 0 {
		return pool
	}
	cacheable := headCfg.ProfileID != 0 || (headCfg.AuthInjector == nil && headCfg.TransportWrapper == nil)
	var poolCacheKey string
	if cacheable {
		poolCacheKey = fmt.Sprintf("pool\x00%p\x00%s\x00%t\x00%t\x00%s", pool, norm, roleDefault, wrap != nil, effortProviderKey(headCfg, norm, wrap != nil))
		effortProviderCache.Lock()
		if entry, ok := effortProviderCache.m[poolCacheKey]; ok && entry.basePool == pool {
			effortProviderCache.lru.MoveToFront(entry.elem)
			prov := entry.prov
			effortProviderCache.Unlock()
			return prov
		}
		effortProviderCache.Unlock()
	}

	derivedMembers := make([]*llmpool.Member, len(members))
	changed := false
	for i, m := range members {
		cp := *m
		var mCfg agent.Config
		hasCfg := false
		if i == 0 && (headCfg.ProfileID == 0 || m.ID == headCfg.ProfileID) {
			mCfg = headCfg
			if mCfg.ProfileID == 0 {
				mCfg.ProfileID = m.ID
			}
			hasCfg = true
		} else if memberCfg != nil && m.ID > 0 {
			if loaded, ok := memberCfg(m.ID); ok {
				if loaded.ProfileID == 0 {
					loaded.ProfileID = m.ID
				}
				mCfg = loaded
				hasCfg = true
			}
		}
		if hasCfg {
			mProv := applySingleEffortOverrideMode(m.Prov, mCfg, norm, roleDefault, wrap)
			if mProv != m.Prov {
				cp.Prov = mProv
				changed = true
			}
		}
		derivedMembers[i] = &cp
	}
	if !changed {
		return pool
	}
	derivedPool := llmpool.New(derivedMembers, health)
	if derivedPool == nil {
		return pool
	}
	if cacheable {
		var evictedTR *http.Transport
		effortProviderCache.Lock()
		if existing, ok := effortProviderCache.m[poolCacheKey]; ok && existing.basePool == pool {
			effortProviderCache.lru.MoveToFront(existing.elem)
			prov := existing.prov
			effortProviderCache.Unlock()
			return prov
		}
		if len(effortProviderCache.m) >= maxEffortProviderCacheEntries {
			evictedTR = evictOldestEffortCacheEntryLocked()
		}
		entry := &effortCacheEntry{
			key:      poolCacheKey,
			basePool: pool,
			prov:     derivedPool,
		}
		entry.elem = effortProviderCache.lru.PushFront(entry)
		effortProviderCache.m[poolCacheKey] = entry
		effortProviderCache.Unlock()
		if evictedTR != nil {
			evictedTR.CloseIdleConnections()
		}
	}
	return derivedPool
}

func applySingleEffortOverride(base llm.Provider, cfg agent.Config, norm string, wrap func(llm.Provider, agent.Config) llm.Provider) llm.Provider {
	return applySingleEffortOverrideMode(base, cfg, norm, false, wrap)
}

func applySingleEffortOverrideMode(base llm.Provider, cfg agent.Config, norm string, roleDefault bool, wrap func(llm.Provider, agent.Config) llm.Provider) llm.Provider {
	if norm == "" || norm == cfg.ReasoningEffort || cfg.Model == "" {
		return base
	}
	if roleDefault && strings.TrimSpace(cfg.ReasoningEffort) != "" {
		return base
	}
	// Ad-hoc OAuth configs without a ProfileID carry opaque closures that cannot
	// be compared safely; build without sharing a cache entry.
	cacheable := cfg.ProfileID != 0 || (cfg.AuthInjector == nil && cfg.TransportWrapper == nil)
	var cacheKey string
	if cacheable {
		cacheKey = effortProviderKey(cfg, norm, wrap != nil)
		effortProviderCache.Lock()
		if entry, ok := effortProviderCache.m[cacheKey]; ok {
			effortProviderCache.lru.MoveToFront(entry.elem)
			prov := entry.prov
			effortProviderCache.Unlock()
			return prov
		}
		effortProviderCache.Unlock()
	}

	sharedKey, sharedTR, sharedLim, err := acquireEffortProfileShared(base, cfg, cacheable)
	if err != nil {
		return base
	}
	derived := cfg
	derived.ReasoningEffort = norm
	derived.SharedTransport = sharedTR
	derived.SharedRateLimiter = sharedLim
	prov, err := derived.NewProvider()
	if err != nil {
		if sharedKey != "" {
			effortProviderCache.Lock()
			evictedTR := releaseEffortProfileSharedLocked(sharedKey)
			effortProviderCache.Unlock()
			if evictedTR != nil {
				evictedTR.CloseIdleConnections()
			}
		}
		return base
	}
	if wrap != nil {
		prov = wrap(prov, derived)
	}
	if cacheable {
		var toClose []*http.Transport
		effortProviderCache.Lock()
		if existing, ok := effortProviderCache.m[cacheKey]; ok {
			// Another goroutine won the race; release our extra shared ref.
			effortProviderCache.lru.MoveToFront(existing.elem)
			if tr := releaseEffortProfileSharedLocked(sharedKey); tr != nil {
				toClose = append(toClose, tr)
			}
			out := existing.prov
			effortProviderCache.Unlock()
			for _, tr := range toClose {
				tr.CloseIdleConnections()
			}
			return out
		}
		if len(effortProviderCache.m) >= maxEffortProviderCacheEntries {
			if tr := evictOldestEffortCacheEntryLocked(); tr != nil {
				toClose = append(toClose, tr)
			}
		}
		entry := &effortCacheEntry{
			key:       cacheKey,
			sharedKey: sharedKey,
			prov:      prov,
		}
		entry.elem = effortProviderCache.lru.PushFront(entry)
		effortProviderCache.m[cacheKey] = entry
		effortProviderCache.Unlock()
		for _, tr := range toClose {
			tr.CloseIdleConnections()
		}
	}
	return prov
}

// activeCfg resolves the configuration the next run would use from the live
// in-memory Task state, following the same precedence read-only without hitting
// pg.GetTask per turn.
func (r *taskLLMRuntime) activeCfg() (agent.Config, bool) {
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return agent.Config{}, false
	}
	var (
		profileIDs []int64
		activeID   *int64
	)
	if live, ok := r.s.m.Task(r.taskID); ok && live != nil {
		state := live.llmStateSnapshot()
		profileIDs = state.ProfileIDs
		activeID = state.ActiveID
	} else {
		row, err := r.s.m.pg.GetTask(taskNum)
		if err != nil || row == nil {
			return agent.Config{}, false
		}
		profileIDs = row.LLMProfileIDs
		activeID = row.ActiveLLMProfileID
	}
	if _, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		return cfg, true
	}
	if len(profileIDs) > 0 && activeID != nil {
		if _, cfg, ok := r.s.providerForProfile(*activeID); ok {
			return cfg, true
		}
	}
	if _, cfg, ok := r.s.globalProvider(); ok {
		return cfg, true
	}
	return agent.Config{}, false
}

// ConfiguredEffort returns the active task profile's explicit reasoning effort,
// or "" when unset so role defaults may apply.
func (r *taskLLMRuntime) ConfiguredEffort() string {
	cfg, ok := r.activeCfg()
	if !ok {
		return ""
	}
	return strings.TrimSpace(cfg.ReasoningEffort)
}

// HasConfiguredEffort reports whether the active task profile specifies an
// explicit reasoning effort so role defaults never overwrite it.
func (r *taskLLMRuntime) HasConfiguredEffort() bool {
	return r.ConfiguredEffort() != ""
}

// nonStreaming follows the active source; unresolvable means streaming.
func (r *taskLLMRuntime) nonStreaming() bool {
	cfg, ok := r.activeCfg()
	return ok && !cfg.Stream
}

// maxTokens is the active source's output cap; unresolvable means no cap.
func (r *taskLLMRuntime) maxTokens() int {
	cfg, _ := r.activeCfg()
	return cfg.MaxTokens
}

func parseTaskID(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid task id %q", id)
	}
	return n, nil
}

// streamHooks binds the router to storage and to the activity log.
func (r *taskLLMRuntime) streamHooks() taskLLMStreamHooks {
	return taskLLMStreamHooks{
		current: r.currentFor,
		exhaust: func(selection taskLLMSelection, cause error) (db.TaskLLMTransition, error) {
			taskNum, _ := parseTaskID(r.taskID)
			transition, err := r.s.m.pg.MarkTaskLLMProfileQuotaExhaustedAtRevision(taskNum, selection.profileID, selection.revision, cause.Error())
			if err != nil {
				return transition, err
			}
			if row, getErr := r.s.m.pg.GetTask(taskNum); getErr == nil && row != nil {
				r.s.syncTaskLLMState(row)
			}
			return transition, nil
		},
		transition: func(selection taskLLMSelection, transition db.TaskLLMTransition, cause error) {
			r.s.emitTaskLLMTransition(selection.task, transition, cause)
		},
	}
}

func injectPendingPostSteer(ctx context.Context, req llm.CompletionRequest) llm.CompletionRequest {
	note := formatPostToolSteerNote(drainBufferedPostSteer(ctx))
	if note == "" {
		return req
	}
	msgs := append([]llm.Message(nil), req.Messages...)
	if n := len(msgs); n > 0 && msgs[n-1].Role == llm.RoleUser {
		last := msgs[n-1]
		last.Content = append(append([]llm.ContentBlock(nil), last.Content...), llm.TextBlock("\n\n"+note))
		msgs[n-1] = last
	} else {
		msgs = append(msgs, llm.UserText(note))
	}
	req.Messages = msgs
	return req
}

// workerAttrKey records an explicit per-worker attribution label on ctx so
// taskLLMRuntime and vision metering preserve specific worker identities
// without overwriting them with generic role names.
type workerAttrKey struct{}

// workerAttributionLabel formats a worker name for llm_usage.worker. Using the
// "worker:" prefix separates individual workers (for example "worker:Worker-67"
// or "worker:sqli-probe") while preventing model-chosen child names from
// colliding with reserved role labels such as "judge" or "planner".
func workerAttributionLabel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || name == "worker" {
		return "worker"
	}
	if strings.HasPrefix(name, "worker:") {
		return name
	}
	return "worker:" + name
}

func withWorkerAttribution(ctx context.Context, name string) context.Context {
	label := workerAttributionLabel(name)
	ctx = llmrec.WithWorker(ctx, label)
	return context.WithValue(ctx, workerAttrKey{}, label)
}

func workerAttributionFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	label, _ := ctx.Value(workerAttrKey{}).(string)
	return strings.TrimSpace(label)
}

// withUsageWorker ensures worker-lane calls carry a specific worker identifier
// in llm_usage.worker without disturbing explicit attributions (such as
// "judge", "retester", or a named runtime worker) or non-worker sessions.
func (r *taskLLMRuntime) withUsageWorker(ctx context.Context) context.Context {
	if workerAttributionFrom(ctx) != "" {
		return ctx
	}
	if r.agentKey == "worker" {
		if ri := agent.RunInfoFrom(ctx); ri.IntentID > 0 {
			return withWorkerAttribution(ctx, fmt.Sprintf("Worker-%d", ri.IntentID))
		}
	}
	return ctx
}

func (r *taskLLMRuntime) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	ctx = llmrec.WithTaskID(ctx, r.taskID)
	ctx = r.withUsageWorker(ctx)
	req = injectPendingPostSteer(ctx, req)
	return streamTaskLLM(ctx, r.taskID, req, r.streamHooks())
}

// Complete is the atomic counterpart: no partial output exists, so every
// failure is safe to replay on the same provider or the next profile.
func (r *taskLLMRuntime) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	ctx = llmrec.WithTaskID(ctx, r.taskID)
	ctx = r.withUsageWorker(ctx)
	req = injectPendingPostSteer(ctx, req)
	return completeTaskLLM(ctx, r.taskID, req, r.streamHooks())
}

// notifyAdvance emits the audit entry for a real advance; stale transitions
// describe a chain that was already replaced.
func notifyAdvance(hooks taskLLMStreamHooks, selection taskLLMSelection, transition db.TaskLLMTransition, cause error) {
	if transition.Advanced && !transition.Stale && hooks.transition != nil {
		hooks.transition(selection, transition, cause)
	}
}

func completeTaskLLM(ctx context.Context, taskID string, req llm.CompletionRequest, hooks taskLLMStreamHooks) (llm.Message, string, llm.Usage, error) {
	for {
		selection, err := hooks.current(ctx)
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		var (
			message llm.Message
			stop    string
			usage   llm.Usage
			callErr error
		)
		retries, backoffOf := sameProviderRetryPolicy(selection.retry)
		for attempt := 0; ; attempt++ {
			message, stop, usage, callErr = selection.provider.Complete(ctx, req)
			if callErr == nil || ctx.Err() != nil || attempt >= retries || !isRetryableStreamError(callErr) {
				break
			}
			backoff := backoffOf(attempt)
			log.Printf("[task-llm] task %s non-streaming call failed, retrying on the same provider after %v (%d/%d): %v",
				taskID, backoff, attempt+1, retries, callErr)
			if sleepCtx(ctx, backoff) {
				break
			}
		}
		if callErr == nil {
			resetLLMFailStreak(taskID, selection.profileID)
			return message, stop, usage, nil
		}
		quota := isQuotaExhaustedError(callErr)
		if selection.profileID != 0 && !quota && ctx.Err() == nil {
			if !noteLLMCallFailure(taskID, selection.profileID) {
				return llm.Message{}, "", llm.Usage{}, callErr
			}
			cause := fmt.Errorf("profile #%d failed %d consecutive calls (last: %w)", selection.profileID, llmFailStreakThreshold, callErr)
			transition, markErr := hooks.exhaust(selection, cause)
			if markErr != nil {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("mark profile exhausted after %v: %w", callErr, markErr)
			}
			notifyAdvance(hooks, selection, transition, callErr)
			if !transition.Stale && transition.NextProfileID == nil {
				return llm.Message{}, "", llm.Usage{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: callErr}
			}
			continue
		}
		if selection.profileID == 0 || !quota {
			return llm.Message{}, "", llm.Usage{}, callErr
		}
		transition, markErr := hooks.exhaust(selection, callErr)
		if markErr != nil {
			return llm.Message{}, "", llm.Usage{}, fmt.Errorf("mark profile quota exhausted after %v: %w", callErr, markErr)
		}
		notifyAdvance(hooks, selection, transition, callErr)
		if !transition.Stale && transition.NextProfileID == nil {
			return llm.Message{}, "", llm.Usage{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: callErr}
		}
	}
}

func streamTaskLLM(ctx context.Context, taskID string, req llm.CompletionRequest, hooks taskLLMStreamHooks) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for {
			selection, err := hooks.current(ctx)
			if err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
			committed := false
			var pending []llm.StreamEvent
			var streamErr error
			retries, backoffOf := sameProviderRetryPolicy(selection.retry)
			// Replay is safe only while nothing reached the caller. Each attempt
			// resets the buffer; a successful one flushes it after the loop.
			for attempt := 0; ; attempt++ {
				committed = false
				pending = nil
				streamErr = nil
				for event, eventErr := range selection.provider.Stream(ctx, req) {
					if eventErr != nil {
						streamErr = eventErr
						break
					}
					if !committed && !streamEventCommitsOutput(event) {
						pending = append(pending, event)
						continue
					}
					if !committed {
						for _, buffered := range pending {
							if !yield(buffered, nil) {
								return
							}
						}
						pending = nil
						committed = true
					}
					if !yield(event, nil) {
						return
					}
				}
				if streamErr == nil || committed || ctx.Err() != nil || attempt >= retries || !isRetryableStreamError(streamErr) {
					break
				}
				backoff := backoffOf(attempt)
				log.Printf("[task-llm] task %s pre-commit stream failure, retrying on the same provider after %v (%d/%d): %v",
					taskID, backoff, attempt+1, retries, streamErr)
				if sleepCtx(ctx, backoff) {
					break
				}
			}
			if streamErr == nil {
				resetLLMFailStreak(taskID, selection.profileID)
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				return
			}
			quota := isQuotaExhaustedError(streamErr)
			if selection.profileID != 0 && !committed && !quota && ctx.Err() == nil {
				if noteLLMCallFailure(taskID, selection.profileID) {
					cause := fmt.Errorf("profile #%d failed %d consecutive calls (last: %w)", selection.profileID, llmFailStreakThreshold, streamErr)
					transition, markErr := hooks.exhaust(selection, cause)
					if markErr != nil {
						yield(llm.StreamEvent{}, fmt.Errorf("mark profile exhausted after %v: %w", streamErr, markErr))
						return
					}
					notifyAdvance(hooks, selection, transition, streamErr)
					if !transition.Stale && transition.NextProfileID == nil {
						yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: streamErr})
						return
					}
					continue
				}
			}
			if selection.profileID == 0 || !quota {
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				yield(llm.StreamEvent{}, streamErr)
				return
			}
			transition, markErr := hooks.exhaust(selection, streamErr)
			if markErr != nil {
				cause := fmt.Errorf("mark profile quota exhausted after %v: %w", streamErr, markErr)
				if committed {
					// Tool execution may already be running; classify as handled.
					yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, cause: cause})
				} else {
					yield(llm.StreamEvent{}, cause)
				}
				return
			}
			notifyAdvance(hooks, selection, transition, streamErr)
			if committed || (!transition.Stale && transition.NextProfileID == nil) {
				yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: streamErr})
				return
			}
		}
	}
}

// streamEventCommitsOutput reports events after which the request can no longer
// be replayed without duplicating output. A bare message-start does not count.
func streamEventCommitsOutput(event llm.StreamEvent) bool {
	switch event.Type {
	case llm.SETextDelta, llm.SEThinkingDelta, llm.SEToolInputJSON:
		return event.Text != ""
	case llm.SEToolUseStart, llm.SEMessageDelta, llm.SEMessageStop:
		return true
	default:
		return false
	}
}

// sameProviderStreamRetries is the default replay budget inside the
// pre-commit window. The SDK only retries establishing the stream; once it is
// open, drops and in-stream overload errors surface. Replaying the identical
// request before any token was handed out duplicates nothing, so this layer
// absorbs such jitter before a whole intent must re-run.
const sameProviderStreamRetries = 2

// sameProviderRetryBackoff grows 0.5s, 1s, 2s… capped at 4s — short enough to
// keep wrap-up and cancellation responsive. A variable so tests zero it.
var sameProviderRetryBackoff = func(attempt int) time.Duration {
	return min(500*time.Millisecond*(1<<attempt), 4*time.Second)
}

// sameProviderRetryPolicy resolves the replay budget. A configured attempt
// count wins (negative disables), a fixed interval replaces the ladder, and an
// unconfigured policy is byte-for-byte the historical behavior.
func sameProviderRetryPolicy(retry agent.RetryConfig) (retries int, backoff func(int) time.Duration) {
	retries, backoff = sameProviderStreamRetries, sameProviderRetryBackoff
	if retry.StreamAttempts != 0 {
		retries = max(retry.StreamAttempts, 0)
	}
	if retry.StreamInterval > 0 {
		interval := retry.StreamInterval
		backoff = func(int) time.Duration { return interval }
	}
	return retries, backoff
}

// isRetryableStreamError separates transient breaks from failures where a
// replay cannot help: spent quota, an oversized context and deterministic 4xx
// rejections.
func isRetryableStreamError(err error) bool {
	if err == nil || isQuotaExhaustedError(err) {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"too long", "context length", "context_length", "maximum context", "status 413"} {
		if strings.Contains(message, marker) {
			return false
		}
	}
	for _, status := range []string{"status 400", "status 401", "status 403", "status 404", "status 422"} {
		if strings.Contains(message, status) {
			return false
		}
	}
	return true
}

// CompactionWindow follows the selection precedence. On a chain the smallest
// buildable window wins, so a mid-run switch never shrinks the budget.
func (r *taskLLMRuntime) CompactionWindow() int {
	if _, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		return cfg.CompactionWindow()
	}
	var chainIDs []int64
	if live, ok := r.s.m.Task(r.taskID); ok && live != nil {
		chainIDs = live.llmStateSnapshot().ProfileIDs
	} else {
		taskNum, err := parseTaskID(r.taskID)
		if err != nil {
			return (agent.Config{}).CompactionWindow()
		}
		chain, err := r.s.m.pg.TaskLLMProfiles(taskNum)
		if err != nil {
			return (agent.Config{}).CompactionWindow()
		}
		for _, entry := range chain {
			chainIDs = append(chainIDs, entry.ProfileID)
		}
	}
	if len(chainIDs) == 0 {
		if _, cfg, ok := r.s.globalProvider(); ok {
			return cfg.CompactionWindow()
		}
		return (agent.Config{}).CompactionWindow()
	}
	minimum := 0
	for _, profileID := range chainIDs {
		if _, cfg, ok := r.s.providerForProfile(profileID); ok {
			window := cfg.CompactionWindow()
			if minimum == 0 || window < minimum {
				minimum = window
			}
		} else if cfg, ok := r.s.loadProfileConfig(profileID); ok {
			window := cfg.CompactionWindow()
			if minimum == 0 || window < minimum {
				minimum = window
			}
		}
	}
	if minimum == 0 {
		return (agent.Config{}).CompactionWindow()
	}
	return minimum
}

// agentBindingProvider resolves a role's explicit binding. A missing or
// unbuildable profile falls through to the chain.
func (s *Server) agentBindingProvider(agentKey string) (llm.Provider, agent.Config, bool) {
	id := s.effectiveProfileForAgent(agentKey, nil)
	if id == nil {
		return nil, agent.Config{}, false
	}
	provider, cfg, ok := s.providerForProfile(*id)
	if !ok {
		return nil, agent.Config{}, false
	}
	if cfg.ProfileID == 0 {
		cfg.ProfileID = *id
	}
	return s.poolForBinding(*id, provider, cfg), cfg, true
}

// globalProvider is the process-wide fallback.
func (s *Server) globalProvider() (llm.Provider, agent.Config, bool) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if !s.llmOn || s.llmProv == nil {
		return nil, agent.Config{}, false
	}
	return s.llmProv, s.llmCfg, true
}

// taskRuntimeAvailable reports whether every named role can resolve under the
// same precedence as current. An exhausted chain is a hard stop, not a reason
// to borrow the global provider.
func (s *Server) taskRuntimeAvailable(t *Task, agentKeys ...string) bool {
	if t == nil || len(agentKeys) == 0 {
		return false
	}
	state := t.llmStateSnapshot()
	unboundReady := false
	if len(state.ProfileIDs) > 0 {
		if state.ActiveID != nil {
			_, _, unboundReady = s.providerForProfile(*state.ActiveID)
		}
	} else {
		_, _, unboundReady = s.globalProvider()
	}
	for _, key := range agentKeys {
		if _, _, ok := s.agentBindingProvider(key); ok {
			continue
		}
		if !unboundReady {
			return false
		}
	}
	return true
}

// dropTaskAgents removes a deleted or archived task's cached agent bundle and
// evicts any in-memory planner todos retained for that task.
func (s *Server) dropTaskAgents(taskID string, expID int64) {
	if s == nil {
		return
	}
	s.taskAgentMu.Lock()
	bundle := s.taskAgents[taskID]
	delete(s.taskAgents, taskID)
	s.taskAgentMu.Unlock()
	if bundle == nil || bundle.pl == nil {
		return
	}
	if numID, err := parseTaskID(taskID); err == nil && numID > 0 {
		bundle.pl.ClearTaskTodos(numID)
	}
	if expID > 0 {
		bundle.pl.ClearTaskTodos(expID)
	}
}

func (s *Server) invalidateTaskAgents() {
	s.taskAgentMu.Lock()
	dropped := s.taskAgents
	s.taskAgents = map[string]*taskAgentBundle{}
	s.taskAgentMu.Unlock()
	for taskID, bundle := range dropped {
		if bundle == nil || bundle.pl == nil {
			continue
		}
		if numID, err := parseTaskID(taskID); err == nil && numID > 0 {
			bundle.pl.ClearTaskTodos(numID)
		}
	}
	ClearEffortProviderCache()
}

// agentsForTask builds and caches the four task runtimes and their agents. The
// per-run resolvers keep streaming, output cap and compaction aligned with the
// profile that is active when the run starts.
func (s *Server) agentsForTask(t *Task) *taskAgentBundle {
	s.taskAgentMu.Lock()
	defer s.taskAgentMu.Unlock()
	if bundle := s.taskAgents[t.ID]; bundle != nil {
		return bundle
	}
	goalRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "goals"}
	plannerRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "planner"}
	workerRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "worker"}
	mainRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "mainagent"}
	compactorRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "compactor"}
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))

	wk := agent.NewWorker(workerRuntime, "task-router", s.m.dir, tx, workerRuntime.CompactionWindow(), s.agentMaxTurns("worker"))
	wk.SetFindingRecorder(s.evidenceStore())
	wk.SetCompactionWindowResolver(workerRuntime.CompactionWindow)
	wk.SetNonStreaming(workerRuntime.nonStreaming)
	wk.SetMaxTokens(workerRuntime.maxTokens)
	wk.SetNoaEnabled(s.m.NoaCompactionEnabled)
	wk.SetRunTimeout(time.Duration(s.agentRunSeconds("worker")) * time.Second)
	wk.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	wk.SetWebSearch(s.webSearchFor("worker"))
	wk.SetConstraintInject(s.constraintInjectWorker)
	wk.SetNotify(t.Notify)

	pl := agent.NewPlanner(plannerRuntime, "task-router", s.m.dir, tx, plannerRuntime.CompactionWindow(), s.agentMaxTurns("planner"))
	pl.SetFindingRecorder(s.evidenceStore())
	pl.SetCompactionWindowResolver(plannerRuntime.CompactionWindow)
	pl.SetNonStreaming(plannerRuntime.nonStreaming)
	pl.SetMaxTokens(plannerRuntime.maxTokens)
	pl.SetNoaEnabled(s.m.NoaCompactionEnabled)
	pl.SetKillWork(s.engine.KillWork)
	pl.SetSteerWork(s.engine.SteerWork)
	pl.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	pl.SetWebSearch(s.webSearchFor("planner"))
	pl.SetConstraintInject(s.constraintInjectPlanner)
	pl.SetNotify(t.Notify)
	// Cold-node compaction runs on the dedicated compactor runtime so operators
	// can bind a separate profile to the compactor role while falling back to
	// the task chain and global profile when unbound.
	pl.SetCompactor(agent.NewCompactor(compactorRuntime, "task-router"))

	// RSI shadow mode: select lessons for this task; shadow only logs.
	s.wireTaskLessons(t, wk, pl)

	main := agent.NewMainAgent(mainRuntime, "task-router", s.m.dir, tx, mainRuntime.CompactionWindow(), s.agentMaxTurns("mainagent"))
	main.SetFindingRecorder(s.evidenceStore())
	main.SetCompactionWindowResolver(mainRuntime.CompactionWindow)
	main.SetNonStreaming(mainRuntime.nonStreaming)
	main.SetMaxTokens(mainRuntime.maxTokens)
	main.SetNoaEnabled(s.m.NoaCompactionEnabled)
	main.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	main.SetWebSearch(s.webSearchFor("mainagent"))
	main.SetSteerWork(s.engine.SteerWork)

	bundle := &taskAgentBundle{
		runtime: goalRuntime, plannerRuntime: plannerRuntime, workerRuntime: workerRuntime,
		mainRuntime: mainRuntime, compactorRuntime: compactorRuntime, pl: pl, wk: wk, main: main,
	}
	if s.taskAgents == nil {
		s.taskAgents = map[string]*taskAgentBundle{}
	}
	s.taskAgents[t.ID] = bundle
	return bundle
}

// syncTaskLLMState publishes a persisted chain snapshot on the live task.
func (s *Server) syncTaskLLMState(row *db.Task) {
	if row == nil {
		return
	}
	id := fmt.Sprintf("%d", row.ID)
	s.m.mu.Lock()
	if task := s.m.tasks[id]; task != nil {
		task.setLLMState(row.LLMProfileID, row.ActiveLLMProfileID, row.LLMProfileIDs, row.LLMChainRevision, row.LLMFailoverState, row.LLMFailoverReason)
	}
	s.m.mu.Unlock()
}

// emitTaskLLMTransition records an automatic switch or exhaustion.
func (s *Server) emitTaskLLMTransition(t *Task, transition db.TaskLLMTransition, cause error) {
	if t == nil {
		return
	}
	previous := s.llmAuditProfile(transition.PreviousProfileID)
	var next *llmAuditProfile
	if transition.NextProfileID != nil {
		next = s.llmAuditProfile(*transition.NextProfileID)
	}
	mode, kind := "automatic", "llm_switch"
	summary := fmt.Sprintf("%s quota exhausted", llmAuditProfileLabel(previous))
	if transition.NextProfileID != nil {
		summary += fmt.Sprintf(", subsequent calls switched to %s", llmAuditProfileLabel(next))
	} else {
		mode, kind = "exhausted", "llm_failover"
		summary += ", profile chain exhausted"
	}
	metadata, _ := json.Marshal(llmActivityMetadata{LLMTransition: llmTransitionAudit{
		Mode: mode, Reason: cause.Error(), Previous: previous, Next: next,
	}})
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: kind, IsError: transition.ChainExhausted, Summary: summary, Detail: cause.Error(), Metadata: metadata})
	log.Printf("[llm-failover] task %s: %s", t.ID, summary)
}

func (s *Server) llmAuditProfile(id int64) *llmAuditProfile {
	if id <= 0 || s.m == nil || s.m.pg == nil {
		return nil
	}
	p, err := s.m.pg.ProfileByID(id)
	if err != nil || p == nil {
		return &llmAuditProfile{ID: id, Name: fmt.Sprintf("profile #%d", id)}
	}
	return &llmAuditProfile{ID: p.ID, Name: p.Name, Format: p.Format, Model: p.Model}
}

func llmAuditProfileLabel(profile *llmAuditProfile) string {
	if profile == nil {
		return "default profile"
	}
	name := profile.Name
	if name == "" {
		name = fmt.Sprintf("profile #%d", profile.ID)
	}
	var detail []string
	if profile.Format != "" {
		detail = append(detail, profile.Format)
	}
	if profile.Model != "" {
		detail = append(detail, profile.Model)
	}
	if len(detail) == 0 {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, strings.Join(detail, " / "))
}

func sameOptionalID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// emitManualTaskLLMSwitch records an operator-driven chain edit.
func (s *Server) emitManualTaskLLMSwitch(t *Task, previousID, nextID *int64) db.Activity {
	var previous, next *llmAuditProfile
	if previousID != nil {
		previous = s.llmAuditProfile(*previousID)
	}
	if nextID != nil {
		next = s.llmAuditProfile(*nextID)
	}
	summary := fmt.Sprintf("user manually switched the task LLM from %s to %s", llmAuditProfileLabel(previous), llmAuditProfileLabel(next))
	metadata, _ := json.Marshal(llmActivityMetadata{LLMTransition: llmTransitionAudit{
		Mode: "manual", Reason: "user manually switched the task LLM", Previous: previous, Next: next,
	}})
	return s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "llm_switch", Summary: summary, Detail: summary, Metadata: metadata})
}
