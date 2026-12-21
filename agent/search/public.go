// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	defaultPublicSoftDeadline = 5 * time.Second
	defaultPublicHardDeadline = 15 * time.Second
)

// ─── Startpage HTML ──────────────────────────────────────────────────────────

// StartpageProvider scrapes Startpage's keyless web search HTML endpoint.
type StartpageProvider struct {
	Client       *http.Client
	Endpoint     string
	DialFailures DialFailureCounter
	Now          func() time.Time
}

func (p *StartpageProvider) Name() string { return "startpage" }

func (p *StartpageProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *StartpageProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = StartpageEndpoint
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	rendered, withDate := q.RenderStartpage()
	form := url.Values{
		"query":    {rendered},
		"cat":      {"web"},
		"language": {"english"},
	}
	if withDate != "" {
		form.Set("with_date", withDate)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	setBrowserHeaders(req, "https://www.startpage.com", "https://www.startpage.com/")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(raw[:min(len(raw), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}

	body := string(raw)
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not parse Startpage HTML", Cause: err}
	}
	results := parseStartpageHTML(doc, p.now(), limit)
	if len(results) == 0 && looksLikeBotChallenge(body) {
		return nil, &ProviderError{
			Provider:   p.Name(),
			Kind:       ErrKindRateLimited,
			StatusCode: http.StatusTooManyRequests,
			Message:    "HTTP 429 rate-limited (Startpage bot challenge)",
		}
	}
	return results, nil
}

func parseStartpageHTML(doc *html.Node, now time.Time, limit int) []Result {
	var out []Result
	seen := map[string]bool{}

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if len(out) >= limit {
			return
		}
		if n.Type == html.ElementNode && (n.Data == "div" || n.Data == "section" || n.Data == "article") {
			if hasClass(n, "result") || hasClass(n, "w-gl__result") {
				if hit, ok := parseStartpageContainer(n, now); ok {
					key := dedupKey(hit.URL)
					if !seen[key] {
						seen[key] = true
						hit.Engine = "startpage"
						hit.Sources = []string{"startpage"}
						hit.Position = len(out) + 1
						out = append(out, hit)
					}
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func parseStartpageContainer(container *html.Node, now time.Time) (Result, bool) {
	var title, href, snippet, dateRaw string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "a" && href == "" && (hasClass(n, "result-link") || hasClass(n, "w-gl__result-title") || hasClass(n, "result-title") || hasClass(n, "w-gl__result-url")) {
				cand := strings.TrimSpace(attr(n, "href"))
				if isSafeHTTPURL(cand) && !isHostMatch(cand, "startpage.com") {
					href = cand
					title = nodeText(n)
				}
			}
			if (hasClass(n, "description") || hasClass(n, "w-gl__description")) && snippet == "" {
				snippet = nodeText(n)
			}
			if (hasClass(n, "date") || hasClass(n, "result-date") || n.Data == "time") && dateRaw == "" {
				dateRaw = firstNonEmpty(attr(n, "datetime"), nodeText(n))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(container)
	if !isSafeHTTPURL(href) || isHostMatch(href, "startpage.com") {
		return Result{}, false
	}
	res := Result{
		Title:   firstNonEmpty(title, hostOf(href)),
		URL:     href,
		Snippet: snippet,
	}
	if dateRaw != "" {
		if t, ok := ParseDate(dateRaw, now); ok {
			res.PublishedAt = &t
			res.Published = t.Format("2006-01-02")
		} else {
			res.Published = dateRaw
		}
	}
	return res, true
}

// ─── Mojeek HTML ─────────────────────────────────────────────────────────────

// MojeekProvider scrapes Mojeek's independent keyless HTML search index.
type MojeekProvider struct {
	Client       *http.Client
	Endpoint     string
	DialFailures DialFailureCounter
}

func (p *MojeekProvider) Name() string { return "mojeek" }

func (p *MojeekProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = MojeekEndpoint
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	params := url.Values{"q": {q.RenderMojeek()}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	setBrowserHeaders(req, "", "https://www.mojeek.com/")

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(raw[:min(len(raw), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}

	body := string(raw)
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not parse Mojeek HTML", Cause: err}
	}
	results := parseMojeekHTML(doc, limit)
	if len(results) == 0 && looksLikeBotChallenge(body) {
		return nil, &ProviderError{
			Provider:   p.Name(),
			Kind:       ErrKindRateLimited,
			StatusCode: http.StatusTooManyRequests,
			Message:    "HTTP 429 rate-limited (Mojeek bot challenge)",
		}
	}
	return results, nil
}

func parseMojeekHTML(doc *html.Node, limit int) []Result {
	var out []Result
	seen := map[string]bool{}

	var walkList func(*html.Node)
	walkList = func(n *html.Node) {
		if len(out) >= limit {
			return
		}
		if n.Type == html.ElementNode && n.Data == "li" {
			var title, href, snippet string
			var inner func(*html.Node)
			inner = func(c *html.Node) {
				if c.Type == html.ElementNode {
					if c.Data == "a" && hasClass(c, "title") && href == "" {
						cand := strings.TrimSpace(attr(c, "href"))
						if isSafeHTTPURL(cand) && !isHostMatch(cand, "mojeek.com") {
							href = cand
							title = nodeText(c)
						}
					}
					if c.Data == "p" && hasClass(c, "s") && snippet == "" {
						snippet = nodeText(c)
					}
				}
				for ch := c.FirstChild; ch != nil; ch = ch.NextSibling {
					inner(ch)
				}
			}
			inner(n)
			if isSafeHTTPURL(href) {
				key := dedupKey(href)
				if !seen[key] {
					seen[key] = true
					out = append(out, Result{
						Title:    firstNonEmpty(title, hostOf(href)),
						URL:      href,
						Snippet:  snippet,
						Engine:   "mojeek",
						Sources:  []string{"mojeek"},
						Position: len(out) + 1,
					})
				}
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walkList(c)
		}
	}

	var findResults func(*html.Node)
	findResults = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "ul" && hasClass(n, "results-standard") {
			walkList(n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findResults(c)
		}
	}
	findResults(doc)
	if len(out) == 0 {
		walkList(doc)
	}
	return out
}

// ─── Hacker News Algolia JSON API ────────────────────────────────────────────

// HNAlgoliaProvider queries Hacker News Algolia's keyless JSON API as a
// secondary tech/security signal booster.
type HNAlgoliaProvider struct {
	Client       *http.Client
	Endpoint     string
	DialFailures DialFailureCounter
	Now          func() time.Time
}

func (p *HNAlgoliaProvider) Name() string { return "hn" }

func (p *HNAlgoliaProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *HNAlgoliaProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = HNAlgoliaEndpoint
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	now := p.now()
	rendered, numericFilters := q.RenderHN(now)
	params := url.Values{
		"query":       {rendered},
		"tags":        {"story"},
		"hitsPerPage": {fmt.Sprintf("%d", limit)},
	}
	if numericFilters != "" {
		params.Set("numericFilters", numericFilters)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", defaultBrowserUA)

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(raw[:min(len(raw), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}

	var payload struct {
		Hits []struct {
			ObjectID    string `json:"objectID"`
			Title       string `json:"title"`
			URL         string `json:"url"`
			StoryText   string `json:"story_text"`
			CreatedAt   string `json:"created_at"`
			Points      int    `json:"points"`
			NumComments int    `json:"num_comments"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not parse HN Algolia response", Cause: err}
	}

	out := make([]Result, 0, min(len(payload.Hits), limit))
	for _, h := range payload.Hits {
		if len(out) >= limit {
			break
		}
		target := strings.TrimSpace(h.URL)
		if target == "" && h.ObjectID != "" {
			target = "https://news.ycombinator.com/item?id=" + h.ObjectID
		}
		if !isSafeHTTPURL(target) {
			continue
		}
		snippet := collapseWS(stripHTML(h.StoryText))
		if snippet == "" {
			snippet = fmt.Sprintf("Hacker News discussion (%d points, %d comments)", h.Points, h.NumComments)
		}
		res := Result{
			Title:    firstNonEmpty(collapseWS(h.Title), hostOf(target)),
			URL:      target,
			Snippet:  snippet,
			Engine:   p.Name(),
			Sources:  []string{p.Name()},
			Position: len(out) + 1,
		}
		if d := strings.TrimSpace(h.CreatedAt); d != "" {
			if t, ok := ParseDate(d, now); ok {
				res.PublishedAt = &t
				res.Published = t.Format("2006-01-02")
			}
		}
		out = append(out, res)
	}
	return out, nil
}

func looksLikeBotChallenge(body string) bool {
	low := strings.ToLower(body)
	for _, m := range []string{
		"captcha",
		"g-recaptcha",
		"hcaptcha",
		"unusual traffic",
		"verify you are human",
		"access denied",
		"bot challenge",
		"please complete the security check",
	} {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

func isHostMatch(rawURL, domain string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// ─── Keyless Public Meta-Search Fan-Out & Consensus Fusion ───────────────────

// PublicEngine pairs one keyless search provider with its fusion weight.
type PublicEngine struct {
	Provider Provider
	Weight   float64
	Primary  bool
}

// PublicMetaProvider fans out in parallel across keyless public engines with a
// 5s soft deadline (early return once >=2 engines or primary succeeds with
// enough results) and a 15s hard deadline, deduplicating canonical URLs and
// ranking by cross-engine consensus + best reciprocal rank.
type PublicMetaProvider struct {
	Engines      []PublicEngine
	Cooldowns    *CooldownTracker
	SoftDeadline time.Duration
	HardDeadline time.Duration
}

// NewPublicMetaProvider wires DuckDuckGo HTML, Startpage HTML, Mojeek HTML,
// and HN Algolia JSON into a single keyless meta-search provider.
func NewPublicMetaProvider(client *http.Client, dialFailures DialFailureCounter, cooldowns *CooldownTracker) *PublicMetaProvider {
	return &PublicMetaProvider{
		Engines: []PublicEngine{
			{Provider: &DDGProvider{Client: client, DialFailures: dialFailures}, Weight: 1.0, Primary: true},
			{Provider: &StartpageProvider{Client: client, DialFailures: dialFailures}, Weight: 1.0},
			{Provider: &MojeekProvider{Client: client, DialFailures: dialFailures}, Weight: 0.9},
			{Provider: &HNAlgoliaProvider{Client: client, DialFailures: dialFailures}, Weight: 0.65},
		},
		Cooldowns:    cooldowns,
		SoftDeadline: defaultPublicSoftDeadline,
		HardDeadline: defaultPublicHardDeadline,
	}
}

func (p *PublicMetaProvider) Name() string { return "public" }

func (p *PublicMetaProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	results, _, _, err := p.SearchDetailed(ctx, q, limit, nil)
	return results, err
}

type engineOutcome struct {
	name    string
	weight  float64
	primary bool
	order   int
	results []Result
	err     error
}

// SearchDetailed runs the parallel fan-out and returns merged/ranked results,
// the list of engines that contributed hits, diagnostic notes, and any error
// if every engine failed.
func (p *PublicMetaProvider) SearchDetailed(ctx context.Context, q StructuredQuery, limit int, exclude map[string]bool) ([]Result, []string, []string, error) {
	if limit <= 0 {
		limit = 5
	}
	soft := p.SoftDeadline
	if soft <= 0 {
		soft = defaultPublicSoftDeadline
	}
	hard := p.HardDeadline
	if hard <= 0 {
		hard = defaultPublicHardDeadline
	}
	if hard < soft {
		hard = soft
	}

	var active []PublicEngine
	var notes []string
	var skippedCooling []string
	for _, eng := range p.Engines {
		if eng.Provider == nil {
			continue
		}
		name := eng.Provider.Name()
		if exclude[name] {
			continue
		}
		if p.Cooldowns != nil {
			if cooling, _ := p.Cooldowns.IsCoolingDown(name); cooling {
				skippedCooling = append(skippedCooling, name)
				continue
			}
		}
		active = append(active, eng)
	}

	if len(active) == 0 {
		if len(skippedCooling) > 0 {
			return nil, nil, nil, &ProviderError{
				Provider:   "public",
				Kind:       ErrKindRateLimited,
				StatusCode: http.StatusTooManyRequests,
				Message:    fmt.Sprintf("all public engines are in rate-limit cooldown (%s)", strings.Join(skippedCooling, ", ")),
			}
		}
		return nil, nil, nil, &ProviderError{Provider: "public", Kind: ErrKindOther, Message: "no public search engines configured"}
	}

	fanCtx, cancel := context.WithTimeout(ctx, hard)
	defer cancel()

	ch := make(chan engineOutcome, len(active))
	for i, eng := range active {
		weight := eng.Weight
		if weight <= 0 {
			weight = 1.0
		}
		go func(idx int, e PublicEngine, w float64) {
			res, err := e.Provider.Search(fanCtx, q, limit)
			ch <- engineOutcome{
				name:    e.Provider.Name(),
				weight:  w,
				primary: e.Primary,
				order:   idx,
				results: res,
				err:     err,
			}
		}(i, eng, weight)
	}

	softTimer := time.NewTimer(soft)
	defer softTimer.Stop()
	softCh := softTimer.C
	softExpired := false

	completed := 0
	succeededWithHits := 0
	primaryReady := false
	var outcomes []engineOutcome
	var errMsgs []string

	canEarlyReturn := func() bool {
		return succeededWithHits >= 2 || primaryReady
	}

waitLoop:
	for completed < len(active) {
		if softExpired && canEarlyReturn() {
			break
		}
		select {
		case out := <-ch:
			completed++
			outcomes = append(outcomes, out)
			if out.err != nil {
				if p.Cooldowns != nil && TriggersCooldownError(out.err) {
					p.Cooldowns.MarkRateLimited(out.name)
				}
				errMsgs = append(errMsgs, out.err.Error())
			} else if len(out.results) > 0 {
				succeededWithHits++
				if out.primary && len(out.results) >= limit {
					primaryReady = true
				}
			}
		case <-softCh:
			softCh = nil
			softExpired = true
			if canEarlyReturn() {
				break waitLoop
			}
		case <-fanCtx.Done():
			break waitLoop
		}
	}
	// Cancel any stragglers still running past soft/hard return.
	cancel()

	merged, enginesUsed := fuseResults(outcomes, limit)
	if len(skippedCooling) > 0 {
		notes = append(notes, "skipped rate-limited engines in cooldown: "+strings.Join(skippedCooling, ", "))
	}
	if len(merged) == 0 {
		if len(errMsgs) > 0 {
			return nil, nil, notes, &ProviderError{
				Provider: "public",
				Kind:     ErrKindNetwork,
				Message:  "all public engines failed (" + strings.Join(errMsgs, "; ") + ")",
			}
		}
		return nil, enginesUsed, notes, nil
	}
	return merged, enginesUsed, notes, nil
}

type fusedCandidate struct {
	key        string
	res        Result
	score      float64
	bestRank   int
	bestOrder  int
	engineSet  map[string]bool
	engineList []string
}

// fuseResults deduplicates hits by canonical URL and ranks them by cross-engine
// consensus + weighted reciprocal rank fusion (RRF).
func fuseResults(outcomes []engineOutcome, limit int) ([]Result, []string) {
	// Keep engine ordering deterministic.
	sort.Slice(outcomes, func(i, j int) bool { return outcomes[i].order < outcomes[j].order })

	const rrfK = 10.0
	const consensusBonus = 0.15

	byKey := map[string]*fusedCandidate{}
	var enginesUsed []string

	for _, out := range outcomes {
		if out.err != nil || len(out.results) == 0 {
			continue
		}
		enginesUsed = append(enginesUsed, out.name)
		seenInEngine := map[string]bool{}
		for idx, hit := range out.results {
			if !isSafeHTTPURL(hit.URL) {
				continue
			}
			key := dedupKey(hit.URL)
			if seenInEngine[key] {
				continue
			}
			seenInEngine[key] = true

			rank := idx + 1
			rrf := out.weight / (rrfK + float64(rank))

			cand, ok := byKey[key]
			if !ok {
				cp := hit
				cp.Sources = []string{out.name}
				cp.Engine = out.name
				byKey[key] = &fusedCandidate{
					key:        key,
					res:        cp,
					score:      rrf,
					bestRank:   rank,
					bestOrder:  out.order,
					engineSet:  map[string]bool{out.name: true},
					engineList: []string{out.name},
				}
				continue
			}

			cand.score += rrf
			if !cand.engineSet[out.name] {
				cand.engineSet[out.name] = true
				cand.engineList = append(cand.engineList, out.name)
			}
			if rank < cand.bestRank {
				cand.bestRank = rank
			}
			if out.order < cand.bestOrder {
				cand.bestOrder = out.order
			}
			// Merge richest metadata across engines; prefer https URL over http.
			if strings.HasPrefix(hit.URL, "https://") && strings.HasPrefix(cand.res.URL, "http://") {
				cand.res.URL = hit.URL
			}
			if len(hit.Title) > len(cand.res.Title) {
				cand.res.Title = hit.Title
			}
			if len(hit.Snippet) > len(cand.res.Snippet) {
				cand.res.Snippet = hit.Snippet
			}
			if cand.res.PublishedAt == nil && hit.PublishedAt != nil {
				t := *hit.PublishedAt
				cand.res.PublishedAt = &t
				cand.res.Published = hit.Published
			} else if cand.res.Published == "" && hit.Published != "" {
				cand.res.Published = hit.Published
			}
		}
	}

	cands := make([]*fusedCandidate, 0, len(byKey))
	for _, c := range byKey {
		if len(c.engineList) > 1 {
			c.score += consensusBonus * float64(len(c.engineList)-1)
		}
		c.res.Sources = append([]string(nil), c.engineList...)
		cands = append(cands, c)
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if len(cands[i].engineList) != len(cands[j].engineList) {
			return len(cands[i].engineList) > len(cands[j].engineList)
		}
		if cands[i].bestRank != cands[j].bestRank {
			return cands[i].bestRank < cands[j].bestRank
		}
		if cands[i].bestOrder != cands[j].bestOrder {
			return cands[i].bestOrder < cands[j].bestOrder
		}
		return cands[i].key < cands[j].key
	})

	if limit > 0 && len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]Result, len(cands))
	for i, c := range cands {
		r := c.res
		r.Position = i + 1
		out[i] = r
	}
	return out, enginesUsed
}
