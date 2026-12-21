// SPDX-License-Identifier: AGPL-3.0-or-later

// Package search implements a multi-provider web search engine with structured
// query parsing, provider-specific translation, lenient post-filtering, DDG
// bot-wall detection, keyless public meta-search, per-engine 429 cooldowns, and
// short-TTL caching.
package search

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Recency restricts results to a recent time window.
type Recency string

const (
	RecencyNone  Recency = ""
	RecencyDay   Recency = "day"
	RecencyWeek  Recency = "week"
	RecencyMonth Recency = "month"
	RecencyYear  Recency = "year"
)

// ParseRecency validates and normalizes a recency value.
func ParseRecency(s string) (Recency, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return RecencyNone, nil
	case "day":
		return RecencyDay, nil
	case "week":
		return RecencyWeek, nil
	case "month":
		return RecencyMonth, nil
	case "year":
		return RecencyYear, nil
	default:
		return RecencyNone, fmt.Errorf("invalid recency %q (expected day, week, month, or year)", s)
	}
}

// Duration returns the time window represented by r, or 0 if unset.
func (r Recency) Duration() time.Duration {
	switch r {
	case RecencyDay:
		return 24 * time.Hour
	case RecencyWeek:
		return 7 * 24 * time.Hour
	case RecencyMonth:
		return 30 * 24 * time.Hour
	case RecencyYear:
		return 365 * 24 * time.Hour
	default:
		return 0
	}
}

