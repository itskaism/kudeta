// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
// provider's OAuth wire contract.
func ApplyRequestHeaders(req *http.Request, style HeaderStyle, creds Credentials) {
	token := strings.TrimSpace(creds.AccessToken)
	if token == "" {
		return
	}
	switch style {
	case HeaderAnthropicOAuth:
		req.Header.Del("x-api-key")
		req.Header.Del("X-Api-Key")
		req.Header.Set("Authorization", "Bearer "+token)
		existing := strings.TrimSpace(req.Header.Get("anthropic-beta"))
		if existing == "" {
			req.Header.Set("anthropic-beta", "oauth-2025-04-20")
		} else if !strings.Contains(existing, "oauth-2025-04-20") {
			req.Header.Set("anthropic-beta", existing+",oauth-2025-04-20")
		}
	case HeaderBearerStripAPIKey:
		req.Header.Del("x-api-key")
		req.Header.Del("X-Api-Key")
		req.Header.Set("Authorization", "Bearer "+token)
	case HeaderOpenAICodex:
		req.Header.Set("Authorization", "Bearer "+token)
		if creds.AccountID != "" {
			req.Header.Set("chatgpt-account-id", creds.AccountID)
		}
		req.Header.Set("originator", "kudeta")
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
	default:
		if req.Header.Get("x-api-key") != "" {
			req.Header.Set("x-api-key", token)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
}
