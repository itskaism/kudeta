// SPDX-License-Identifier: AGPL-3.0-or-later
// Package scope compiles an engagement's authorized target scope into a
// deterministic policy and decides whether a tool call stays inside it.
//
// The engine already injects free-text constraints into prompts, but a prompt is
// advisory: a worker that scans an unrelated neighbour is not stopped. This
// package is the program-verified half — every network-reaching tool call is
// checked before it runs and denied with a reason when it leaves the pinned
// scope. Deny always wins, so an exclusion under a wildcard allow still holds.
//
// Rule grammar (one per line, '#' starts a comment):
//
//	allow example.com            exact host
//	allow *.example.com          any subdomain (not the apex)
//	allow *.example.com:8443     same, one port
//	allow 10.20.0.0/16           CIDR, IPv4 or IPv6
//	allow https://example.com/p  URL prefix
//	deny  admin.example.com      exclusion
//
// With no allow rule the scope is open (everything allowed); adding one turns
// the default into deny. A rule without a port matches every port.
package scope

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Verdict is the outcome of one target check.
type Verdict int

const (
	Allow Verdict = iota
	Ask
	Deny
)

func (v Verdict) String() string {
	switch v {
	case Allow:
		return "allow"
	case Ask:
		return "ask"
	default:
		return "deny"
	}
}

type ruleKind int

const (
	kindHost ruleKind = iota
	kindWildcard
	kindCIDR
	kindURLPrefix
)

type rule struct {
	raw      string
	kind     ruleKind
	host     string // lower-case, no port
	port     int    // 0 = any
	net      *net.IPNet
	pathPref string // for kindURLPrefix
}

// Policy is a compiled, immutable scope. Digest pins the exact revision.
type Policy struct {
	allow  []rule
	deny   []rule
	digest string
	source string
}

// Version identifies the compiled document by content.
func (p *Policy) Digest() string { return p.digest }

// Source returns the normalized rule text the policy was compiled from.
func (p *Policy) Source() string { return p.source }

// Open reports whether the policy has no allow rules (default allow).
func (p *Policy) Open() bool { return len(p.allow) == 0 }

// HasIPRules reports whether any rule matches IP addresses. Without one, a
// hostname verdict cannot be narrowed by resolving it, so callers may skip DNS.
func (p *Policy) HasIPRules() bool { return hasCIDR(p.allow) || hasCIDR(p.deny) }

func hasCIDR(rules []rule) bool {
	for _, r := range rules {
		if r.kind == kindCIDR {
			return true
		}
	}
	return false
}

// CheckIP decides one resolved address against the IP rules only. A deny CIDR
// wins; otherwise, when the policy authorizes any CIDR, the address must fall
// inside one. A policy with only deny CIDRs passes everything else.
func (p *Policy) CheckIP(ip string, port int) (Verdict, string) {
	ip = strings.ToLower(strings.TrimSpace(ip))
	if r, ok := matchesAny(p.deny, ip, port, ""); ok {
		return Deny, "excluded by rule `deny " + normalizeRule(r) + "`"
	}
	if _, ok := matchesAny(p.allow, ip, port, ""); ok {
		return Allow, ""
	}
	if hasCIDR(p.allow) {
		return Deny, "resolved address not covered by the authorized scope"
	}
	return Allow, ""
}

// ExplicitIPAllowed distinguishes an operator-authorized internal address from
// a hostname that unexpectedly resolves into an internal/control-plane range.
// URL rules with a literal IP also count; their path is checked on the request.
func (p *Policy) ExplicitIPAllowed(address string, port int) bool {
	ip := net.ParseIP(address)
	if ip == nil {
		return false
	}
	for _, r := range p.allow {
		if r.port != 0 && r.port != port {
			continue
		}
		if r.kind == kindCIDR && r.net.Contains(ip) {
			return true
		}
		if (r.kind == kindHost || r.kind == kindURLPrefix) && net.ParseIP(r.host) != nil && ip.Equal(net.ParseIP(r.host)) {
			return true
		}
	}
	return false
}

// Compile parses rule text. Unknown directives and malformed values are errors:
// a silently ignored line in an authorization document is worse than a failure.
func Compile(text string) (*Policy, error) {
	p := &Policy{}
	var lines []string
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if i := strings.Index(line, "#"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("scope line %q: want `<allow|deny> <target>`", line)
		}
		action := strings.ToLower(fields[0])
		if action != "allow" && action != "deny" {
			return nil, fmt.Errorf("scope line %q: action must be allow or deny", line)
		}
		r, err := parseRule(fields[1])
		if err != nil {
			return nil, fmt.Errorf("scope line %q: %w", line, err)
		}
		lines = append(lines, action+" "+normalizeRule(r))
		if action == "allow" {
			p.allow = append(p.allow, r)
		} else {
			p.deny = append(p.deny, r)
		}
	}
	sort.Strings(lines)
	p.source = strings.Join(lines, "\n")
	sum := sha256.Sum256([]byte(p.source))
	p.digest = hex.EncodeToString(sum[:])
	return p, nil
}

