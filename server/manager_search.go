// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"strings"

	"github.com/itskaism/kudeta/agent"
)

const settingWebSearchSearXNGURL = "web_search_searxng_url"

func validWebSearchBackend(backend string) bool {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "", "ddgs", "public", "brave-free", "tavily", deepSeekWebSearchBackend, "searxng":
		return true
	default:
		return false
	}
}

// WebSearchSearXNGURL returns the persisted self-hosted SearXNG base URL.
func (m *Manager) WebSearchSearXNGURL() string {
	if m == nil || m.pg == nil {
		return ""
	}
	v, _, _ := m.pg.GetSetting(settingWebSearchSearXNGURL)
	return strings.TrimSpace(v)
}

// SetWebSearchSearXNGURL validates and persists the self-hosted SearXNG base
// URL. An empty string clears the setting.
func (m *Manager) SetWebSearchSearXNGURL(raw string) error {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed != "" {
		if _, err := agent.ValidateSearXNGURL(trimmed); err != nil {
			return err
		}
	}
	if m == nil || m.pg == nil {
		return nil
	}
	return m.pg.SetSetting(settingWebSearchSearXNGURL, trimmed)
}

// WebSearch returns the current search config: switch, backend ("ddgs" |
// "public" | "brave-free" | "tavily" | "deepseek"), Brave key, Tavily key
// (both empty unless saved) and the dedicated egress proxy (empty = direct).
func (m *Manager) WebSearch() (on bool, backend, braveKey, tavilyKey, proxy string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	backend = strings.ToLower(strings.TrimSpace(m.webSearchBackend))
	if backend == "" {
		backend = defaultWebSearchBackend
	}
	return m.webSearchOn, backend, m.braveKey, m.tavilyKey, m.webSearchProxy
}

// WebSearchOpts reshapes the config into the agent struct each agent receives.
// Search turns itself off when a keyed or URL-backed backend lacks its config,
// so a half-configured backend never silently loses the tool at session build.
func (m *Manager) WebSearchOpts() agent.WebSearchOpts {
	on, backend, braveKey, tavilyKey, proxy := m.WebSearch()
	searxngURL := m.WebSearchSearXNGURL()
	if on && backend == "brave-free" && strings.TrimSpace(braveKey) == "" {
		on = false
	}
	if on && backend == "tavily" && strings.TrimSpace(tavilyKey) == "" {
		on = false
	}
	if on && backend == "searxng" && strings.TrimSpace(searxngURL) == "" {
		on = false
	}
	o := agent.WebSearchOpts{
		Enabled:    on,
		Backend:    backend,
		BraveKey:   braveKey,
		TavilyKey:  tavilyKey,
		SearXNGURL: searxngURL,
		Proxy:      proxy,
	}
	if backend == deepSeekWebSearchBackend {
		o.DeepSeekBaseURL, o.DeepSeekAPIKey, o.DeepSeekModel = m.deepSeekSearchCreds()
	}
	return o
}

// deepSeekSearchCreds borrows base URL, key and model from the active LLM profile
// (the deepseek backend has none of its own). Whether the profile can actually
// drive server-side search — DeepSeek offers it only on the Anthropic-format
// endpoint — is not checked here: the UI states the requirement and a bad profile
// simply fails at search or Test time, like any other bad key.
func (m *Manager) deepSeekSearchCreds() (baseURL, apiKey, model string) {
	if m.pg == nil {
		return "", "", ""
	}
	p, err := m.pg.ActiveProfile()
	if err != nil || p == nil {
		return "", "", ""
	}
	return p.BaseURL, p.APIKey, p.Model
}

// SetWebSearch persists and applies search settings. A nil braveKey, tavilyKey or
// proxy leaves the saved value alone (so flipping the switch keeps a key); pass a
// pointer to "" to clear. Callers rebuild agents (applyLLM) afterwards.
func (m *Manager) SetWebSearch(on bool, backend string, braveKey, tavilyKey, proxy *string) error {
	backend = strings.ToLower(strings.TrimSpace(backend))
	if backend == "" {
		backend = defaultWebSearchBackend
	}
	if !validWebSearchBackend(backend) {
		return fmt.Errorf("unknown web search backend %q (expected ddgs, public, brave-free, tavily, deepseek, or searxng)", backend)
	}
	if err := m.pg.SetBool(settingWebSearchOn, on); err != nil {
		return err
	}
	if err := m.pg.SetSetting(settingWebSearchBackend, backend); err != nil {
		return err
	}
	m.mu.Lock()
	m.webSearchOn = on
	m.webSearchBackend = backend
	m.mu.Unlock()
	if braveKey != nil {
		if err := m.pg.SetSetting(settingBraveKey, *braveKey); err != nil {
			return err
		}
		m.mu.Lock()
		m.braveKey = *braveKey
		m.mu.Unlock()
	}
	if tavilyKey != nil {
		if err := m.pg.SetSetting(settingTavilyKey, *tavilyKey); err != nil {
			return err
		}
		m.mu.Lock()
		m.tavilyKey = *tavilyKey
		m.mu.Unlock()
	}
	if proxy != nil {
		p := strings.TrimSpace(*proxy)
		if err := m.pg.SetSetting(settingWebSearchProxy, p); err != nil {
			return err
		}
		m.mu.Lock()
		m.webSearchProxy = p
		m.mu.Unlock()
	}
	return nil
}
