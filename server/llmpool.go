// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"log"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmpool"
)

// Failover pool wiring.
//
// Only the global active-profile path pools by default. A profile bound to an
// agent or pinned to a task owns its endpoint exclusively, so a failure stays a
// failure unless the bound-fallback switch is on. Chain order is the head
// (active, or the explicitly bound profile) followed by the remaining profiles
// by descending priority; excluded profiles are left out. Breaker state is
// process-wide, so rebuilding a pool keeps what earlier calls learned.

// newLLMHealthRegistry builds the process registry and mirrors breaker writes
// into storage asynchronously. The in-memory copy is authoritative; persistence
// is best effort. Unexpired rows are restored so a restart does not reset a
// cooling-off window.
func newLLMHealthRegistry(pg *db.DB) *llmpool.Registry {
	if pg == nil {
		return llmpool.NewRegistry(nil, nil)
	}
	persist := func(id int64, st llmpool.State) {
		row := db.LLMHealth{ProfileID: id, Fails: st.Fails, Trips: st.Trips, LastError: st.LastError}
		if !st.OpenUntil.IsZero() {
			until := st.OpenUntil
			row.OpenUntil = &until
		}
		go func() {
			if err := pg.SaveLLMHealth(row); err != nil {
				log.Printf("[llmpool] persist breaker state: %v", err)
			}
		}()
	}
	forget := func(id int64) {
		go func() { _ = pg.ClearLLMHealth(id) }()
	}
	registry := llmpool.NewRegistry(persist, forget)
	rows, err := pg.LoadLLMHealth()
	if err != nil {
		return registry
	}
	for _, row := range rows {
		state := llmpool.State{Fails: row.Fails, Trips: row.Trips, LastError: row.LastError, LastAt: row.LastAt}
		if row.OpenUntil != nil {
			state.OpenUntil = *row.OpenUntil
		}
		registry.Restore(row.ProfileID, state)
		log.Printf("[llmpool] restored breaker state: profile #%d cooling until %s", row.ProfileID, state.OpenUntil.Format(time.RFC3339))
	}
	return registry
}

// poolMember renders one profile as a chain member. The provider comes from the
// shared per-profile cache, so all agents on a profile also share its rate
// limiter. Unbuildable profiles are dropped.
func (s *Server) poolMember(p *db.LLMProfile, rank int) *llmpool.Member {
	provider, cfg, ok := s.providerForProfile(p.ID)
	if !ok {
		return nil
	}
	return &llmpool.Member{
		ID: p.ID, Name: p.Name, Model: p.Model, Format: p.Format,
		Priority: p.Priority, Active: p.IsDefault, Rank: rank,
		WindowTokens: cfg.CompactionWindow(), Prov: provider,
	}
}

// poolChain assembles the chain around an already-built head provider. It
// returns nil when failover is off or fewer than two usable members remain;
// callers then keep the bare provider. The head is passed in so applyLLM's
// provider is reused rather than built twice.
func (s *Server) poolChain(headID int64, headProvider llm.Provider, headCfg agent.Config) *llmpool.Pool {
	if s.m == nil || s.m.pg == nil || !s.m.LLMPoolEnabled() {
		return nil
	}
	profiles, err := s.m.pg.PoolProfiles()
	if err != nil {
		log.Printf("[llmpool] load chain: %v", err)
		return nil
	}
	head := findProfile(profiles, headID)
	if head == nil {
		// The head may be excluded from the pool; it still has to lead.
		head, err = s.m.pg.ProfileByID(headID)
		if err != nil || head == nil {
			return nil
		}
	}
	members := []*llmpool.Member{{
		ID: head.ID, Name: head.Name, Model: head.Model, Format: head.Format,
		Priority: head.Priority, Active: head.IsDefault, Rank: llmpool.RankActive,
		WindowTokens: headCfg.CompactionWindow(), Prov: headProvider,
	}}
	for _, p := range profiles {
		if p.ID == headID {
			continue
		}
		// In a bound-fallback chain the active profile is not the head, but it
		// still ranks above every ordinary fallback.
		rank := p.Priority
		if p.IsDefault {
			rank = llmpool.RankActive - 1
		}
		if m := s.poolMember(p, rank); m != nil {
			members = append(members, m)
		}
	}
	if len(members) < 2 {
		return nil
	}
	return llmpool.New(members, s.llmHealth)
}