func parseRule(spec string) (rule, error) {
	raw := spec
	if strings.Contains(spec, "://") {
		u, err := url.Parse(spec)
		if err != nil || u.Hostname() == "" {
			return rule{}, fmt.Errorf("invalid URL %q", spec)
		}
		port := portOf(u)
		return rule{raw: raw, kind: kindURLPrefix, host: strings.ToLower(u.Hostname()), port: port,
			pathPref: ensureSlash(u.EscapedPath())}, nil
	}
	hostport := spec
	if _, _, err := net.ParseCIDR(spec); err == nil {
		_, n, _ := net.ParseCIDR(spec)
		return rule{raw: raw, kind: kindCIDR, net: n}, nil
	}
	if slash := strings.IndexByte(spec, '/'); slash >= 0 {
		if i := strings.LastIndexByte(spec, ':'); i > slash {
			if _, n, err := net.ParseCIDR(spec[:i]); err == nil {
				p, err := strconv.Atoi(spec[i+1:])
				if err != nil || p <= 0 || p > 65535 {
					return rule{}, fmt.Errorf("invalid port %q", spec[i+1:])
				}
				return rule{raw: raw, kind: kindCIDR, net: n, port: p}, nil
			}
		}
	}
	host := hostport
	port := 0
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		host = h
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return rule{}, fmt.Errorf("invalid port %q", p)
		}
		port = n
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return rule{}, fmt.Errorf("empty host")
	}
	if ip := net.ParseIP(host); ip != nil {
		bits := 128
		if ip.To4() != nil {
			bits = 32
		}
		return rule{raw: raw, kind: kindCIDR, net: &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}, port: port}, nil
	}
	if strings.HasPrefix(host, "*.") {
		suffix := host[2:]
		if len(suffix) == 0 {
			return rule{}, fmt.Errorf("empty wildcard suffix")
		}
		if strings.Contains(suffix, "*") {
			return rule{}, fmt.Errorf("only one leading wildcard is supported")
		}
		return rule{raw: raw, kind: kindWildcard, host: suffix, port: port}, nil
	}
	if strings.Contains(host, "*") {
		return rule{}, fmt.Errorf("wildcard must be leading (*.example.com)")
	}
	return rule{raw: raw, kind: kindHost, host: host, port: port}, nil
}

func normalizeRule(r rule) string {
	switch r.kind {
	case kindWildcard:
		return "*." + r.host + portSuffix(r.port)
	case kindCIDR:
		if r.port == 0 {
			return r.net.String()
		}
		return r.net.String() + portSuffix(r.port)
	case kindURLPrefix:
		return "https://" + r.host + portSuffix(r.port) + r.pathPref
	default:
		return r.host + portSuffix(r.port)
	}
}

func portSuffix(port int) string {
	if port == 0 {
		return ""
	}
	return ":" + strconv.Itoa(port)
}

func ensureSlash(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func portOf(u *url.URL) int {
	if u.Port() == "" {
		switch u.Scheme {
		case "https":
			return 443
		case "http":
			return 80
		}
		return 0
	}
	n, _ := strconv.Atoi(u.Port())
	return n
}

func (r rule) matches(host string, port int, path string) bool {
	if r.port != 0 && port != 0 && r.port != port {
		return false
	}
	switch r.kind {
	case kindHost:
		return host == r.host
	case kindWildcard:
		return strings.HasSuffix(host, "."+r.host)
	case kindCIDR:
		ip := net.ParseIP(host)
		return ip != nil && r.net.Contains(ip)
	case kindURLPrefix:
		return host == r.host && strings.HasPrefix(ensureSlash(path), r.pathPref)
	}
	return false
}

func matchesAny(rules []rule, host string, port int, path string) (rule, bool) {
	for _, r := range rules {
		if r.matches(host, port, path) {
			return r, true
		}
	}
	return rule{}, false
}

// Check decides one target. Deny beats allow; with allow rules present an
// unmatched target is denied, without them it is allowed.
func (p *Policy) Check(host string, port int, path string) (Verdict, string) {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return Allow, ""
	}
	if r, ok := matchesAny(p.deny, host, port, path); ok {
		return Deny, "excluded by rule `deny " + normalizeRule(r) + "`"
	}
	if _, ok := matchesAny(p.allow, host, port, path); ok {
		return Allow, ""
	}
	if p.Open() {
		return Allow, ""
	}
	// The executor's own relay/agent endpoint lives on loopback inside the
	// private namespace, so a proxy flag must not cost a scope denial. A rule
	// that names the host with a narrower path keeps its path decision.
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() && !hostRuled(p.allow, host, port) {
		return Allow, ""
	}
	return Deny, "not covered by the authorized scope"
}

