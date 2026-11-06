// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Asset interception matching and the block-then-allow gate. Rules are stored
// by asset_intercept.go and task_intercept.go; this file only evaluates them
// against a target's domain/IP/URL candidates.

// AssetInterceptKindLabel is the human label used in rejection messages.
func AssetInterceptKindLabel(kind string) string {
	switch kind {
	case "exact_domain":
		return "Domain (exact)"
	case "exact_ip":
		return "IP (exact)"
	case "exact_url":
		return "URL (exact)"
	case "fuzzy_domain":
		return "Domain (fuzzy)"
	case "fuzzy_ip":
		return "IP (fuzzy)"
	case "fuzzy_url":
		return "URL (fuzzy)"
	case "cidr":
		return "CIDR range"
	}
	return kind
}

// Reason renders a hit for an agent-facing message.
func (r AssetInterceptRule) Reason() string {
	reason := fmt.Sprintf("Matched asset interception rule [%s: %s]",
		AssetInterceptKindLabel(r.Kind), strings.TrimSpace(r.Pattern))
	if note := strings.TrimSpace(r.Note); note != "" {
		reason += " (" + note + ")"
	}
	return reason
}

// matchOne tests one rule and returns the candidate that matched.
func matchOne(rule AssetInterceptRule, domains, ips, urls []string) (string, bool) {
	pattern := strings.TrimSpace(rule.Pattern)
	if pattern == "" {
		return "", false
	}
	switch rule.Kind {
	case "exact_domain":
		for _, candidate := range domains {
			if strings.EqualFold(strings.TrimSpace(candidate), pattern) {
				return candidate, true
			}
		}
	case "exact_ip":
		for _, candidate := range ips {
			if strings.TrimSpace(candidate) == pattern {
				return candidate, true
			}
		}
	case "exact_url":
		for _, candidate := range urls {
			if strings.TrimSpace(candidate) == pattern {
				return candidate, true
			}
		}
	case "fuzzy_domain":
		needle := strings.ToLower(pattern)
		for _, candidate := range domains {
			if candidate != "" && strings.Contains(strings.ToLower(candidate), needle) {
				return candidate, true
			}
		}
	case "fuzzy_ip":
		for _, candidate := range ips {
			if candidate != "" && strings.Contains(candidate, pattern) {
				return candidate, true
			}
		}
	case "fuzzy_url":
		needle := strings.ToLower(pattern)
		for _, candidate := range urls {
			if candidate != "" && strings.Contains(strings.ToLower(candidate), needle) {
				return candidate, true
			}
		}
	case "cidr":
		_, network, err := net.ParseCIDR(pattern)
		if err != nil {
			return "", false
		}
		for _, candidate := range ips {
			if ip := net.ParseIP(strings.TrimSpace(candidate)); ip != nil && network.Contains(ip) {
				return candidate, true
			}
		}
	}
	return "", false
}

// MatchAssetInterceptRules returns the first enabled rule that matches and the
// concrete matched candidate.
func MatchAssetInterceptRules(rules []AssetInterceptRule, domains, ips, urls []string) (AssetInterceptRule, string, bool) {
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if value, ok := matchOne(rule, domains, ips, urls); ok {
			return rule, value, true
		}
	}
	return AssetInterceptRule{}, "", false
}

func appendCandidate(dst *[]string, value string) {
	if value = strings.TrimSpace(value); value != "" {
		*dst = append(*dst, value)
	}
}

// interceptCandidates splits a persisted asset into candidate values. A URL
// host is classified so a URL-only service still hits domain/IP rules.
func (a *Asset) interceptCandidates() (domains, ips, urls []string) {
	appendCandidate(&domains, a.Domain)
	appendCandidate(&domains, a.RootDomain)
	for _, domain := range a.BoundDomains {
		appendCandidate(&domains, domain)
	}
	appendCandidate(&ips, a.IP)
	appendCandidate(&urls, a.URL)
	if a.URL != "" {
		if parsed, err := url.Parse(a.URL); err == nil {
			if host := parsed.Hostname(); host != "" {
				if net.ParseIP(host) != nil {
					appendCandidate(&ips, host)
				} else {
					appendCandidate(&domains, host)
				}
			}
		}
	}
	return domains, ips, urls
}

// InterceptLabel identifies an asset in rejection messages.
func (a *Asset) InterceptLabel() string {
	target := fmt.Sprintf("#%d", a.ID)
	switch {
	case a.Domain != "":
		target = a.Domain
	case a.URL != "":
		target = a.URL
	case a.IP != "":
		target = a.IP
	}
	return fmt.Sprintf("Asset #%d[%s] %s", a.ID, a.Type, target)
}

func hasEnabledRule(rules []AssetInterceptRule) bool {
	for _, rule := range rules {
		if rule.Enabled {
			return true
		}
	}
	return false
}

// AssetGateDecision is the outcome of the block-then-allow gate. Reason is
// empty when Allowed is true.
type AssetGateDecision struct {
	Allowed bool
	Reason  string
}

// EvaluateAssetGate rejects on any enabled block hit, then rejects an enabled
// allow list without a hit. Without enabled allow rules the allow gate is inert.
func EvaluateAssetGate(blockRules, allowRules []AssetInterceptRule, domains, ips, urls []string) AssetGateDecision {
	if rule, _, hit := MatchAssetInterceptRules(blockRules, domains, ips, urls); hit {
		return AssetGateDecision{Reason: rule.Reason()}
	}
	if hasEnabledRule(allowRules) {
		if _, _, hit := MatchAssetInterceptRules(allowRules, domains, ips, urls); !hit {
			return AssetGateDecision{Reason: "Not in the task's allowed (whitelist) scope; testing is not permitted"}
		}
	}
	return AssetGateDecision{Allowed: true}
}

// AssetInterceptHit is an asset that failed the gate.
type AssetInterceptHit struct {
	Asset  *Asset
	Reason string
}

// Describe renders the asset and the rejection reason.
func (h AssetInterceptHit) Describe() string {
	return fmt.Sprintf("%s → %s", h.Asset.InterceptLabel(), h.Reason)
}

// ListAssetInterceptRules lets callers holding only an AssetStore read rules.
func (s *AssetStore) ListAssetInterceptRules() ([]AssetInterceptRule, error) {
	return s.db.ListAssetInterceptRules()
}

// CheckAssetsIntercept gates the given assets: global rules plus the task's
// block rules, against the task's allow rules. Assets are read unfiltered so
// scope never weakens interception.
func (s *AssetStore) CheckAssetsIntercept(taskID int64, ids []int64) ([]AssetInterceptHit, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	blockRules, err := s.db.ListAssetInterceptRules()
	if err != nil {
		return nil, err
	}
	var allowRules []AssetInterceptRule
	if taskID > 0 {
		taskBlock, taskAllow, err := s.TaskInterceptRulesSplit(taskID)
		if err != nil {
			return nil, err
		}
		blockRules = append(blockRules, taskBlock...)
		allowRules = taskAllow
	}
	if len(blockRules) == 0 && !hasEnabledRule(allowRules) {
		return nil, nil
	}
	assets, err := s.GetByIDs(ids)
	if err != nil {
		return nil, err
	}
	var hits []AssetInterceptHit
	for _, asset := range assets {
		domains, ips, urls := asset.interceptCandidates()
		if decision := EvaluateAssetGate(blockRules, allowRules, domains, ips, urls); !decision.Allowed {
			hits = append(hits, AssetInterceptHit{Asset: asset, Reason: decision.Reason})
		}
	}
	return hits, nil
}