func findProfile(profiles []*db.LLMProfile, id int64) *db.LLMProfile {
	for _, p := range profiles {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// poolForActive wraps the globally active provider. With failover off or no
// alternatives the provider is returned unchanged.
func (s *Server) poolForActive(activeID int64, provider llm.Provider, cfg agent.Config) llm.Provider {
	pool := s.poolChain(activeID, provider, cfg)
	if pool == nil {
		return provider
	}
	names := make([]string, 0, len(pool.Members()))
	for _, member := range pool.Members() {
		names = append(names, member.Name+"/"+member.Model)
	}
	log.Printf("[llmpool] pooling enabled, chain (%d): %v", len(names), names)
	return pool
}

// poolForBinding wraps a bound profile with the chain, but only when both the
// master switch and the bound-fallback switch are on.
func (s *Server) poolForBinding(id int64, provider llm.Provider, cfg agent.Config) llm.Provider {
	if s.m == nil || !s.m.LLMPoolEnabled() || !s.m.LLMPoolBindFallback() {
		return provider
	}
	if pool := s.poolChain(id, provider, cfg); pool != nil {
		return pool
	}
	return provider
}

// LLMPoolMemberStatus is one chain row as the UI renders it. Excluded rows are
// shown too, so an operator can see why a profile is not a target.
type LLMPoolMemberStatus struct {
	ProfileID string `json:"profile_id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Format    string `json:"format"`
	Priority  int    `json:"priority"`
	Active    bool   `json:"active"`
	Excluded  bool   `json:"excluded"`
	// State is "ok", "degraded" (failing, not tripped) or "tripped".
	State        string `json:"state"`
	Fails        int    `json:"fails"`
	Trips        int    `json:"trips"`
	CooldownSecs int    `json:"cooldown_secs"`
	LastError    string `json:"last_error,omitempty"`
	LastAt       string `json:"last_at,omitempty"`
}

// llmPoolStatus reports the switches, the chain and every breaker state.
func (s *Server) llmPoolStatus() map[string]any {
	out := map[string]any{
		"enabled":       false,
		"bind_fallback": false,
		"chain":         []LLMPoolMemberStatus{},
	}
	if s.m == nil || s.m.pg == nil {
		return out
	}
	out["enabled"] = s.m.LLMPoolEnabled()
	out["bind_fallback"] = s.m.LLMPoolBindFallback()

	profiles, err := s.m.pg.ListProfiles()
	if err != nil {
		return out
	}
	health := s.llmHealth.Snapshot()
	now := time.Now()
	chain := make([]LLMPoolMemberStatus, 0, len(profiles))
	for _, p := range profiles {
		state := health[p.ID]
		row := LLMPoolMemberStatus{
			ProfileID: i64s(p.ID), Name: p.Name, Model: p.Model, Format: p.Format,
			Priority: p.Priority, Active: p.IsDefault, Excluded: p.PoolExclude,
			State: "ok", Fails: state.Fails, Trips: state.Trips,
			LastError: state.LastError,
		}
		switch {
		case state.Open():
			row.State = "tripped"
			row.CooldownSecs = int(state.OpenUntil.Sub(now).Seconds()) + 1
		case state.Fails > 0:
			row.State = "degraded"
		}
		if !state.LastAt.IsZero() {
			row.LastAt = state.LastAt.Format(time.RFC3339)
		}
		chain = append(chain, row)
	}
	sortPoolStatus(chain)
	out["chain"] = chain
	return out
}

// sortPoolStatus puts the list in live-chain order: active first, then
// descending priority. Input arrives id-ordered and the sort is stable, so
// equal priorities keep it.
func sortPoolStatus(rows []LLMPoolMemberStatus) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && poolLess(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func poolLess(a, b LLMPoolMemberStatus) bool {
	if a.Active != b.Active {
		return a.Active
	}
	return a.Priority > b.Priority
}
