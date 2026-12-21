// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// DDGProvider scrapes DuckDuckGo's HTML endpoint with coherent browser headers,
// bot-challenge detection (anomaly-modal / anomaly.js / cc=bot / CAPTCHA),
// /l/?uddg= redirect unwrapping, ad filtering, and continuation pagination.
type DDGProvider struct {
	Client       *http.Client
	Endpoint     string
	DialFailures DialFailureCounter
	MaxPages     int
	Now          func() time.Time
}

func (p *DDGProvider) Name() string { return "ddgs" }

func (p *DDGProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *DDGProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = DDGEndpoint
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	maxPages := p.MaxPages
	if maxPages <= 0 {
		maxPages = 3
	}

	now := p.now()
	rendered, df := q.RenderDDG(now)
	form := url.Values{
		"q":  {rendered},
		"kl": {"wt-wt"},
	}
	if df != "" {
		form.Set("df", df)
	}

	var all []Result
	seen := map[string]bool{}

	for page := 0; page < maxPages && len(all) < limit; page++ {
		if ctx.Err() != nil {
			if len(all) > 0 {
				break
			}
			return nil, classifyTransportError(p.Name(), ctx.Err())
		}

		body, err := p.postForm(ctx, endpoint, form)
		if err != nil {
			if len(all) > 0 && page > 0 {
				// Return partial results already collected on earlier pages.
				break
			}
			return nil, err
		}

		if isDDGBotWall(body) {
			if len(all) > 0 && page > 0 {
				break
			}
			return nil, &ProviderError{
				Provider:   p.Name(),
				Kind:       ErrKindRateLimited,
				StatusCode: http.StatusTooManyRequests,
				Message:    "HTTP 429 rate-limited (DuckDuckGo bot challenge / anomaly-modal)",
			}
		}

		doc, err := html.Parse(strings.NewReader(body))
		if err != nil {
			if len(all) > 0 {
				break
			}
			return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not parse DuckDuckGo HTML", Cause: err}
		}

		pageHits, nextForm := parseDDGPage(doc, now)
		if len(pageHits) == 0 && page == 0 && isDDGSoftCaptcha(body) {
			return nil, &ProviderError{
				Provider:   p.Name(),
				Kind:       ErrKindRateLimited,
				StatusCode: http.StatusTooManyRequests,
				Message:    "HTTP 429 rate-limited (DuckDuckGo CAPTCHA challenge)",
			}
		}

		added := 0
		for _, hit := range pageHits {
			if len(all) >= limit {
				break
			}
			key := dedupKey(hit.URL)
			if seen[key] {
				continue
			}
			seen[key] = true
			hit.Engine = p.Name()
			hit.Sources = []string{p.Name()}
			hit.Position = len(all) + 1
			all = append(all, hit)
			added++
		}

		if added == 0 || len(nextForm) == 0 {
			break
		}
		form = nextForm
	}

	return all, nil
}

func (p *DDGProvider) postForm(ctx context.Context, endpoint string, form url.Values) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", classifyTransportError(p.Name(), err)
	}
	setBrowserHeaders(req, "https://html.duckduckgo.com", "https://html.duckduckgo.com/")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", classifyTransportError(p.Name(), err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", classifyTransportError(p.Name(), err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", classifyHTTPStatus(p.Name(), resp.StatusCode, string(raw[:min(len(raw), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}
	return string(raw), nil
}

// isDDGBotWall detects DuckDuckGo's HTTP 200 bot-challenge pages that would
// otherwise masquerade as empty 0-result pages.
func isDDGBotWall(body string) bool {
	low := strings.ToLower(body)
	markers := []string{
		"anomaly-modal",
		"anomaly.js",
		"cc=bot",
		"bots use duckduckgo too",
		"unfortunately, bots use duckduckgo",
		"please complete the following challenge",
		"challenge-form",
	}
	for _, m := range markers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

func isDDGSoftCaptcha(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "captcha") || strings.Contains(low, "verify you are human") || strings.Contains(low, "bot detection")
}

