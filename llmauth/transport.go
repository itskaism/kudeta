// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// CredentialStore loads and persists refreshed credentials for one linked profile.
type CredentialStore interface {
	Load(ctx context.Context) (*Credentials, error)
	Save(ctx context.Context, creds Credentials) error
}

// NewAuthInjector returns a request-level auth hook that ensures the linked
// OAuth/device-code token is fresh (single-flight per profile) and injects the
// exact wire authentication headers required by the provider.
func NewAuthInjector(providerID string, store CredentialStore, httpClient *http.Client) func(*http.Request) error {
	spec, _ := Lookup(providerID)
	var mu sync.Mutex
	var cached *Credentials

	return func(req *http.Request) error {
		if store == nil {
			return errors.New("OAuth credential store unavailable")
		}
		ctx := req.Context()
		mu.Lock()
		defer mu.Unlock()

		creds := cached
		if creds == nil {
			loaded, err := store.Load(ctx)
			if err != nil {
				return fmt.Errorf("load %s OAuth credentials: %w", providerID, err)
			}
			if loaded == nil || strings.TrimSpace(loaded.AccessToken) == "" {
				return fmt.Errorf("%s OAuth credentials missing; sign in again", providerID)
			}
			creds = loaded
			cached = loaded
		}

		if creds.NeedsRefresh(time.Now().UTC()) {
			// Re-read from store first in case another worker/process already refreshed.
			if latest, err := store.Load(ctx); err == nil && latest != nil && latest.AccessToken != "" && !latest.NeedsRefresh(time.Now().UTC()) {
				creds = latest
				cached = latest
			} else {
				refreshed, err := RefreshToken(ctx, httpClient, spec, *creds)
				if err != nil {
					return err
				}
				if err := store.Save(ctx, *refreshed); err != nil {
					return fmt.Errorf("persist refreshed %s OAuth token: %w", providerID, err)
				}
				creds = refreshed
				cached = refreshed
			}
		}

		ApplyRequestHeaders(req, spec.HeaderStyle, *creds)
		return nil
	}
}

// ApplyRequestHeaders rewrites outgoing authentication headers according to the
// provider's OAuth wire contract, and routes to the account's APIEndpoint when
// one is recorded (e.g. regional/enterprise Copilot endpoints in a pool).
func ApplyRequestHeaders(req *http.Request, style HeaderStyle, creds Credentials) {
	token := strings.TrimSpace(creds.AccessToken)
	if token == "" {
		return
	}
	applyAPIEndpoint(req, creds.APIEndpoint)
	switch style {
	case HeaderAnthropicOAuth:
		applyAnthropicOAuthHeaders(req, creds)
	case HeaderBearerStripAPIKey:
		req.Header.Del("x-api-key")
		req.Header.Del("X-Api-Key")
		req.Header.Set("Authorization", "Bearer "+token)
	case HeaderOpenAICodex:
		applyCodexBaseHeaders(req, creds, "")
	case HeaderGitHubCopilot:
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Copilot-Integration-Id", "vscode-chat")
		req.Header.Set("Editor-Version", "vscode/1.99.0")
		req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.26.7")
	case HeaderKimiCLI:
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range kimiDeviceHeaders() {
			req.Header.Set(k, v)
		}
	case HeaderXAIOAuth:
		applyXAIOAuthHeaders(req, creds)
	case HeaderGoogleAntigravity:
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", AntigravityUserAgent())
	case HeaderGoogleGeminiCLI:
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range GeminiCLIHeaders("") {
			req.Header.Set(k, v)
		}
	default:
		if req.Header.Get("x-api-key") != "" {
			req.Header.Set("x-api-key", token)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
}

// dispatchWithWireAdapter executes req through base using the provider's
// full wire-protocol adapter (request/response shaping + header injection).
func dispatchWithWireAdapter(req *http.Request, style HeaderStyle, creds Credentials, base http.RoundTripper) (*http.Response, error) {
	if base == nil {
		base = http.DefaultTransport
	}
	switch style {
	case HeaderOpenAICodex:
		return codexRoundTrip(req, creds, base)
	case HeaderAnthropicOAuth:
		return anthropicOAuthRoundTrip(req, creds, base)
	case HeaderXAIOAuth:
		return xaiOAuthRoundTrip(req, creds, base)
	case HeaderGoogleAntigravity:
		return cloudCodeAssistRoundTrip(req, creds, base, true)
	case HeaderGoogleGeminiCLI:
		return cloudCodeAssistRoundTrip(req, creds, base, false)
	default:
		ApplyRequestHeaders(req, style, creds)
		return base.RoundTrip(req)
	}
}

func applyAPIEndpoint(req *http.Request, rawEndpoint string) {
	if req == nil || req.URL == nil {
		return
	}
	raw := strings.TrimSpace(rawEndpoint)
	if raw == "" {
		return
	}
	ep, err := url.Parse(raw)
	if err != nil || ep.Host == "" || (ep.Scheme != "https" && ep.Scheme != "http") {
		return
	}
	req.URL.Scheme = ep.Scheme
	req.URL.Host = ep.Host
	req.Host = ep.Host

	epPath := strings.TrimRight(ep.Path, "/")
	if epPath == "" {
		return
	}
	reqPath := req.URL.Path
	if reqPath == "" {
		req.URL.Path = epPath
		req.URL.RawPath = ""
		return
	}
	if !strings.HasPrefix(reqPath, "/") {
		reqPath = "/" + reqPath
	}
	if reqPath == epPath || strings.HasPrefix(reqPath, epPath+"/") {
		req.URL.Path = reqPath
		req.URL.RawPath = ""
		return
	}
	if strings.HasSuffix(epPath, "/v1") && (reqPath == "/v1" || strings.HasPrefix(reqPath, "/v1/")) {
		req.URL.Path = epPath + strings.TrimPrefix(reqPath, "/v1")
		req.URL.RawPath = ""
		return
	}
	req.URL.Path = epPath + reqPath
	req.URL.RawPath = ""
}
