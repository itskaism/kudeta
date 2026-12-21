// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SearXNGEndpoint validates an admin-configured self-hosted SearXNG base URL
// (http or https with a non-empty host, no credentials, query, or fragment)
// and returns the normalized /search endpoint URL.
func SearXNGEndpoint(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return "", errors.New("searxng search requires a SearXNG instance URL")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("SearXNG URL must be a valid http:// or https:// base URL without credentials or query parameters")
	}
	if strings.HasSuffix(u.Path, "/search") {
		return u.String(), nil
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/search"
	return u.String(), nil
}

// SearXNGProvider queries an admin-configured self-hosted SearXNG instance via
// its JSON search API (<baseURL>/search?q=...&format=json).
type SearXNGProvider struct {
	Client       *http.Client
	BaseURL      string
	DialFailures DialFailureCounter
	Now          func() time.Time
}

func (p *SearXNGProvider) Name() string { return "searxng" }

func (p *SearXNGProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *SearXNGProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	endpoint, err := SearXNGEndpoint(p.BaseURL)
	if err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindBadRequest, Message: err.Error(), Cause: err}
	}
	if p.Client == nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "SearXNG HTTP client is not configured"}
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}

	rendered := q.renderInline(true, true)
	params := url.Values{
		"q":      {rendered},
		"format": {"json"},
	}
	if q.Recency != RecencyNone {
		params.Set("time_range", string(q.Recency))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Kudeta-Search/1.0")

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, &ProviderError{
			Provider:   p.Name(),
			Kind:       ErrKindGatewayDenied,
			StatusCode: resp.StatusCode,
			Message:    "SearXNG returned a redirect (redirects are disabled for self-hosted search backends)",
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(body[:min(len(body), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}

	var payload struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			Snippet       string `json:"snippet"`
			PublishedDate string `json:"publishedDate"`
			PubDate       string `json:"pubdate"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &ProviderError{
			Provider: p.Name(),
			Kind:     ErrKindOther,
			Message:  "could not parse SearXNG JSON response (verify json format is enabled in SearXNG settings.yml)",
			Cause:    err,
		}
	}

	now := p.now()
	out := make([]Result, 0, min(len(payload.Results), limit))
	seen := make(map[string]bool, len(payload.Results))
	for _, r := range payload.Results {
		if len(out) >= limit {
			break
		}
		rawURL := strings.TrimSpace(r.URL)
		if !isSafeHTTPURL(rawURL) || seen[rawURL] {
			continue
		}
		seen[rawURL] = true
		snippet := strings.TrimSpace(r.Content)
		if snippet == "" {
			snippet = strings.TrimSpace(r.Snippet)
		}
		res := Result{
			Title:    firstNonEmpty(collapseWS(stripHTML(r.Title)), hostOf(rawURL)),
			URL:      rawURL,
			Snippet:  collapseWS(stripHTML(snippet)),
			Engine:   p.Name(),
			Sources:  []string{p.Name()},
			Position: len(out) + 1,
		}
		dateRaw := strings.TrimSpace(r.PublishedDate)
		if dateRaw == "" {
			dateRaw = strings.TrimSpace(r.PubDate)
		}
		if dateRaw != "" {
			if t, ok := ParseDate(dateRaw, now); ok {
				res.PublishedAt = &t
				res.Published = t.Format("2006-01-02")
			} else {
				res.Published = dateRaw
			}
		}
		out = append(out, res)
	}
	return out, nil
}