// CheckHost decides whether host is authorized regardless of HTTP path. A
// URL-prefix allow rule authorizes its host for host-only operations such as
// DNS resolution, while host-level deny rules still block the host.
func (p *Policy) CheckHost(host string) (Verdict, string) {
	if p == nil {
		return Allow, ""
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
	if host == "" {
		return Allow, ""
	}
	// Host-wide deny rules override any allow rule.
	for _, r := range p.deny {
		if r.kind == kindURLPrefix || r.port != 0 {
			continue
		}
		if r.matches(host, 0, "") {
			return Deny, "excluded by rule `deny " + normalizeRule(r) + "`"
		}
	}
	var lastDeny *rule
	for _, r := range p.allow {
		if !ruleMatchesHost(r, host) {
			continue
		}
		if d, denied := denyOverridesAllowHost(p.deny, r, host); denied {
			dd := d
			lastDeny = &dd
			continue
		}
		return Allow, ""
	}
	if lastDeny != nil {
		return Deny, "excluded by rule `deny " + normalizeRule(*lastDeny) + "`"
	}
	if p.Open() {
		return Allow, ""
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() && !hostRuled(p.allow, host, 0) {
		return Allow, ""
	}
	return Deny, "not covered by the authorized scope"
}

// HasPathRestrictions reports whether any allow or deny rule in the policy is
// a URL-prefix rule targeting host.
func (p *Policy) HasPathRestrictions(host string) bool {
	if p == nil {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), "."))
	if host == "" {
		return false
	}
	for _, r := range p.allow {
		if r.kind == kindURLPrefix && strings.TrimSuffix(r.host, ".") == host {
			return true
		}
	}
	for _, r := range p.deny {
		if r.kind == kindURLPrefix && strings.TrimSuffix(r.host, ".") == host {
			return true
		}
	}
	return false
}

func ruleMatchesHost(r rule, host string) bool {
	switch r.kind {
	case kindHost, kindURLPrefix:
		return strings.TrimSuffix(r.host, ".") == host
	case kindWildcard:
		return strings.HasSuffix(host, "."+r.host)
	case kindCIDR:
		ip := net.ParseIP(host)
		return ip != nil && r.net.Contains(ip)
	}
	return false
}

// denyOverridesAllowHost reports whether a deny rule completely blocks the
// host-level surface granted by allowRule.
func denyOverridesAllowHost(denies []rule, allowRule rule, host string) (rule, bool) {
	path := ""
	if allowRule.kind == kindURLPrefix {
		path = allowRule.pathPref
	}
	for _, d := range denies {
		if d.port != 0 && (allowRule.port == 0 || d.port != allowRule.port) {
			continue
		}
		if d.kind == kindURLPrefix {
			if allowRule.kind != kindURLPrefix && d.pathPref != "/" {
				continue
			}
			if strings.TrimSuffix(d.host, ".") == host && strings.HasPrefix(ensureSlash(path), d.pathPref) {
				return d, true
			}
			continue
		}
		if ruleMatchesHost(d, host) {
			return d, true
		}
	}
	return rule{}, false
}

// hostRuled reports whether any rule names this host regardless of path.
func hostRuled(rules []rule, host string, port int) bool {
	for _, r := range rules {
		if r.port != 0 && r.port != port {
			continue
		}
		switch r.kind {
		case kindHost, kindURLPrefix:
			if host == r.host {
				return true
			}
		case kindWildcard:
			if strings.HasSuffix(host, "."+r.host) {
				return true
			}
		case kindCIDR:
			if ip := net.ParseIP(host); ip != nil && r.net.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// Target is one network destination found in a tool call.
type Target struct {
	Host string
	Port int
	Path string
}

var (
	urlRE      = regexp.MustCompile("(?i)\\b(?:https?|ftp|ws|wss)://[^\\s\"'<>\\\\`]+")
	hostPortRE = regexp.MustCompile(`\b((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,63}|localhost)(?::(\d{1,5}))?\b`)
	ipv4RE     = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::(\d{1,5}))?\b`)
	bracketRE  = regexp.MustCompile(`\[([0-9A-Fa-f:.]+)\](?::(\d{1,5}))?`)
	tokenRE    = regexp.MustCompile(`\S+`)
	pathRE     = regexp.MustCompile(`\s(/[^\s"'<>|;&]*)`)
)

// exclusionFlags are tool flags whose following value is an excluded target, so
// it must not be checked against the scope.
var exclusionFlags = map[string]bool{
	"-exclude":        true,
	"--exclude":       true,
	"-exclude-file":   true,
	"--exclude-file":  true,
	"-exclude-hosts":  true,
	"--exclude-hosts": true,
}

// scrubExclusions blanks exclusion-flag values. Blanking rather than deleting
// keeps neighbouring tokens separated.
func scrubExclusions(text string) string {
	buf := []byte(text)
	blank := func(start, end int) {
		for i := start; i < end && i < len(buf); i++ {
			if buf[i] != '\n' {
				buf[i] = ' '
			}
		}
	}
	skipNext := false
	for _, loc := range tokenRE.FindAllStringIndex(text, -1) {
		token := text[loc[0]:loc[1]]
		if skipNext {
			blank(loc[0], loc[1])
			skipNext = false
			continue
		}
		if exclusionFlags[token] {
			blank(loc[0], loc[1])
			skipNext = true
			continue
		}
		if name, _, ok := strings.Cut(token, "="); ok && exclusionFlags[name] {
			blank(loc[0], loc[1])
		}
	}
	return string(buf)
}

// variableHost reports whether the host is an unexpanded shell reference such
// as `$ip`, `${host}` or `$(dig +short x)`. The caller's policy cannot match
// them, so treating one as a literal host only produces a false denial.
func variableHost(host string) bool {
	return strings.ContainsAny(host, "$`")
}

// nonTLDExtensions rejects common source, config, and asset file extensions
// when validating host:port tokens so stack traces (app.js:42) are not treated
// as network hosts.
var nonTLDExtensions = map[string]bool{
	"js": true, "mjs": true, "cjs": true, "ts": true, "tsx": true, "jsx": true,
	"css": true, "scss": true, "less": true, "map": true, "json": true,
	"yaml": true, "yml": true, "toml": true, "xml": true, "html": true, "htm": true,
	"txt": true, "log": true, "csv": true, "sql": true, "bak": true, "tmp": true,
	"env": true, "conf": true, "cfg": true, "ini": true, "php": true, "rb": true,
	"java": true, "class": true, "wasm": true, "min": true, "bundle": true,
}

func validDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && !(c == '-' && i > 0 && i < len(label)-1) {
			return false
		}
	}
	return true
}

func validAlphaTLD(tld string) bool {
	if len(tld) < 2 || len(tld) > 63 || nonTLDExtensions[tld] {
		return false
	}
	for i := 0; i < len(tld); i++ {
		if tld[i] < 'a' || tld[i] > 'z' {
			return false
		}
	}
	return true
}

// validHostPortHost requires a host:port token's host to be an IP literal,
// localhost, or a dotted hostname with a valid TLD, rejecting JS/JSON/YAML
// key:number pairs such as width:1366 or timeout:45000.
func validHostPortHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" {
		return false
	}
	if net.ParseIP(h) != nil || h == "localhost" {
		return true
	}
	if !strings.Contains(h, ".") {
		return false
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !validDNSLabel(label) {
			return false
		}
	}
	return validAlphaTLD(labels[len(labels)-1])
}

