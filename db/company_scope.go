// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// ParsedScope is one validated scope rule. Exactly one of Domain, Net or Value
// is meaningful, selected by Kind; Raw is the original input.
type ParsedScope struct {
	Kind   string
	Domain string
	Net    string
	Value  string
	Raw    string
}

// ScopeInput is the structured API form of a rule. An empty Kind selects the
// same automatic classification as a single textarea line.
type ScopeInput struct {
	Kind  string `json:"kind,omitempty"`
	Value string `json:"value"`
}

// NormalizeICP folds case and removes every Unicode whitespace rune. ICP
// comparison is otherwise exact.
func NormalizeICP(value string) string {
	value = strings.TrimSpace(value)
	return strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, value))
}

func normalizeKeyword(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

// looksLikeIPAddress reports whether text has the shape of an address (possibly
// malformed) rather than a domain or keyword.
func looksLikeIPAddress(value string) bool {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "://") || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return false
	}
	if strings.Count(value, ":") >= 2 {
		// Two or more colon groups are IPv6 territory. Accept a malformed tail
		// only after enough address-looking structure to rule out "a:b:c" prose.
		groups := 0
		for _, part := range strings.Split(value, ":") {
			if part == "" {
				if groups > 0 || strings.HasPrefix(value, "::") {
					return true
				}
				continue
			}
			if len(part) > 4 {
				return false
			}
			for _, r := range part {
				if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
					return false
				}
			}
			groups++
			if groups >= 2 {
				return true
			}
		}
		return false
	}
	if !strings.Contains(value, ".") {
		return false
	}
	for _, r := range value {
		if r != '.' && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// ParseScopeInput validates one explicitly typed rule. An empty Kind uses the
// automatic classifier.
func ParseScopeInput(input ScopeInput) (ParsedScope, error) {
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	raw := strings.TrimSpace(input.Value)
	if kind == "" {
		return ParseAutoScopeLine(raw)
	}
	switch kind {
	case "domain", "ip", "cidr":
		rule, err := ParseScopeLine(raw)
		if err != nil {
			return rule, err
		}
		if rule.Kind != kind {
			return ParsedScope{Kind: kind, Raw: raw}, fmt.Errorf("%q is not a valid %s scope", raw, kind)
		}
		return rule, nil
	case "icp":
		value := NormalizeICP(raw)
		if value == "" {
			return ParsedScope{Kind: kind, Raw: raw}, fmt.Errorf("ICP must not be empty")
		}
		return ParsedScope{Kind: kind, Value: value, Raw: raw}, nil
	case "keyword":
		value := normalizeKeyword(raw)
		if value == "" {
			return ParsedScope{Kind: kind, Raw: raw}, fmt.Errorf("company keyword must not be empty")
		}
		return ParsedScope{Kind: kind, Value: value, Raw: raw}, nil
	default:
		return ParsedScope{Kind: kind, Raw: raw}, fmt.Errorf("unsupported scope kind: %s", kind)
	}
}

// ParseAutoScopeLine classifies an untyped line. Network and domain shapes stay
// strict so a typo cannot silently degrade into an inert keyword rule.
func ParseAutoScopeLine(line string) (ParsedScope, error) {
	raw := strings.TrimSpace(line)
	if raw == "" {
		return ParsedScope{}, fmt.Errorf("empty line")
	}
	if _, _, err := net.ParseCIDR(raw); err == nil {
		return ParseScopeLine(raw)
	}
	if ip := net.ParseIP(raw); ip != nil {
		return ParseScopeLine(raw)
	}
	if slash := strings.LastIndexByte(raw, '/'); slash > 0 {
		if address := strings.TrimSpace(raw[:slash]); net.ParseIP(address) != nil || looksLikeIPAddress(address) {
			return ParsedScope{Raw: raw}, fmt.Errorf("invalid CIDR: %s", raw)
		}
	}
	if looksLikeIPAddress(raw) {
		return ParsedScope{Raw: raw}, fmt.Errorf("invalid IP: %s", raw)
	}
	if strings.Contains(raw, "://") || (strings.Contains(raw, ".") && strings.IndexFunc(raw, unicode.IsSpace) < 0) {
		return ParseScopeLine(raw)
	}
	// Filing numbers carry no dot. Text that picked one up (a domain or a
	// version) would become a never-matching ICP rule, so it stays a keyword.
	lower := strings.ToLower(raw)
	if !strings.ContainsAny(raw, ".\uff0e\u3002") &&
		(strings.Contains(lower, "icp") || strings.Contains(lower, "filing")) {
		return ParseScopeInput(ScopeInput{Kind: "icp", Value: raw})
	}
	return ParseScopeInput(ScopeInput{Kind: "keyword", Value: raw})
}

// scopeHostname extracts and validates one hostname, tolerating URL input.
func scopeHostname(raw string) (string, error) {
	candidate := strings.TrimSpace(raw)
	if candidate == "" {
		return "", fmt.Errorf("hostname is empty")
	}
	switch {
	case strings.HasPrefix(candidate, "//"):
		candidate = "http:" + candidate
	case !strings.Contains(candidate, "://"):
		candidate = "http://" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Host == "" {
		if err == nil {
			err = fmt.Errorf("missing hostname")
		}
		return "", err
	}
	host := strings.TrimSuffix(strings.TrimSpace(parsed.Hostname()), ".")
	if host == "" {
		return "", fmt.Errorf("hostname is empty")
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	host, err = idna.Lookup.ToASCII(host)
	if err != nil {
		return "", err
	}
	host = strings.ToLower(host)
	if len(host) > 253 {
		return "", fmt.Errorf("domain exceeds 253 characters")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("domain needs at least two labels")
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid domain label")
		}
		for _, r := range label {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
				return "", fmt.Errorf("domain contains invalid characters")
			}
		}
	}
	return host, nil
}

// ParseScopeLine classifies and validates one root domain, address or CIDR.
// Broad networks and bare suffixes are rejected so a rule cannot sweep the
// internet; ranges must be CIDR.
func ParseScopeLine(line string) (ParsedScope, error) {
	raw := strings.TrimSpace(line)
	rule := ParsedScope{Raw: raw}
	if raw == "" {
		return rule, fmt.Errorf("empty line")
	}
	// CIDR first: URL parsing would treat its slash as a path separator.
	if _, network, err := net.ParseCIDR(raw); err == nil {
		ones, bits := network.Mask.Size()
		if bits == 32 && ones < 16 {
			return rule, fmt.Errorf("network too broad (IPv4 requires >= /16): %s", raw)
		}
		if bits == 128 && ones < 32 {
			return rule, fmt.Errorf("network too broad (IPv6 requires >= /32): %s", raw)
		}
		rule.Kind, rule.Net = "cidr", network.String()
		return rule, nil
	}
	if ip := net.ParseIP(raw); ip != nil {
		rule.Kind = "ip"
		rule.Net = ip.String() + "/32"
		if ip.To4() == nil {
			rule.Net = ip.String() + "/128"
		}
		return rule, nil
	}
	host, err := scopeHostname(raw)
	if err != nil {
		return rule, fmt.Errorf("not recognizable as a valid domain/IP/CIDR: %s", raw)
	}
	if ip := net.ParseIP(host); ip != nil {
		rule.Kind = "ip"
		rule.Net = ip.String() + "/32"
		if ip.To4() == nil {
			rule.Net = ip.String() + "/128"
		}
		return rule, nil
	}
	if looksLikeIPAddress(host) {
		return rule, fmt.Errorf("invalid IP: %s", raw)
	}
	if strings.Contains(raw, "-") && strings.Count(raw, ".") >= 6 {
		return rule, fmt.Errorf("express IP ranges as CIDR (e.g. 1.2.3.0/24): %s", raw)
	}
	domain := DomainKey(host)
	if suffix, icann := publicsuffix.PublicSuffix(domain); icann && suffix == domain {
		return rule, fmt.Errorf("a bare TLD cannot be used as a scope: %s", raw)
	}
	rule.Kind, rule.Domain = "domain", domain
	return rule, nil
}