// Result is a single normalized search hit across providers.
type Result struct {
	Title       string     `json:"title"`
	URL         string     `json:"url"`
	Snippet     string     `json:"snippet,omitempty"`
	Published   string     `json:"published,omitempty"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	Engine      string     `json:"engine,omitempty"`
	Sources     []string   `json:"sources,omitempty"`
	Position    int        `json:"position"`
}

// Response is the full outcome of a search or probe call.
type Response struct {
	Query        string   `json:"query"`
	Backend      string   `json:"backend"`
	UsedProvider string   `json:"used_provider"`
	FallbackFrom string   `json:"fallback_from,omitempty"`
	EnginesUsed  []string `json:"engines_used,omitempty"`
	Results      []Result `json:"results"`
	Notes        []string `json:"notes,omitempty"`
	Cached       bool     `json:"cached,omitempty"`
}

// Clone returns a deep copy safe for concurrent readers.
func (r Response) Clone() Response {
	out := r
	if len(r.EnginesUsed) > 0 {
		out.EnginesUsed = append([]string(nil), r.EnginesUsed...)
	}
	if len(r.Notes) > 0 {
		out.Notes = append([]string(nil), r.Notes...)
	}
	if len(r.Results) > 0 {
		out.Results = make([]Result, len(r.Results))
		for i, res := range r.Results {
			cp := res
			if res.PublishedAt != nil {
				t := *res.PublishedAt
				cp.PublishedAt = &t
			}
			if len(res.Sources) > 0 {
				cp.Sources = append([]string(nil), res.Sources...)
			}
			out.Results[i] = cp
		}
	}
	return out
}

type queryTokenKind int

const (
	tokTerm queryTokenKind = iota
	tokPhrase
	tokOr
)

type queryToken struct {
	kind queryTokenKind
	text string
}

// StructuredQuery is the parsed representation of a user search query and its
// explicit recency window.
type StructuredQuery struct {
	Raw             string
	Terms           []string
	Phrases         []string
	ExcludedTerms   []string
	ExcludedPhrases []string
	OrGroups        [][]string
	Sites           []string
	ExcludedSites   []string
	InURL           []string
	ExcludedInURL   []string
	InTitle         []string
	ExcludedInTitle []string
	FileTypes       []string
	After           *time.Time
	Before          *time.Time
	Recency         Recency

	posTokens []queryToken
}

// ParseQuery parses raw query syntax (site:, -site:, inurl:, -inurl:, intitle:,
// -intitle:, filetype:, after:YYYY-MM-DD, before:YYYY-MM-DD, "phrases", OR,
// -negation) together with an optional explicit recency filter.
func ParseQuery(raw string, recency Recency) StructuredQuery {
	q := StructuredQuery{
		Raw:     strings.TrimSpace(raw),
		Recency: recency,
	}
	rawTokens := tokenizeQuery(q.Raw)

	for _, rawTok := range rawTokens {
		if rawTok == "" || rawTok == "-" {
			continue
		}
		if rawTok == "OR" {
			// Only keep OR when it sits after a positive term/phrase.
			if len(q.posTokens) > 0 && q.posTokens[len(q.posTokens)-1].kind != tokOr {
				q.posTokens = append(q.posTokens, queryToken{kind: tokOr, text: "OR"})
			}
			continue
		}

		neg := false
		tok := rawTok
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			neg = true
			tok = tok[1:]
		}

		// Quoted phrase: "..." or -"..."
		if len(tok) >= 2 && tok[0] == '"' && tok[len(tok)-1] == '"' {
			phrase := strings.TrimSpace(tok[1 : len(tok)-1])
			if phrase == "" {
				continue
			}
			if neg {
				q.ExcludedPhrases = appendUnique(q.ExcludedPhrases, phrase)
			} else {
				q.Phrases = appendUnique(q.Phrases, phrase)
				q.posTokens = append(q.posTokens, queryToken{kind: tokPhrase, text: phrase})
			}
			continue
		}

		// Check operator:value (supports quoted operator values like intitle:"foo bar").
		if colon := strings.IndexByte(tok, ':'); colon > 0 && colon < len(tok)-1 {
			op := strings.ToLower(tok[:colon])
			val := unquoteValue(tok[colon+1:])
			if val != "" {
				handled := applyOperator(&q, op, val, neg)
				if handled {
					continue
				}
			}
		}

		if neg {
			q.ExcludedTerms = appendUnique(q.ExcludedTerms, tok)
		} else {
			q.Terms = appendUnique(q.Terms, tok)
			q.posTokens = append(q.posTokens, queryToken{kind: tokTerm, text: tok})
		}
	}

	// Trim trailing dangling OR.
	for len(q.posTokens) > 0 && q.posTokens[len(q.posTokens)-1].kind == tokOr {
		q.posTokens = q.posTokens[:len(q.posTokens)-1]
	}

	// Extract OR groups from positive token stream.
	q.OrGroups = extractOrGroups(q.posTokens)
	return q
}

func tokenizeQuery(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			inQuote = !inQuote
			cur.WriteByte(ch)
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r') {
			flush()
			continue
		}
		cur.WriteByte(ch)
	}
	if inQuote {
		// Close an unclosed quote gracefully so phrase extraction still works.
		cur.WriteByte('"')
	}
	flush()
	return out
}

func unquoteValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

func applyOperator(q *StructuredQuery, op, val string, neg bool) bool {
	switch op {
	case "site":
		norm := normalizeSite(val)
		if norm == "" {
			return false
		}
		if neg {
			q.ExcludedSites = appendUnique(q.ExcludedSites, norm)
		} else {
			q.Sites = appendUnique(q.Sites, norm)
		}
		return true
	case "inurl":
		norm := strings.ToLower(strings.TrimSpace(val))
		if norm == "" {
			return false
		}
		if neg {
			q.ExcludedInURL = appendUnique(q.ExcludedInURL, norm)
		} else {
			q.InURL = appendUnique(q.InURL, norm)
		}
		return true
	case "intitle":
		norm := strings.TrimSpace(val)
		if norm == "" {
			return false
		}
		if neg {
			q.ExcludedInTitle = appendUnique(q.ExcludedInTitle, norm)
		} else {
			q.InTitle = appendUnique(q.InTitle, norm)
		}
		return true
	case "filetype", "ext":
		if neg {
			return false
		}
		norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(val), "."))
		if norm == "" {
			return false
		}
		q.FileTypes = appendUnique(q.FileTypes, norm)
		return true
	case "after":
		if neg {
			return false
		}
		t, ok := parseBoundDate(val, false)
		if !ok {
			return false
		}
		q.After = &t
		return true
	case "before":
		if neg {
			return false
		}
		t, ok := parseBoundDate(val, true)
		if !ok {
			return false
		}
		q.Before = &t
		return true
	default:
		return false
	}
}

func parseBoundDate(val string, endOfDay bool) (time.Time, bool) {
	val = strings.TrimSpace(val)
	if t, err := time.Parse("2006-01-02", val); err == nil {
		if endOfDay {
			return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, time.UTC), true
		}
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), true
	}
	return time.Time{}, false
}

func normalizeSite(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			s = u.Hostname() + u.Path
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "www.")
	s = strings.TrimRight(s, "/")
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimRight(s, "/")
}

func extractOrGroups(tokens []queryToken) [][]string {
	var groups [][]string
	i := 0
	for i < len(tokens) {
		if i+2 < len(tokens) && tokens[i+1].kind == tokOr {
			var grp []string
			grp = append(grp, tokens[i].text)
			i++
			for i+1 < len(tokens) && tokens[i].kind == tokOr {
				grp = append(grp, tokens[i+1].text)
				i += 2
			}
			groups = append(groups, grp)
			continue
		}
		i++
	}
	return groups
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if strings.EqualFold(existing, v) {
			return list
		}
	}
	return append(list, v)
}

// HasConstraints reports whether q carries any post-filterable constraints.
func (q StructuredQuery) HasConstraints() bool {
	return len(q.Sites) > 0 || len(q.ExcludedSites) > 0 ||
		len(q.InURL) > 0 || len(q.ExcludedInURL) > 0 ||
		len(q.InTitle) > 0 || len(q.ExcludedInTitle) > 0 ||
		len(q.FileTypes) > 0 || q.After != nil || q.Before != nil || q.Recency != RecencyNone
}

// NormalizedKey builds a canonical cache-key string for the structured query.
func (q StructuredQuery) NormalizedKey() string {
	var parts []string
	parts = append(parts, q.renderInline(true, true))
	if q.Recency != RecencyNone {
		parts = append(parts, "recency:"+string(q.Recency))
	}
	return strings.Join(parts, " | ")
}

func formatOpValue(v string) string {
	if strings.ContainsAny(v, " \t") {
		return `"` + v + `"`
	}
	return v
}

// renderPositiveText joins positive terms, quoted phrases, and OR tokens.
func (q StructuredQuery) renderPositiveText() string {
	var parts []string
	for _, tok := range q.posTokens {
		switch tok.kind {
		case tokOr:
			parts = append(parts, "OR")
		case tokPhrase:
			parts = append(parts, `"`+tok.text+`"`)
		default:
			parts = append(parts, tok.text)
		}
	}
	return strings.Join(parts, " ")
}

func (q StructuredQuery) renderInline(includeDates, includeSites bool) string {
	var parts []string
	if pos := q.renderPositiveText(); pos != "" {
		parts = append(parts, pos)
	}
	for _, t := range q.ExcludedTerms {
		parts = append(parts, "-"+t)
	}
	for _, p := range q.ExcludedPhrases {
		parts = append(parts, `-"`+p+`"`)
	}
	if includeSites {
		if len(q.Sites) == 1 {
			parts = append(parts, "site:"+q.Sites[0])
		} else if len(q.Sites) > 1 {
			siteClauses := make([]string, len(q.Sites))
			for i, s := range q.Sites {
				siteClauses[i] = "site:" + s
			}
			parts = append(parts, strings.Join(siteClauses, " OR "))
		}
		for _, s := range q.ExcludedSites {
			parts = append(parts, "-site:"+s)
		}
	}
	for _, u := range q.InURL {
		parts = append(parts, "inurl:"+formatOpValue(u))
	}
	for _, u := range q.ExcludedInURL {
		parts = append(parts, "-inurl:"+formatOpValue(u))
	}
	for _, t := range q.InTitle {
		parts = append(parts, "intitle:"+formatOpValue(t))
	}
	for _, t := range q.ExcludedInTitle {
		parts = append(parts, "-intitle:"+formatOpValue(t))
	}
	for _, ft := range q.FileTypes {
		parts = append(parts, "filetype:"+ft)
	}
	if includeDates {
		if q.After != nil {
			parts = append(parts, "after:"+q.After.Format("2006-01-02"))
		}
		if q.Before != nil {
			parts = append(parts, "before:"+q.Before.Format("2006-01-02"))
		}
	}
	if len(parts) == 0 {
		return q.Raw
	}
	return strings.Join(parts, " ")
}

// RenderDDG renders query and `df` parameter for DuckDuckGo HTML.
func (q StructuredQuery) RenderDDG(now time.Time) (query string, df string) {
	query = q.renderInline(false, true)
	switch q.Recency {
	case RecencyDay:
		df = "d"
	case RecencyWeek:
		df = "w"
	case RecencyMonth:
		df = "m"
	case RecencyYear:
		df = "y"
	default:
		if q.After != nil && q.Before != nil {
			df = q.After.Format("2006-01-02") + ".." + q.Before.Format("2006-01-02")
		} else if q.After != nil {
			df = q.After.Format("2006-01-02") + ".." + now.UTC().Format("2006-01-02")
		} else if q.Before != nil {
			df = "1970-01-01.." + q.Before.Format("2006-01-02")
		}
	}
	return query, df
}

// RenderStartpage renders query and `with_date` parameter for Startpage HTML.
func (q StructuredQuery) RenderStartpage() (query string, withDate string) {
	query = q.renderInline(true, true)
	switch q.Recency {
	case RecencyDay:
		withDate = "d"
	case RecencyWeek:
		withDate = "w"
	case RecencyMonth:
		withDate = "m"
	case RecencyYear:
		withDate = "y"
	}
	return query, withDate
}

// RenderMojeek renders query for Mojeek HTML.
func (q StructuredQuery) RenderMojeek() string {
	return q.renderInline(false, true)
}

// RenderBrave renders query and `freshness` parameter for Brave Search API.
func (q StructuredQuery) RenderBrave(now time.Time) (query string, freshness string) {
	query = q.renderInline(false, true)
	switch q.Recency {
	case RecencyDay:
		freshness = "pd"
	case RecencyWeek:
		freshness = "pw"
	case RecencyMonth:
		freshness = "pm"
	case RecencyYear:
		freshness = "py"
	default:
		if q.After != nil && q.Before != nil {
			freshness = q.After.Format("2006-01-02") + "to" + q.Before.Format("2006-01-02")
		} else if q.After != nil {
			freshness = q.After.Format("2006-01-02") + "to" + now.UTC().Format("2006-01-02")
		} else if q.Before != nil {
			freshness = "1970-01-01to" + q.Before.Format("2006-01-02")
		}
	}
	return query, freshness
}

// RenderTavily renders query, time_range, optional date bounds, and domain filters.
func (q StructuredQuery) RenderTavily() (query, timeRange, startDate, endDate string, includeDomains, excludeDomains []string) {
	// Only hoist plain domain rules (no path suffix) into Tavily's domain lists;
	// path-scoped site: rules stay inline in the query and are enforced by post-filter.
	hasPathSite := false
	for _, s := range q.Sites {
		if strings.Contains(s, "/") {
			hasPathSite = true
		} else {
			includeDomains = append(includeDomains, s)
		}
	}
	for _, s := range q.ExcludedSites {
		if !strings.Contains(s, "/") {
			excludeDomains = append(excludeDomains, s)
		}
	}
	query = q.renderInline(false, hasPathSite)
	if query == "" {
		query = q.Raw
	}
	if q.Recency != RecencyNone {
		timeRange = string(q.Recency)
	}
	if q.After != nil {
		startDate = q.After.Format("2006-01-02")
	}
	if q.Before != nil {
		endDate = q.Before.Format("2006-01-02")
	}
	return query, timeRange, startDate, endDate, includeDomains, excludeDomains
}

// RenderHN renders plain-text query and `numericFilters` for HN Algolia API.
func (q StructuredQuery) RenderHN(now time.Time) (query string, numericFilters string) {
	var parts []string
	if pos := q.renderPositiveText(); pos != "" {
		parts = append(parts, pos)
	}
	// Include intitle / inurl / site terms as text hints so Algolia surfaces relevant stories.
	for _, t := range q.InTitle {
		parts = append(parts, t)
	}
	for _, u := range q.InURL {
		parts = append(parts, u)
	}
	if len(parts) == 0 {
		for _, s := range q.Sites {
			parts = append(parts, s)
		}
	}
	query = strings.TrimSpace(strings.Join(parts, " "))
	if query == "" {
		query = q.Raw
	}

	var filters []string
	var lowerBound int64
	if q.Recency != RecencyNone {
		lowerBound = now.UTC().Add(-q.Recency.Duration()).Unix()
	}
	if q.After != nil {
		afterUnix := q.After.UTC().Unix()
		if afterUnix > lowerBound {
			lowerBound = afterUnix
		}
	}
	if lowerBound > 0 {
		filters = append(filters, fmt.Sprintf("created_at_i>=%d", lowerBound))
	}
	if q.Before != nil {
		filters = append(filters, fmt.Sprintf("created_at_i<=%d", q.Before.UTC().Unix()))
	}
	return query, strings.Join(filters, ",")
}

// RenderDeepSeek renders a concise search instruction for DeepSeek server-side search.
func (q StructuredQuery) RenderDeepSeek() string {
	base := q.renderInline(true, true)
	if q.Recency != RecencyNone && q.After == nil && q.Before == nil {
		base += " (past " + string(q.Recency) + ")"
	}
	return base
}

// ApplyConstraints applies StructuredQuery constraints to results.
//
// Scope constraints (site:, -site:, inurl:, -inurl:) are ALWAYS strictly enforced.
// Non-scope constraints (intitle:, -intitle:, filetype:, date bounds) are applied
// strictly first; if they drop all scope-matching results to 0, non-scope
// dimensions are relaxed while preserving strict site:/inurl: scope and returning
// clear diagnostic notes explaining what was relaxed.
func ApplyConstraints(results []Result, q StructuredQuery, now time.Time) ([]Result, []string) {
	if len(results) == 0 || !q.HasConstraints() {
		return reindexResults(results), nil
	}

	// Step 1: strict scope filter (NEVER relaxed).
	var scoped []Result
	for _, r := range results {
		if matchesScope(r, q) {
			scoped = append(scoped, r)
		}
	}
	if len(scoped) == 0 {
		return nil, nil
	}

	hasTitle := len(q.InTitle) > 0 || len(q.ExcludedInTitle) > 0
	hasFileType := len(q.FileTypes) > 0
	hasDate := q.After != nil || q.Before != nil || q.Recency != RecencyNone
	if !hasTitle && !hasFileType && !hasDate {
		return reindexResults(scoped), nil
	}

	filterNonScope := func(useTitle, useFileType, useDate bool) []Result {
		var out []Result
		for _, r := range scoped {
			if useTitle && !matchesTitle(r, q) {
				continue
			}
			if useFileType && !matchesFileType(r, q) {
				continue
			}
			if useDate && !matchesDate(r, q, now) {
				continue
			}
			out = append(out, r)
		}
		return out
	}

	// Strict pass with all active non-scope dimensions.
	if strict := filterNonScope(hasTitle, hasFileType, hasDate); len(strict) > 0 {
		return reindexResults(strict), nil
	}

	// Lenient relaxation: relax dimensions progressively while preserving strict
	// site:/inurl: scope. Order: date -> intitle -> filetype.
	useTitle, useFileType, useDate := hasTitle, hasFileType, hasDate
	var relaxed []string

	if useDate {
		useDate = false
		relaxed = append(relaxed, "date")
		if cand := filterNonScope(useTitle, useFileType, useDate); len(cand) > 0 {
			return reindexResults(cand), []string{formatRelaxNote(relaxed)}
		}
	}
	if useTitle {
		useTitle = false
		relaxed = append(relaxed, "intitle")
		if cand := filterNonScope(useTitle, useFileType, useDate); len(cand) > 0 {
			return reindexResults(cand), []string{formatRelaxNote(relaxed)}
		}
	}
	if useFileType {
		useFileType = false
		relaxed = append(relaxed, "filetype")
		if cand := filterNonScope(useTitle, useFileType, useDate); len(cand) > 0 {
			return reindexResults(cand), []string{formatRelaxNote(relaxed)}
		}
	}

	return reindexResults(scoped), []string{formatRelaxNote(relaxed)}
}

func formatRelaxNote(dims []string) string {
	return "relaxed " + strings.Join(dims, ", ") + " filter (0 strict matches; preserved site/inurl scope)"
}

func reindexResults(in []Result) []Result {
	if len(in) == 0 {
		return nil
	}
	out := make([]Result, len(in))
	for i, r := range in {
		r.Position = i + 1
		out[i] = r
	}
	return out
}

func matchesScope(r Result, q StructuredQuery) bool {
	u, err := url.Parse(strings.TrimSpace(r.URL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	urlPath := strings.ToLower(u.Path)
	fullURL := strings.ToLower(r.URL)

	if len(q.Sites) > 0 {
		matched := false
		for _, site := range q.Sites {
			if hostPathMatchesSite(host, urlPath, site) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, site := range q.ExcludedSites {
		if hostPathMatchesSite(host, urlPath, site) {
			return false
		}
	}
	for _, needle := range q.InURL {
		if !strings.Contains(fullURL, needle) {
			return false
		}
	}
	for _, needle := range q.ExcludedInURL {
		if strings.Contains(fullURL, needle) {
			return false
		}
	}
	return true
}

func hostPathMatchesSite(host, urlPath, site string) bool {
	siteHost := site
	sitePath := ""
	if slash := strings.IndexByte(site, '/'); slash >= 0 {
		siteHost = site[:slash]
		sitePath = strings.ToLower(strings.TrimRight(site[slash:], "/"))
	}
	if host != siteHost && !strings.HasSuffix(host, "."+siteHost) {
		return false
	}
	if sitePath == "" {
		return true
	}
	normPath := strings.TrimRight(urlPath, "/")
	return normPath == sitePath || strings.HasPrefix(normPath, sitePath+"/")
}

func matchesTitle(r Result, q StructuredQuery) bool {
	title := strings.ToLower(r.Title)
	for _, want := range q.InTitle {
		if !strings.Contains(title, strings.ToLower(want)) {
			return false
		}
	}
	for _, deny := range q.ExcludedInTitle {
		if strings.Contains(title, strings.ToLower(deny)) {
			return false
		}
	}
	return true
}

func matchesFileType(r Result, q StructuredQuery) bool {
	u, err := url.Parse(strings.TrimSpace(r.URL))
	if err != nil {
		return false
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(u.Path), "."))
	rawLower := strings.ToLower(r.URL)
	for _, want := range q.FileTypes {
		if extMatches(ext, want) {
			return true
		}
		// Fallback for URLs carrying extension in query or segment like /pdf/1234.pdf
		if strings.Contains(rawLower, "."+want) {
			return true
		}
	}
	return false
}

func extMatches(got, want string) bool {
	if got == "" {
		return false
	}
	if got == want {
		return true
	}
	if (got == "htm" || got == "html") && (want == "htm" || want == "html") {
		return true
	}
	if (got == "jpg" || got == "jpeg") && (want == "jpg" || want == "jpeg") {
		return true
	}
	return false
}

func matchesDate(r Result, q StructuredQuery, now time.Time) bool {
	var pub time.Time
	hasPub := false
	if r.PublishedAt != nil && !r.PublishedAt.IsZero() {
		pub = r.PublishedAt.UTC()
		hasPub = true
	} else if r.Published != "" {
		if parsed, ok := ParseDate(r.Published, now); ok {
			pub = parsed.UTC()
			hasPub = true
		}
	}

	explicitBounds := q.After != nil || q.Before != nil
	if !hasPub {
		// Explicit after:/before: filters drop undated items in strict pass (and
		// relax cleanly if 0 items remain). Recency-only keeps undated results
		// because search engines already apply native recency parameters.
		return !explicitBounds
	}

	if q.After != nil && pub.Before(q.After.UTC()) {
		return false
	}
	if q.Before != nil && pub.After(q.Before.UTC()) {
		return false
	}
	if q.Recency != RecencyNone {
		cutoff := now.UTC().Add(-q.Recency.Duration())
		if pub.Before(cutoff) {
			return false
		}
	}
	return true
}

var trackingParams = map[string]bool{
	"fbclid":  true,
	"gclid":   true,
	"dclid":   true,
	"msclkid": true,
	"yclid":   true,
	"mc_cid":  true,
	"mc_eid":  true,
	"ref_src": true,
	"ref_url": true,
	"si":      true,
	"_hsenc":  true,
	"_hsmi":   true,
	"igshid":  true,
}

// CanonicalizeURL normalizes a result URL for deduplication: lowercases scheme
// and host, strips leading "www.", strips default ports, drops fragment and
// tracking parameters (utm_*, fbclid, gclid, ...), sorts remaining query params,
// and strips trailing "/".
func CanonicalizeURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return strings.TrimSpace(raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "" {
		scheme = "https"
	}
	host := strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), "www.")
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	hostPort := host
	if port != "" {
		hostPort = host + ":" + port
	}

	cleanPath := u.EscapedPath()
	cleanPath = strings.TrimRight(cleanPath, "/")

	// Filter and deterministically sort query params.
	var encodedQuery string
	if u.RawQuery != "" {
		vals := u.Query()
		filtered := url.Values{}
		for k, vs := range vals {
			kl := strings.ToLower(k)
			if strings.HasPrefix(kl, "utm_") || trackingParams[kl] {
				continue
			}
			filtered[k] = vs
		}
		if len(filtered) > 0 {
			keys := make([]string, 0, len(filtered))
			for k := range filtered {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var qp []string
			for _, k := range keys {
				vs := append([]string(nil), filtered[k]...)
				sort.Strings(vs)
				for _, v := range vs {
					qp = append(qp, url.QueryEscape(k)+"="+url.QueryEscape(v))
				}
			}
			encodedQuery = strings.Join(qp, "&")
		}
	}

	out := scheme + "://" + hostPort + cleanPath
	if encodedQuery != "" {
		out += "?" + encodedQuery
	}
	return out
}

// dedupKey strips the http/https scheme from CanonicalizeURL so http and https
// variants of the same canonical page deduplicate together.
func dedupKey(raw string) string {
	c := CanonicalizeURL(raw)
	c = strings.TrimPrefix(c, "https://")
	c = strings.TrimPrefix(c, "http://")
	return c
}

var relativeAgeRe = regexp.MustCompile(`(?i)\b(\d+)\s+(second|minute|hour|day|week|month|year)s?\s+ago\b`)

// ParseDate parses ISO-8601 dates, common English date formats, and relative
// age strings ("3 days ago", "yesterday") into UTC timestamps.
func ParseDate(raw string, now time.Time) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	low := strings.ToLower(s)
	if low == "today" || low == "just now" {
		return now.UTC(), true
	}
	if low == "yesterday" {
		return now.UTC().Add(-24 * time.Hour), true
	}
	if m := relativeAgeRe.FindStringSubmatch(low); len(m) == 3 {
		n, err := strconv.Atoi(m[1])
		if err == nil && n >= 0 {
			switch m[2] {
			case "second":
				return now.UTC().Add(-time.Duration(n) * time.Second), true
			case "minute":
				return now.UTC().Add(-time.Duration(n) * time.Minute), true
			case "hour":
				return now.UTC().Add(-time.Duration(n) * time.Hour), true
			case "day":
				return now.UTC().Add(-time.Duration(n) * 24 * time.Hour), true
			case "week":
				return now.UTC().Add(-time.Duration(n) * 7 * 24 * time.Hour), true
			case "month":
				return now.UTC().Add(-time.Duration(n) * 30 * 24 * time.Hour), true
			case "year":
				return now.UTC().Add(-time.Duration(n) * 365 * 24 * time.Hour), true
			}
		}
	}

	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
		time.RFC1123Z,
		time.RFC1123,
		"Jan 2, 2006",
		"January 2, 2006",
		"2 Jan 2006",
		"2 January 2006",
		"Jan 02, 2006",
		"02 Jan 2006",
		"2006/01/02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