// splitHostPortLoose accepts the compact `host:port` spellings tools emit,
// including an unbracketed IPv6 address whose last group is a port.
func splitHostPortLoose(tok string) (string, int, bool) {
	if host, portStr, err := net.SplitHostPort(tok); err == nil {
		if n, err := strconv.Atoi(portStr); err == nil && n > 0 && n <= 65535 && validHostPortHost(host) {
			return host, n, true
		}
	}
	i := strings.LastIndexByte(tok, ':')
	if i <= 0 || strings.Count(tok, ":") < 2 {
		return "", 0, false
	}
	host, portStr := tok[:i], tok[i+1:]
	if len(portStr) == 0 || len(portStr) > 5 {
		return "", 0, false
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() != nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(portStr)
	if err != nil || n <= 0 || n > 65535 {
		return "", 0, false
	}
	return host, n, true
}

// scrubShellNonDestinations blanks quoted HTTP header, user-agent, form, and
// body flag values (-H/--header, -A/--user-agent, -F/--form, -d/--data*,
// --url-query), quoted query-string fragments (?key=...), and plain literal
// quoted banner arguments to echo / printf so request payload data and test
// labels do not cause false scope denials. Command substitutions ($(...) /
// `...`), piped or file-redirected echo/printf commands, and transport flags
// (-x, --proxy, --resolve, --connect-to, --noproxy) are never blanked.
func scrubShellNonDestinations(text string) string {
	buf := []byte(text)
	blank := func(start, end int) {
		for i := start; i < end && i < len(buf); i++ {
			if buf[i] != '\n' {
				buf[i] = ' '
			}
		}
	}

	n := len(text)
	for i := 0; i < n; {
		if isTokenBoundaryBefore(text, i) {
			if qStart, ok := matchHeaderFlagQuote(text, i); ok {
				if qEnd, inner, closed := scanQuoted(text, qStart); closed {
					if !hasCommandSubstitution(inner) && looksLikeHTTPHeader(inner) {
						blank(qStart, qEnd)
					}
					i = qEnd
					continue
				}
			}
			if flagKind, qStart, ok := matchPayloadFlagQuote(text, i); ok {
				if qEnd, inner, closed := scanQuoted(text, qStart); closed {
					if !hasCommandSubstitution(inner) && allowPayloadFlagBlank(flagKind, commandBeforeFlag(string(buf), i), inner) {
						blank(qStart, qEnd)
					}
					i = qEnd
					continue
				}
			}
			if text[i] == '\'' || text[i] == '"' {
				if qEnd, inner, closed := scanQuoted(text, i); closed && !hasCommandSubstitution(inner) {
					if bStart, bEnd, ok := queryFragmentBlankSpan(i, qEnd, inner); ok {
						blank(bStart, bEnd)
						i = qEnd
						continue
					}
				}
			}
		} else if i > 0 && text[i-1] == '=' && (text[i] == '\'' || text[i] == '"') {
			if qEnd, inner, closed := scanQuoted(text, i); closed && !hasCommandSubstitution(inner) {
				if bStart, bEnd, ok := queryFragmentBlankSpan(i, qEnd, inner); ok {
					blank(bStart, bEnd)
					i = qEnd
					continue
				}
			}
		}

		if isCommandBoundaryBefore(text, i) {
			if cmdLen := matchEchoOrPrintf(text, i); cmdLen > 0 {
				next, spans, ok := scanEchoPrintfSpans(text, i+cmdLen)
				if ok {
					for _, sp := range spans {
						blank(sp[0], sp[1])
					}
				}
				i = next
				continue
			}
		}

		i++
	}
	return string(buf)
}

type payloadFlagKind int

const (
	flagLongPayload payloadFlagKind = iota + 1
	flagShortUserAgent
	flagShortForm
	flagShortData
)

var longPayloadFlags = []string{
	"--user-agent",
	"--form-string",
	"--form",
	"--data-urlencode",
	"--data-binary",
	"--data-raw",
	"--data-ascii",
	"--data",
	"--url-query",
}

func matchPayloadFlagQuote(text string, i int) (payloadFlagKind, int, bool) {
	rest := text[i:]
	for _, flag := range longPayloadFlags {
		if !strings.HasPrefix(rest, flag) {
			continue
		}
		j := i + len(flag)
		if j < len(text) && text[j] == '=' {
			j++
			if j < len(text) && (text[j] == '\'' || text[j] == '"') {
				return flagLongPayload, j, true
			}
			return 0, 0, false
		}
		if j >= len(text) || (text[j] != ' ' && text[j] != '\t') {
			continue
		}
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j < len(text) && (text[j] == '\'' || text[j] == '"') {
			return flagLongPayload, j, true
		}
		return 0, 0, false
	}

	var kind payloadFlagKind
	switch {
	case strings.HasPrefix(rest, "-A"):
		kind = flagShortUserAgent
	case strings.HasPrefix(rest, "-F"):
		kind = flagShortForm
	case strings.HasPrefix(rest, "-d"):
		kind = flagShortData
	default:
		return 0, 0, false
	}
	j := i + 2
	if j < len(text) && (text[j] == '\'' || text[j] == '"') {
		return kind, j, true
	}
	if j >= len(text) || (text[j] != ' ' && text[j] != '\t') {
		return 0, 0, false
	}
	for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
		j++
	}
	if j < len(text) && (text[j] == '\'' || text[j] == '"') {
		return kind, j, true
	}
	return 0, 0, false
}