// parseDDGPage extracts search hits (skipping ads) and the continuation "Next"
// form parameters for page 2+ pagination.
func parseDDGPage(doc *html.Node, now time.Time) ([]Result, url.Values) {
	var results []Result
	var nextForm url.Values

	// Primary parse: walk individual result containers so title, snippet, and
	// timestamp stay accurately paired and ad blocks are dropped cleanly.
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "div" && hasClass(n, "result") && !hasClass(n, "result--ad") && !hasClass(n, "results_links_more") {
				if hit, ok := parseDDGResultContainer(n, now); ok {
					results = append(results, hit)
				}
				return
			}
			if n.Data == "form" && nextForm == nil {
				if f := extractDDGNextForm(n); len(f) > 0 {
					nextForm = f
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	// Fallback parse for minimal/flat markup without div.result wrappers.
	if len(results) == 0 {
		results = parseDDGFlat(doc)
	}
	return results, nextForm
}

func parseDDGResultContainer(container *html.Node, now time.Time) (Result, bool) {
	var title, href, snippet, dateRaw string

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "a" && hasClass(n, "result__a") && href == "" {
				href = unwrapDDGHref(attr(n, "href"))
				title = nodeText(n)
			}
			if hasClass(n, "result__snippet") && snippet == "" {
				snippet = nodeText(n)
			}
			if (hasClass(n, "result__timestamp") || hasClass(n, "result__date")) && dateRaw == "" {
				dateRaw = nodeText(n)
			}
			if n.Data == "time" && dateRaw == "" {
				dateRaw = firstNonEmpty(attr(n, "datetime"), nodeText(n))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(container)

	if !isSafeHTTPURL(href) || isDDGInternalOrAd(href) {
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

func parseDDGFlat(doc *html.Node) []Result {
	type hit struct{ title, href string }
	var hits []hit
	var snippets []string

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "a" && hasClass(n, "result__a") {
				hits = append(hits, hit{title: nodeText(n), href: unwrapDDGHref(attr(n, "href"))})
			}
			if hasClass(n, "result__snippet") {
				snippets = append(snippets, nodeText(n))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	var out []Result
	for i, h := range hits {
		if !isSafeHTTPURL(h.href) || isDDGInternalOrAd(h.href) {
			continue
		}
		snip := ""
		if i < len(snippets) {
			snip = snippets[i]
		}
		out = append(out, Result{
			Title:   firstNonEmpty(h.title, hostOf(h.href)),
			URL:     h.href,
			Snippet: snip,
		})
	}
	return out
}

func extractDDGNextForm(formNode *html.Node) url.Values {
	isNext := false
	vals := url.Values{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "input" {
			typ := strings.ToLower(attr(n, "type"))
			name := attr(n, "name")
			val := attr(n, "value")
			if typ == "submit" && strings.EqualFold(strings.TrimSpace(val), "next") {
				isNext = true
			}
			if typ == "hidden" && name != "" {
				vals.Set(name, val)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(formNode)
	if !isNext || vals.Get("q") == "" {
		return nil
	}
	return vals
}

// unwrapDDGHref resolves DuckDuckGo's redirect links:
// "/l/?uddg=<url-encoded>" or "//duckduckgo.com/l/?uddg=<url-encoded>".
func unwrapDDGHref(href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	} else if strings.HasPrefix(href, "/l/?") {
		href = "https://duckduckgo.com" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if target := strings.TrimSpace(u.Query().Get("uddg")); target != "" {
		if isSafeHTTPURL(target) {
			return target
		}
		return ""
	}
	if isSafeHTTPURL(href) {
		return href
	}
	return ""
}

func isDDGInternalOrAd(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	host := strings.ToLower(u.Hostname())
	if host == "duckduckgo.com" || strings.HasSuffix(host, ".duckduckgo.com") {
		if strings.HasPrefix(u.Path, "/y.js") || strings.HasPrefix(u.Path, "/l/") {
			return true
		}
	}
	return false
}
