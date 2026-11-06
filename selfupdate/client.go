// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Repo is the fixed release source. Keeping it out of configuration means a
// settings edit cannot redirect binary downloads to another repository.
const Repo = "itskaism/KUDETA"

const latestURL = "https://api.github.com/repos/" + Repo + "/releases/latest"

// allowedHosts is the only host set the upgrade chain may touch. Redirect checks
// make every hop pass through it; the checksum remains the second gate.
var allowedHosts = map[string]bool{
	"api.github.com":                       true,
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
	"raw.githubusercontent.com":            true,
}

// Release is the subset of a GitHub release the updater uses.
type Release struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []Asset   `json:"assets"`
}

// Asset is one downloadable release file.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// NewClient builds a dedicated client: its own transport (so foreign global
// settings cannot relax TLS), an optional proxy, a long whole-download timeout
// and a GitHub-only redirect policy.
func NewClient(proxy string) *http.Client {
	tr := &http.Transport{
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 15 * time.Second,
	}
	if p := strings.TrimSpace(proxy); p != "" {
		if pu, err := url.Parse(p); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   30 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return checkURL(req.URL)
		},
	}
}

// checkURL enforces HTTPS and the host allowlist.
func checkURL(u *url.URL) error {
	if u.Scheme != "https" {
		return fmt.Errorf("refusing a non-HTTPS address: %s", u.Scheme+"://"+u.Host)
	}
	if !allowedHosts[strings.ToLower(u.Hostname())] {
		return fmt.Errorf("refusing an address outside GitHub domains: %s", u.Hostname())
	}
	return nil
}

// FetchLatest reads the newest non-draft, non-prerelease release.
func FetchLatest(ctx context.Context, c *http.Client) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return nil, err
	}
	if err := checkURL(req.URL); err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kudeta-selfupdate")

	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not connect to GitHub (a global proxy can be set in the system settings): %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusTooManyRequests:
		return nil, fmt.Errorf("hit the GitHub API rate limit (60 requests per hour). Try again later")
	case http.StatusNotFound:
		return nil, fmt.Errorf("repository %s has no stable release yet", Repo)
	default:
		return nil, fmt.Errorf("GitHub returned status code %d", resp.StatusCode)
	}

	var rel Release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("could not parse the release response: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, fmt.Errorf("the release has no tag")
	}
	return &rel, nil
}

// AssetName mirrors the packaging name produced by build.sh: the tag loses its
// leading v.
func AssetName(tag, goos, goarch string) string {
	return fmt.Sprintf("kudeta-%s-%s-%s.zip", strings.TrimPrefix(tag, "v"), goos, goarch)
}

// FindAsset matches an asset name case-insensitively.
func (r *Release) FindAsset(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if strings.EqualFold(a.Name, name) {
			return a, true
		}
	}
	return Asset{}, false
}