// allowPayloadFlagBlank gates short flags (-A, -F, -d) by command or payload
// shape so flags on non-HTTP tools (e.g. nmap -A "host", subfinder -d "host")
// are never blanked.
func allowPayloadFlagBlank(kind payloadFlagKind, cmd, inner string) bool {
	switch kind {
	case flagLongPayload:
		return true
	case flagShortUserAgent:
		switch cmd {
		case "curl", "opsec-curl", "wget", "httpx", "ffuf", "gobuster", "feroxbuster", "nikto":
			return true
		}
		return looksLikeUserAgent(inner)
	case flagShortForm:
		if cmd == "curl" || cmd == "opsec-curl" {
			return true
		}
		return looksLikeFormField(inner)
	case flagShortData:
		switch cmd {
		case "curl", "opsec-curl", "ffuf", "sqlmap", "wfuzz", "dalfox":
			return true
		}
		return looksLikePayloadData(inner)
	}
	return false
}

func commandBeforeFlag(text string, flagPos int) string {
	start := 0
	var quote byte
	for j := flagPos - 1; j >= 0; j-- {
		c := text[j]
		if quote != 0 {
			if c == quote {
				if quote == '"' {
					bs := 0
					for k := j - 1; k >= 0 && text[k] == '\\'; k-- {
						bs++
					}
					if bs%2 == 1 {
						continue
					}
				}
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '\n', '\r', ';', '&', '|', '(', '{':
			start = j + 1
			j = -1
		}
	}

	p := start
	for p < flagPos {
		for p < flagPos && (text[p] == ' ' || text[p] == '\t') {
			p++
		}
		if p >= flagPos {
			return ""
		}
		tokStart := p
		for p < flagPos && text[p] != ' ' && text[p] != '\t' {
			if text[p] == '\'' || text[p] == '"' {
				if qEnd, _, closed := scanQuoted(text, p); closed && qEnd <= flagPos {
					p = qEnd
					continue
				}
			}
			p++
		}
		tok := text[tokStart:p]
		switch tok {
		case "then", "do", "else", "elif", "if", "while", "until", "!", "sudo", "env", "command", "time", "nohup":
			continue
		}
		if eq := strings.IndexByte(tok, '='); eq > 0 && isShellIdent(tok[:eq]) {
			continue
		}
		if slash := strings.LastIndexByte(tok, '/'); slash >= 0 {
			tok = tok[slash+1:]
		}
		return strings.ToLower(tok)
	}
	return ""
}

func isShellIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

func looksLikeFormField(s string) bool {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 || strings.Contains(s[:eq], "://") {
		return false
	}
	for i := 0; i < eq; i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == '$' || c == ':' || c == '[' || c == ']'
		if !ok {
			return false
		}
	}
	return true
}

func looksLikePayloadData(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) ||
		(strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">")) {
		return true
	}
	return looksLikeFormField(trimmed)
}

func looksLikeUserAgent(s string) bool {
	if strings.Contains(s, "://") {
		return false
	}
	slash := strings.IndexByte(s, '/')
	if slash <= 0 || slash+1 >= len(s) {
		return false
	}
	return s[slash+1] >= '0' && s[slash+1] <= '9'
}

