// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestCheckURL(t *testing.T) {
	rejected := []string{
		"http://github.com/x",
		"https://evil.example/x",
		"https://github.com.evil.example/x",
		"https://raw.githubusercontent.com.evil.example/x",
		"https://127.0.0.1/x",
	}
	for _, raw := range rejected {
		if err := checkURL(mustURL(t, raw)); err == nil {
			t.Errorf("checkURL(%q) accepted", raw)
		}
	}
	allowed := []string{
		"https://api.github.com/repos/x/releases/latest",
		"https://github.com/x/y.zip",
		"https://Objects.GitHubusercontent.com/a",
		"https://release-assets.githubusercontent.com/a",
		"https://raw.githubusercontent.com/a",
	}
	for _, raw := range allowed {
		if err := checkURL(mustURL(t, raw)); err != nil {
			t.Errorf("checkURL(%q) rejected: %v", raw, err)
		}
	}
}

func TestNewClient(t *testing.T) {
	c := NewClient("  http://proxy.local:3128  ")
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("proxy transport missing: %#v", c.Transport)
	}
	u, err := tr.Proxy(&http.Request{})
	if err != nil || u.String() != "http://proxy.local:3128" {
		t.Errorf("proxy = %v, %v", u, err)
	}
	if c.Timeout.Minutes() != 30 {
		t.Errorf("timeout = %v", c.Timeout)
	}

	if tr := NewClient("").Transport.(*http.Transport); tr.Proxy != nil {
		t.Error("empty proxy must mean direct")
	}

	if err := c.CheckRedirect(&http.Request{URL: mustURL(t, "https://evil.example/x")}, nil); err == nil {
		t.Error("redirect to a foreign host accepted")
	}
	via := make([]*http.Request, 10)
	if err := c.CheckRedirect(&http.Request{URL: mustURL(t, "https://github.com/x")}, via); err == nil {
		t.Error("11th hop accepted")
	}
}

func TestFetchLatest(t *testing.T) {
	ctx := context.Background()
	if _, err := FetchLatest(ctx, responding(http.StatusForbidden, "")); err == nil || !strings.Contains(err.Error(), "60") {
		t.Errorf("403 = %v, want rate-limit error", err)
	}
	if _, err := FetchLatest(ctx, responding(http.StatusTooManyRequests, "")); err == nil {
		t.Error("429 accepted")
	}
	if _, err := FetchLatest(ctx, responding(http.StatusNotFound, "")); err == nil {
		t.Error("404 accepted")
	}
	if _, err := FetchLatest(ctx, responding(http.StatusInternalServerError, "")); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("500 = %v", err)
	}
	if _, err := FetchLatest(ctx, responding(http.StatusOK, "{nope")); err == nil {
		t.Error("bad JSON accepted")
	}
	if _, err := FetchLatest(ctx, responding(http.StatusOK, `{"tag_name":"  "}`)); err == nil || !strings.Contains(err.Error(), "tag") {
		t.Errorf("missing tag = %v", err)
	}

	body := `{"tag_name":"v1.2.3","name":"n","body":"notes","html_url":"https://github.com/r","published_at":"2026-01-02T03:04:05Z","assets":[{"name":"A.zip","browser_download_url":"https://github.com/a","size":7}]}`
	rel, err := FetchLatest(ctx, responding(http.StatusOK, body))
	if err != nil {
		t.Fatal(err)
	}
	if rel.TagName != "v1.2.3" || len(rel.Assets) != 1 || rel.Assets[0].Size != 7 {
		t.Errorf("decoded %+v", rel)
	}
	if rel.PublishedAt.IsZero() {
		t.Error("published_at not decoded")
	}
}

func TestFindAssetAndAssetName(t *testing.T) {
	rel := &Release{Assets: []Asset{{Name: "a.zip", Size: 1}, {Name: "B.ZIP", Size: 2}}}
	if a, ok := rel.FindAsset("b.zip"); !ok || a.Size != 2 {
		t.Errorf("case-insensitive match = %+v,%v", a, ok)
	}
	if _, ok := rel.FindAsset("c.zip"); ok {
		t.Error("missing asset matched")
	}
	if got := AssetName("v9.8.7", "linux", "arm64"); got != "kudeta-9.8.7-linux-arm64.zip" {
		t.Errorf("AssetName = %q", got)
	}
	if got := AssetName("9.8.7", "windows", "amd64"); got != "kudeta-9.8.7-windows-amd64.zip" {
		t.Errorf("AssetName = %q", got)
	}
}