func looksLikeQueryParam(s string) bool {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == '[' || c == ']'
		if !ok {
			return false
		}
	}
	return true
}

// queryFragmentBlankSpan reports the byte range to blank for quoted standalone
// query strings ("?redirect_uri=https://evil.example") or relative path+query
// literals ("/auth?redirect_uri=https://evil.example"). Full URLs and
// protocol-relative references ("//host/...") are never blanked here.
func queryFragmentBlankSpan(qStart, qEnd int, inner string) (int, int, bool) {
	if strings.HasPrefix(inner, "?") && looksLikeQueryParam(inner[1:]) {
		return qStart, qEnd, true
	}
	if strings.HasPrefix(inner, "/") && !strings.HasPrefix(inner, "//") {
		if qIdx := strings.IndexByte(inner, '?'); qIdx > 0 && looksLikeQueryParam(inner[qIdx+1:]) {
			return qStart + 1 + qIdx, qEnd - 1, true
		}
	}
	return 0, 0, false
}

func scrubQuotedQueryFragments(text string) string {
	buf := []byte(text)
	for i := 0; i < len(text); {
		if text[i] == '\'' || text[i] == '"' {
			if qEnd, inner, closed := scanQuoted(text, i); closed {
				if !hasCommandSubstitution(inner) {
					if bStart, bEnd, ok := queryFragmentBlankSpan(i, qEnd, inner); ok {
						for j := bStart; j < bEnd && j < len(buf); j++ {
							if buf[j] != '\n' {
								buf[j] = ' '
							}
						}
						i = qEnd
						continue
					}
				}
			}
		}
		i++
	}
	return string(buf)
}

func isTokenBoundaryBefore(text string, i int) bool {
	if i == 0 {
		return true
	}
	switch text[i-1] {
	case ' ', '\t', '\n', '\r', ';', '&', '|', '(', '{':
		return true
	}
	return false
}

func isCommandBoundaryBefore(text string, i int) bool {
	j := i - 1
	for j >= 0 && (text[j] == ' ' || text[j] == '\t') {
		j--
	}
	if j < 0 {
		return true
	}
	switch text[j] {
	case '\n', '\r', ';', '&', '|', '(', '{':
		return true
	}
	wordEnd := j + 1
	for j >= 0 && ((text[j] >= 'a' && text[j] <= 'z') || (text[j] >= 'A' && text[j] <= 'Z')) {
		j--
	}
	wordStart := j + 1
	switch text[wordStart:wordEnd] {
	case "then", "do", "else", "elif":
		return isTokenBoundaryBefore(text, wordStart)
	}
	return false
}

func matchHeaderFlagQuote(text string, i int) (int, bool) {
	var j int
	switch {
	case strings.HasPrefix(text[i:], "-H"):
		j = i + 2
		if j < len(text) && (text[j] == '\'' || text[j] == '"') {
			return j, true
		}
		if j >= len(text) || (text[j] != ' ' && text[j] != '\t') {
			return 0, false
		}
	case strings.HasPrefix(text[i:], "--header"):
		j = i + len("--header")
		if j < len(text) && text[j] == '=' {
			j++
			if j < len(text) && (text[j] == '\'' || text[j] == '"') {
				return j, true
			}
			return 0, false
		}
		if j >= len(text) || (text[j] != ' ' && text[j] != '\t') {
			return 0, false
		}
	default:
		return 0, false
	}
	for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
		j++
	}
	if j < len(text) && (text[j] == '\'' || text[j] == '"') {
		return j, true
	}
	return 0, false
}

func scanQuoted(text string, i int) (int, string, bool) {
	if i >= len(text) {
		return 0, "", false
	}
	switch text[i] {
	case '\'':
		for j := i + 1; j < len(text); j++ {
			if text[j] == '\'' {
				return j + 1, text[i+1 : j], true
			}
		}
	case '"':
		for j := i + 1; j < len(text); j++ {
			if text[j] == '\\' && j+1 < len(text) {
				j++
				continue
			}
			if text[j] == '"' {
				return j + 1, text[i+1 : j], true
			}
		}
	}
	return 0, "", false
}

func hasCommandSubstitution(s string) bool {
	return strings.Contains(s, "$(") || strings.ContainsRune(s, '`')
}

// looksLikeHTTPHeader checks for `Header-Name: ...` while rejecting URL schemes
// such as `ldap://host` (so tools like `ldapsearch -H 'ldap://...'` stay scanned).
func looksLikeHTTPHeader(inner string) bool {
	colon := strings.IndexByte(inner, ':')
	if colon <= 0 || strings.HasPrefix(inner[colon:], "://") {
		return false
	}
	for i := 0; i < colon; i++ {
		c := inner[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func matchEchoOrPrintf(text string, i int) int {
	if strings.HasPrefix(text[i:], "echo") && i+4 < len(text) && (text[i+4] == ' ' || text[i+4] == '\t') {
		return 4
	}
	if strings.HasPrefix(text[i:], "printf") && i+6 < len(text) && (text[i+6] == ' ' || text[i+6] == '\t') {
		return 6
	}
	return 0
}

func isShellMetaOrSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', ';', '&', '|', '(', ')', '{', '}':
		return true
	}
	return false
}

func scanEchoPrintfSpans(text string, start int) (int, [][2]int, bool) {
	p := start
	n := len(text)
	var spans [][2]int
	valid := true
	for p < n {
		for p < n && (text[p] == ' ' || text[p] == '\t') {
			p++
		}
		if p >= n {
			return p, spans, valid
		}
		switch text[p] {
		case '\n', '\r', ';', ')', '}':
			return p, spans, valid
		case '&':
			return p, spans, valid
		case '|':
			if p+1 < n && text[p+1] == '|' {
				return p, spans, valid
			}
			// Single pipe feeds stdout to another command; do not blank.
			return p, nil, false
		case '(', '`':
			return p, nil, false
		case '<':
			valid = false
			p++
		case '>':
			if strings.HasPrefix(text[p:], ">&2") && (p+3 >= n || isShellMetaOrSpace(text[p+3])) {
				p += 3
				continue
			}
			valid = false
			p++
		case '\'', '"':
			qEnd, inner, closed := scanQuoted(text, p)
			if !closed {
				return n, nil, false
			}
			if hasCommandSubstitution(inner) {
				valid = false
			} else {
				spans = append(spans, [2]int{p, qEnd})
			}
			p = qEnd
		default:
			if text[p] == '$' && p+1 < n && text[p+1] == '(' {
				return p, nil, false
			}
			tokStart := p
			for p < n && !isShellMetaOrSpace(text[p]) && text[p] != '\'' && text[p] != '"' && text[p] != '>' && text[p] != '<' && text[p] != '`' {
				if text[p] == '$' && p+1 < n && text[p+1] == '(' {
					return p, nil, false
				}
				p++
			}
			if p == tokStart {
				p++
				valid = false
				continue
			}
			if p < n && text[p] == '>' {
				fd := text[tokStart:p]
				if (fd == "1" || fd == "2") && (strings.HasPrefix(text[p:], ">&2") || strings.HasPrefix(text[p:], ">&1")) &&
					(p+3 >= n || isShellMetaOrSpace(text[p+3])) {
					p += 3
					continue
				}
				valid = false
				p++
			}
		}
	}
	return p, spans, valid
}

func addTarget(out *[]Target, seen map[string]int, t Target) {
	if t.Host == "" || variableHost(t.Host) {
		return
	}
	if strings.EqualFold(t.Host, "localhost") {
		t.Host = "127.0.0.1"
	}
	hostPort := t.Host + ":" + strconv.Itoa(t.Port)
	if i, ok := seen[hostPort]; ok {
		if (*out)[i].Path == "" && t.Path != "" {
			(*out)[i].Path = t.Path
		}
		return
	}
	if t.Port != 0 {
		if i, ok := seen[t.Host+":0"]; ok {
			(*out)[i].Port = t.Port
			(*out)[i].Path = t.Path
			seen[hostPort] = i
			return
		}
	} else {
		for key, i := range seen {
			if strings.HasPrefix(key, t.Host+":") {
				if (*out)[i].Path == "" && t.Path != "" {
					(*out)[i].Path = t.Path
				}
				return
			}
		}
	}
	seen[hostPort] = len(*out)
	*out = append(*out, t)
}

// ExtractURLTargets extracts only explicit URL targets (scheme://host...),
// avoiding bare code identifiers, key:number options, and version strings.
// Isolated browser eval tools use this while egress.Gateway enforces the wire.
func ExtractURLTargets(input json.RawMessage) []Target {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return nil
	}
	var sb strings.Builder
	collectStrings(v, &sb)
	text := scrubQuotedQueryFragments(sb.String())
	var out []Target
	seen := map[string]int{}
	for _, loc := range urlRE.FindAllStringIndex(text, -1) {
		raw := text[loc[0]:loc[1]]
		u, err := url.Parse(strings.TrimRight(raw, ".,;)"))
		if err == nil && u.Hostname() != "" && !variableHost(u.Hostname()) {
			addTarget(&out, seen, Target{Host: u.Hostname(), Port: portOf(u), Path: u.EscapedPath()})
		}
	}
	return out
}

func isWhitespaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// singleCharLabelHostAllowed filters out bare two-label code property accesses
// such as JS e.id while retaining multi-label hosts (a.example.com) at
// whitespace boundaries. Explicit URLs and host:port pairs are handled earlier.
func singleCharLabelHostAllowed(s string, start, end int, host string) bool {
	if strings.Count(host, ".") < 2 {
		return false
	}
	if start > 0 && !isWhitespaceByte(s[start-1]) {
		return false
	}
	if end < len(s) && !isWhitespaceByte(s[end]) {
		return false
	}
	return true
}

// ExtractTargets pulls destinations out of a tool call. It is deliberately
// best-effort: a call with no recognisable host (ls, cat) yields nothing and is
// never blocked. Fields are read from JSON plus any embedded shell command.
// Values of exclusion flags, HTTP header/payload flags, echo/printf banners and
// URL text are not scanned again for literals.
func ExtractTargets(input json.RawMessage) []Target {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return nil
	}
	var sb strings.Builder
	collectStrings(v, &sb)
	text := scrubExclusions(scrubShellNonDestinations(sb.String()))
	buf := []byte(text)
	var out []Target
	seen := map[string]int{}
	add := func(t Target) { addTarget(&out, seen, t) }
	blank := func(start, end int) {
		for i := start; i < end && i < len(buf); i++ {
			buf[i] = ' '
		}
	}
	for _, loc := range urlRE.FindAllStringIndex(text, -1) {
		raw := text[loc[0]:loc[1]]
		u, err := url.Parse(strings.TrimRight(raw, ".,;)"))
		if err == nil && u.Hostname() != "" && !variableHost(u.Hostname()) {
			add(Target{Host: u.Hostname(), Port: portOf(u), Path: u.EscapedPath()})
		}
		blank(loc[0], loc[1])
	}
	for _, m := range bracketRE.FindAllStringSubmatchIndex(text, -1) {
		host := text[m[2]:m[3]]
		if net.ParseIP(host) == nil {
			continue
		}
		port := 0
		if m[4] >= 0 {
			n, _ := strconv.Atoi(text[m[4]:m[5]])
			if n > 0 && n <= 65535 {
				port = n
			}
		}
		add(Target{Host: host, Port: port})
		blank(m[0], m[1])
	}
	s := string(buf)
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || strings.ContainsRune(`"'<>(){}|&;,=`, r)
	}) {
		tok = strings.Trim(tok, ".,;")
		if tok == "" {
			continue
		}
		if host, port, ok := splitHostPortLoose(tok); ok {
			add(Target{Host: host, Port: port})
			continue
		}
		if net.ParseIP(tok) != nil {
			add(Target{Host: tok})
		}
	}
	for _, loc := range ipv4RE.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[0], loc[1]
		// Skip version strings like Chrome/131.0.0.0 while preserving //10.0.0.1.
		if start > 0 && s[start-1] == '/' && (start < 2 || s[start-2] != '/') {
			continue
		}
		if (start > 0 && s[start-1] == '.') || (end < len(s) && s[end] == '.' && end+1 < len(s) && s[end+1] >= '0' && s[end+1] <= '9') {
			continue
		}
		raw := s[start:end]
		host, port := raw, 0
		if i := strings.IndexByte(raw, ':'); i >= 0 {
			if n, err := strconv.Atoi(raw[i+1:]); err == nil && n > 0 && n <= 65535 {
				port = n
			}
			host = raw[:i]
		}
		if ip := net.ParseIP(host); ip == nil || ip.To4() == nil {
			continue
		}
		add(Target{Host: host, Port: port})
	}
	for _, loc := range hostPortRE.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[0], loc[1]
		host := s[loc[2]:loc[3]]
		hasPort := loc[4] >= 0 && loc[5] > loc[4]
		if !hasPort && !knownTLD(host) {
			continue
		}
		if hasPort && !validHostPortHost(host) {
			continue
		}
		if !hasPort && strings.IndexByte(host, '.') == 1 && !singleCharLabelHostAllowed(s, start, end, host) {
			continue
		}
		dup := false
		for key := range seen {
			if strings.HasPrefix(key, host+":") {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if host == "localhost" {
			host = "127.0.0.1"
		}
		p := 0
		if hasPort {
			n, _ := strconv.Atoi(s[loc[4]:loc[5]])
			if n > 0 && n <= 65535 {
				p = n
			}
		}
		add(Target{Host: host, Port: p})
	}
	return out
}

// knownTLD keeps file names ending in a dot-suffix (notes.txt, enum.sh) out of
// the target list; a bare host carrying an explicit port always counts.
var knownTLDs = map[string]bool{
	// Generic and tech TLDs.
	"com": true, "net": true, "org": true, "gov": true, "edu": true, "mil": true,
	"io": true, "dev": true, "app": true, "cloud": true, "co": true, "me": true,
	"xyz": true, "info": true, "biz": true, "ai": true, "tech": true, "site": true,
	"online": true, "tv": true, "gg": true,
	// Country-code TLDs (excluding common script/source extensions such as sh, pl, cc, py, js, go, rs, md).
	"uk": true, "de": true, "fr": true, "jp": true, "cn": true, "au": true,
	"ca": true, "nl": true, "in": true, "sg": true, "eu": true, "br": true,
	"ru": true, "kr": true, "id": true, "tw": true, "se": true, "ch": true,
	"it": true, "es": true, "cz": true,
	// Private and lab suffixes.
	"test": true, "example": true, "local": true, "internal": true, "corp": true, "lan": true,
}

func knownTLD(host string) bool {
	host = strings.ToLower(host)
	i := strings.LastIndex(host, ".")
	return i > 0 && knownTLDs[host[i+1:]]
}

func collectStrings(v any, sb *strings.Builder) {
	switch t := v.(type) {
	case string:
		sb.WriteString(t)
		sb.WriteByte('\n')
	case []any:
		for _, e := range t {
			collectStrings(e, sb)
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			collectStrings(t[k], sb)
		}
	}
}
