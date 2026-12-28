// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	maxOAuthResponseBytes = 1 << 20 // 1 MiB cap on upstream OAuth/OIDC payloads
	defaultHTTPTimeout    = 20 * time.Second
	expirySkew            = 2 * time.Minute
)

// Credentials holds the active OAuth/device-code token set for one connected profile.
// Secrets are encrypted before database persistence and never serialized to browser JSON.
type Credentials struct {
	ProviderID    string            `json:"provider_id"`
	AuthMode      AuthMode          `json:"auth_mode"`
	AccessToken   string            `json:"access_token"`
	RefreshToken  string            `json:"refresh_token,omitempty"`
	ExpiresAt     time.Time         `json:"expires_at,omitempty"`
	AccountID     string            `json:"account_id,omitempty"`
	Email         string            `json:"email,omitempty"`
	EnterpriseURL string            `json:"enterprise_url,omitempty"`
	APIEndpoint   string            `json:"api_endpoint,omitempty"`
	Extra         map[string]string `json:"extra,omitempty"`
}

// NeedsRefresh reports whether creds has an expiry within the refresh skew window.
func (c Credentials) NeedsRefresh(now time.Time) bool {
	if c.ExpiresAt.IsZero() {
		return false
	}
	return !now.Add(expirySkew).Before(c.ExpiresAt)
}

// PendingPKCE holds server-side state for an in-progress PKCE authorization.
type PendingPKCE struct {
	SessionID      string
	ProviderID     string
	AuthorizeURL   string
	RedirectURI    string
	Verifier       string
	State          string
	ClientID       string
	CustomClientID string
	ClientSecret   string
	Domain         string
	Instructions   string
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

// LoopbackTarget returns the loopback listen address and callback path when
// this PKCE session's redirect URI points to an HTTP loopback endpoint.
func (p *PendingPKCE) LoopbackTarget() (listenAddr, callbackPath string, ok bool) {
	if p == nil {
		return "", "", false
	}
	return ParseLoopbackRedirectURI(p.RedirectURI)
}

// PendingDevice holds server-side state for an in-progress device-code login.
type PendingDevice struct {
	SessionID               string
	ProviderID              string
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	IntervalSeconds         int
	ClientID                string
	CustomClientID          string
	Domain                  string
	TokenURL                string
	Instructions            string
	CreatedAt               time.Time
	ExpiresAt               time.Time
}

// DevicePollResult describes one poll iteration of a pending device-code flow.
type DevicePollResult struct {
	Status          string       `json:"status"` // pending | slow_down | completed | expired | denied
	IntervalSeconds int          `json:"interval_seconds,omitempty"`
	Message         string       `json:"message,omitempty"`
	Credentials     *Credentials `json:"-"`
}

// StartOptions customizes provider domain, redirect URI, or client ID overrides.
type StartOptions struct {
	Domain      string // optional self-hosted/enterprise host (e.g. GitHub Enterprise, GitLab)
	RedirectURI string // optional override for PKCE redirect URI
	ClientID    string // optional override for public OAuth client ID
}

func defaultClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: defaultHTTPTimeout}
}

// NormalizeEnterpriseDomain validates an optional enterprise/self-hosted host
// (rejecting schemes, paths, userinfo, and spaces).
func NormalizeEnterpriseDomain(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	trimmed = strings.TrimPrefix(trimmed, "https://")
	trimmed = strings.TrimPrefix(trimmed, "http://")
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" || strings.ContainsAny(trimmed, " /\\@?#") {
		return "", errors.New("enterprise domain must be a bare hostname like github.company.com")
	}
	u, err := url.Parse("https://" + trimmed)
	if err != nil || u.Hostname() == "" || u.Path != "" {
		return "", errors.New("invalid enterprise hostname")
	}
	return strings.ToLower(u.Host), nil
}

func validateHTTPSURL(raw string, allowTestHTTP bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("invalid OAuth endpoint URL")
	}
	if u.Scheme == "https" {
		return nil
	}
	if allowTestHTTP && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1") {
		return nil
	}
	return fmt.Errorf("OAuth endpoint must use HTTPS")
}

// StartPKCE builds an authorization URL and server-side PKCE session.
func StartPKCE(spec ProviderSpec, opts StartOptions) (*PendingPKCE, error) {
	if spec.AuthMode != AuthOAuthPKCE || spec.PKCE == nil {
		return nil, fmt.Errorf("provider %q does not use OAuth PKCE login", spec.ID)
	}
	pk := spec.PKCE
	domain, err := NormalizeEnterpriseDomain(opts.Domain)
	if err != nil {
		return nil, err
	}

	customClientID := strings.TrimSpace(opts.ClientID)
	clientID := customClientID
	if clientID == "" {
		clientID = resolveEnvOrDefault(pk.ClientID, pk.ClientIDEnv)
	}
	clientSecret := resolveEnvOrDefault(pk.ClientSecret, pk.ClientSecretEnv)
	if len(spec.EnvRequired) > 0 && clientID == "" {
		return nil, fmt.Errorf("provider %q requires environment variable %s", spec.ID, strings.Join(spec.EnvRequired, ", "))
	}

	redirectURI := strings.TrimSpace(opts.RedirectURI)
	if redirectURI == "" {
		redirectURI = resolveEnvOrDefault(pk.RedirectURI, pk.RedirectURIEnv)
	}

	authBase := pk.AuthorizeURL
	if spec.ID == "gitlab-duo" && domain != "" {
		authBase = "https://" + domain + "/oauth/authorize"
	}

	var verifier, challenge string
	if pk.UsePKCE {
		verifier, challenge, err = GeneratePKCE()
		if err != nil {
			return nil, err
		}
	}
	var state string
	if pk.UseState {
		state, err = RandomHex(16)
		if err != nil {
			return nil, err
		}
	}
	sessionID, err := RandomHex(16)
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(authBase)
	if err != nil {
		return nil, fmt.Errorf("invalid authorize URL for %s: %w", spec.ID, err)
	}
	q := u.Query()
	if pk.StandardAuthParams {
		q.Set("response_type", "code")
		if clientID != "" {
			q.Set("client_id", clientID)
		}
		if redirectURI != "" {
			q.Set("redirect_uri", redirectURI)
		}
		if len(pk.Scopes) > 0 {
			q.Set("scope", strings.Join(pk.Scopes, " "))
		}
		if pk.UsePKCE {
			q.Set("code_challenge", challenge)
			q.Set("code_challenge_method", "S256")
		}
		if state != "" {
			q.Set("state", state)
		}
		for k, v := range pk.ExtraAuthParams {
			q.Set(k, v)
		}
	} else if pk.CustomTokenStyle == "openrouter" {
		q.Set("callback_url", redirectURI)
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	}
	u.RawQuery = q.Encode()

	now := time.Now().UTC()
	return &PendingPKCE{
		SessionID:      sessionID,
		ProviderID:     spec.ID,
		AuthorizeURL:   u.String(),
		RedirectURI:    redirectURI,
		Verifier:       verifier,
		State:          state,
		ClientID:       clientID,
		CustomClientID: customClientID,
		ClientSecret:   clientSecret,
		Domain:         domain,
		Instructions:   pk.Instructions,
		CreatedAt:      now,
		ExpiresAt:      now.Add(10 * time.Minute),
	}, nil
}

// ExchangePKCE completes a PKCE session using a pasted authorization code or callback URL.
func ExchangePKCE(ctx context.Context, httpClient *http.Client, spec ProviderSpec, sess *PendingPKCE, codeOrURL string) (*Credentials, error) {
	if spec.AuthMode != AuthOAuthPKCE || spec.PKCE == nil {
		return nil, fmt.Errorf("provider %q does not support PKCE exchange", spec.ID)
	}
	if sess == nil || time.Now().UTC().After(sess.ExpiresAt) {
		return nil, errors.New("OAuth sign-in session expired; start a new sign-in")
	}
	code, gotState, err := ParseAuthorizationInput(codeOrURL)
	if err != nil {
		return nil, err
	}
	if err := VerifyState(sess.State, gotState); err != nil {
		return nil, err
	}
	pk := spec.PKCE
	tokenURL := pk.TokenURL
	if spec.ID == "gitlab-duo" && sess.Domain != "" {
		tokenURL = "https://" + sess.Domain + "/oauth/token"
	}
	allowTestHTTP := httpClient != nil
	if err := validateHTTPSURL(tokenURL, allowTestHTTP); err != nil {
		return nil, err
	}

	var payload map[string]any
	switch pk.CustomTokenStyle {
	case "openrouter":
		payload, err = postJSON(ctx, defaultClient(httpClient), tokenURL, map[string]any{
			"code":                  code,
			"code_verifier":         sess.Verifier,
			"code_challenge_method": "S256",
		}, nil)
	case "zai":
		payload, err = postJSON(ctx, defaultClient(httpClient), tokenURL, map[string]any{
			"provider":     "zai",
			"code":         code,
			"redirect_uri": sess.RedirectURI,
			"state":        sess.State,
		}, nil)
	default:
		fields := map[string]string{
			"grant_type": "authorization_code",
			"code":       code,
		}
		if sess.ClientID != "" {
			fields["client_id"] = sess.ClientID
		}
		if sess.ClientSecret != "" {
			fields["client_secret"] = sess.ClientSecret
		}
		if sess.RedirectURI != "" {
			fields["redirect_uri"] = sess.RedirectURI
		}
		if pk.UsePKCE && sess.Verifier != "" {
			fields["code_verifier"] = sess.Verifier
		}
		if pk.TokenBodyJSON {
			if sess.State != "" {
				fields["state"] = sess.State
			}
			bodyMap := make(map[string]any, len(fields))
			for k, v := range fields {
				bodyMap[k] = v
			}
			payload, err = postJSON(ctx, defaultClient(httpClient), tokenURL, bodyMap, nil)
		} else {
			payload, err = postForm(ctx, defaultClient(httpClient), tokenURL, fields, nil)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s token exchange failed: %w", spec.Name, err)
	}

	creds, err := extractCredentials(spec, AuthOAuthPKCE, payload, sess.Domain, nil)
	if err != nil {
		return nil, err
	}
	persistCustomClientID(creds, customPKCEClientID(pk, sess))
	if pk.UserInfoURL != "" && (creds.Email == "" || creds.AccountID == "") {
		enrichUserInfo(ctx, defaultClient(httpClient), pk.UserInfoURL, creds, allowTestHTTP)
	}
	switch pk.PostExchangeStyle {
	case "zai_mint_key":
		if err := mintZaiAPIKey(ctx, defaultClient(httpClient), creds, allowTestHTTP); err != nil {
			return nil, err
		}
	case "google_antigravity":
		if err := provisionGoogleAntigravityProject(ctx, defaultClient(httpClient), creds); err != nil {
			return nil, err
		}
	case "google_gemini_cli":
		if err := provisionGoogleGeminiCLIProject(ctx, defaultClient(httpClient), creds); err != nil {
			return nil, err
		}
	}
	return creds, nil
}

// StartDeviceCode initiates an OAuth 2.0 device authorization flow.
func StartDeviceCode(ctx context.Context, httpClient *http.Client, spec ProviderSpec, opts StartOptions) (*PendingDevice, error) {
	if spec.AuthMode != AuthDeviceCode || spec.Device == nil {
		return nil, fmt.Errorf("provider %q does not use device-code login", spec.ID)
	}
	dev := spec.Device
	domain, err := NormalizeEnterpriseDomain(opts.Domain)
	if err != nil {
		return nil, err
	}
	client := defaultClient(httpClient)
	allowTestHTTP := httpClient != nil

	customClientID := strings.TrimSpace(opts.ClientID)
	clientID := customClientID
	if clientID == "" {
		clientID = dev.ClientID
		if dev.CustomStyle == "github_copilot" && domain != "" && domain != "github.com" && dev.EnterpriseID != "" {
			clientID = dev.EnterpriseID
		}
	}

	deviceURL := dev.DeviceCodeURL
	tokenURL := dev.TokenURL
	verifyFallback := dev.VerificationURL
	if dev.CustomStyle == "github_copilot" && domain != "" {
		deviceURL = "https://" + domain + "/login/device/code"
		tokenURL = "https://" + domain + "/login/oauth/access_token"
		verifyFallback = "https://" + domain + "/login/device"
	}
	if spec.HeaderStyle == HeaderKimiCLI {
		if kimiHost := resolveEnvOrDefault("", []string{"KIMI_CODE_OAUTH_HOST", "KIMI_OAUTH_HOST"}); kimiHost != "" {
			base := strings.TrimRight(kimiHost, "/")
			if !strings.Contains(base, "://") {
				base = "https://" + base
			}
			deviceURL = base + "/api/oauth/device_authorization"
			tokenURL = base + "/api/oauth/token"
		}
	}
	if dev.OIDCDiscovery != "" {
		if discovered, derr := discoverOIDCTokenURL(ctx, client, dev.OIDCDiscovery, dev.AllowedHostHint, allowTestHTTP); derr == nil && discovered != "" {
			tokenURL = discovered
		}
	}
	if err := validateHTTPSURL(deviceURL, allowTestHTTP); err != nil {
		return nil, err
	}
	if err := validateHTTPSURL(tokenURL, allowTestHTTP); err != nil {
		return nil, err
	}

	headers := map[string]string{"Accept": "application/json"}
	for k, v := range dev.ExtraHeaders {
		headers[k] = v
	}
	if spec.HeaderStyle == HeaderKimiCLI {
		for k, v := range kimiDeviceHeaders() {
			headers[k] = v
		}
	}

	var data map[string]any
	if dev.CustomStyle == "openai_codex" {
		data, err = postJSON(ctx, client, deviceURL, map[string]any{"client_id": clientID}, headers)
	} else {
		form := map[string]string{"client_id": clientID}
		if len(dev.Scopes) > 0 {
			form["scope"] = strings.Join(dev.Scopes, " ")
		}
		data, err = postForm(ctx, client, deviceURL, form, headers)
	}
	if err != nil {
		return nil, fmt.Errorf("%s device authorization failed: %w", spec.Name, err)
	}

	deviceCode := firstString(data, "device_code", "device_auth_id")
	userCode := firstString(data, "user_code")
	verifyURI := firstString(data, "verification_uri", "verification_url")
	if verifyURI == "" {
		verifyURI = verifyFallback
	}
	verifyComplete := firstString(data, "verification_uri_complete")
	if deviceCode == "" || userCode == "" {
		return nil, fmt.Errorf("%s returned an incomplete device-code response", spec.Name)
	}

	interval := intFromAny(data["interval"], 5)
	if interval < 2 {
		interval = 5
	}
	expiresIn := intFromAny(data["expires_in"], 600)
	if expiresIn < 60 {
		expiresIn = 600
	}

	sessionID, err := RandomHex(16)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	return &PendingDevice{
		SessionID:               sessionID,
		ProviderID:              spec.ID,
		DeviceCode:              deviceCode,
		UserCode:                userCode,
		VerificationURI:         verifyURI,
		VerificationURIComplete: verifyComplete,
		IntervalSeconds:         interval,
		ClientID:                clientID,
		CustomClientID:          customClientID,
		Domain:                  domain,
		TokenURL:                tokenURL,
		Instructions:            dev.Instructions,
		CreatedAt:               now,
		ExpiresAt:               now.Add(time.Duration(expiresIn) * time.Second),
	}, nil
}

// PollDeviceCode performs one non-blocking poll of the upstream token endpoint.
func PollDeviceCode(ctx context.Context, httpClient *http.Client, spec ProviderSpec, sess *PendingDevice) (DevicePollResult, error) {
	if spec.AuthMode != AuthDeviceCode || spec.Device == nil {
		return DevicePollResult{}, fmt.Errorf("provider %q does not support device-code polling", spec.ID)
	}
	if sess == nil || time.Now().UTC().After(sess.ExpiresAt) {
		return DevicePollResult{Status: "expired", Message: "Device code expired; start a new sign-in."}, nil
	}
	dev := spec.Device
	client := defaultClient(httpClient)
	allowTestHTTP := httpClient != nil

	headers := map[string]string{"Accept": "application/json"}
	for k, v := range dev.ExtraHeaders {
		headers[k] = v
	}
	if spec.HeaderStyle == HeaderKimiCLI {
		for k, v := range kimiDeviceHeaders() {
			headers[k] = v
		}
	}

	if dev.CustomStyle == "openai_codex" {
		return pollOpenAICodexDevice(ctx, client, spec, sess, headers, allowTestHTTP)
	}

	if err := validateHTTPSURL(sess.TokenURL, allowTestHTTP); err != nil {
		return DevicePollResult{}, err
	}
	form := map[string]string{
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		"device_code": sess.DeviceCode,
		"client_id":   sess.ClientID,
	}
	status, rawBody, err := postFormRaw(ctx, client, sess.TokenURL, form, headers)
	if err != nil {
		return DevicePollResult{}, err
	}
	var data map[string]any
	_ = json.Unmarshal(rawBody, &data)
	if oauthErr := strings.ToLower(firstString(data, "error")); oauthErr != "" {
		switch oauthErr {
		case "authorization_pending":
			return DevicePollResult{Status: "pending", IntervalSeconds: sess.IntervalSeconds}, nil
		case "slow_down":
			next := sess.IntervalSeconds + 5
			if v := intFromAny(data["interval"], 0); v > next {
				next = v
			}
			return DevicePollResult{Status: "slow_down", IntervalSeconds: next}, nil
		case "expired_token":
			return DevicePollResult{Status: "expired", Message: "Device code expired; start a new sign-in."}, nil
		case "access_denied":
			return DevicePollResult{Status: "denied", Message: "Authorization was denied."}, nil
		default:
			desc := firstString(data, "error_description")
			if desc != "" {
				return DevicePollResult{}, fmt.Errorf("%s: %s", oauthErr, clipErrText(desc))
			}
			return DevicePollResult{}, fmt.Errorf("%s token poll failed: %s", spec.Name, oauthErr)
		}
	}
	if status < 200 || status >= 300 {
		return DevicePollResult{}, fmt.Errorf("%s token poll failed (HTTP %d)", spec.Name, status)
	}

	creds, err := extractCredentials(spec, AuthDeviceCode, data, sess.Domain, nil)
	if err != nil {
		return DevicePollResult{}, err
	}
	persistCustomClientID(creds, customDeviceClientID(dev, sess))
	if dev.CustomStyle == "github_copilot" {
		// Store long-lived GitHub OAuth token in RefreshToken, and exchange it for
		// the short-lived Copilot bearer token in AccessToken.
		creds.RefreshToken = creds.AccessToken
		if err := exchangeGitHubCopilotToken(ctx, client, creds, allowTestHTTP); err != nil {
			return DevicePollResult{}, err
		}
	} else if dev.CustomStyle == "muse_code" {
		if err := mintMuseCodeAPIKey(ctx, client, creds, allowTestHTTP); err != nil {
			return DevicePollResult{}, err
		}
	}
	if dev.UserInfoURL != "" && (creds.Email == "" || creds.AccountID == "") {
		enrichUserInfo(ctx, client, dev.UserInfoURL, creds, allowTestHTTP)
	}
	return DevicePollResult{Status: "completed", Credentials: creds}, nil
}

func pollOpenAICodexDevice(ctx context.Context, client *http.Client, spec ProviderSpec, sess *PendingDevice, headers map[string]string, allowTestHTTP bool) (DevicePollResult, error) {
	pollURL := "https://auth.openai.com/api/accounts/deviceauth/token"
	if allowTestHTTP && strings.HasPrefix(sess.TokenURL, "http://") {
		u, _ := url.Parse(sess.TokenURL)
		pollURL = u.Scheme + "://" + u.Host + "/api/accounts/deviceauth/token"
	}
	status, rawBody, err := postJSONRaw(ctx, client, pollURL, map[string]any{
		"device_auth_id": sess.DeviceCode,
		"user_code":      sess.UserCode,
	}, headers)
	if err != nil {
		return DevicePollResult{}, err
	}
	if status == http.StatusForbidden || status == http.StatusNotFound {
		return DevicePollResult{Status: "pending", IntervalSeconds: sess.IntervalSeconds}, nil
	}
	if status < 200 || status >= 300 {
		return DevicePollResult{}, fmt.Errorf("OpenAI Codex device poll failed (HTTP %d)", status)
	}
	var pollData map[string]any
	if err := json.Unmarshal(rawBody, &pollData); err != nil {
		return DevicePollResult{}, errors.New("invalid OpenAI Codex device poll JSON")
	}
	authCode := firstString(pollData, "authorization_code")
	codeVerifier := firstString(pollData, "code_verifier")
	if authCode == "" || codeVerifier == "" {
		return DevicePollResult{Status: "pending", IntervalSeconds: sess.IntervalSeconds}, nil
	}
	tokenData, err := postForm(ctx, client, sess.TokenURL, map[string]string{
		"grant_type":    "authorization_code",
		"code":          authCode,
		"redirect_uri":  "https://auth.openai.com/deviceauth/callback",
		"client_id":     sess.ClientID,
		"code_verifier": codeVerifier,
	}, nil)
	if err != nil {
		return DevicePollResult{}, fmt.Errorf("OpenAI Codex device code exchange failed: %w", err)
	}
	creds, err := extractCredentials(spec, AuthDeviceCode, tokenData, sess.Domain, nil)
	if err != nil {
		return DevicePollResult{}, err
	}
	persistCustomClientID(creds, customDeviceClientID(spec.Device, sess))
	return DevicePollResult{Status: "completed", Credentials: creds}, nil
}

// RefreshToken refreshes an existing OAuth/device-code credential.
func RefreshToken(ctx context.Context, httpClient *http.Client, spec ProviderSpec, current Credentials) (*Credentials, error) {
	client := defaultClient(httpClient)
	allowTestHTTP := httpClient != nil

	if spec.Device != nil && spec.Device.CustomStyle == "github_copilot" {
		if strings.TrimSpace(current.RefreshToken) == "" {
			return nil, errors.New("missing GitHub token for Copilot refresh; sign in again")
		}
		updated := current
		if err := exchangeGitHubCopilotToken(ctx, client, &updated, allowTestHTTP); err != nil {
			return nil, err
		}
		return &updated, nil
	}

	if strings.TrimSpace(current.RefreshToken) == "" {
		return nil, fmt.Errorf("provider %q credential has no refresh token", spec.ID)
	}

	var tokenURL, clientID, clientSecret string
	var useJSON bool
	var extraHeaders map[string]string

	switch {
	case spec.PKCE != nil && spec.PKCE.Refreshable:
		tokenURL = spec.PKCE.TokenURL
		if spec.ID == "gitlab-duo" && current.EnterpriseURL != "" {
			tokenURL = "https://" + current.EnterpriseURL + "/oauth/token"
		}
		clientID = resolveEnvOrDefault(spec.PKCE.ClientID, spec.PKCE.ClientIDEnv)
		clientSecret = resolveEnvOrDefault(spec.PKCE.ClientSecret, spec.PKCE.ClientSecretEnv)
		useJSON = spec.PKCE.TokenBodyJSON
		if spec.HeaderStyle == HeaderAnthropicOAuth {
			extraHeaders = map[string]string{
				"anthropic-beta": "oauth-2025-04-20",
				"User-Agent":     "anthropic-sdk-typescript/0.112.1 userOAuthProvider",
			}
		}
	case spec.Device != nil && spec.Device.Refreshable:
		tokenURL = spec.Device.TokenURL
		if spec.Device.OIDCDiscovery != "" {
			if discovered, derr := discoverOIDCTokenURL(ctx, client, spec.Device.OIDCDiscovery, spec.Device.AllowedHostHint, allowTestHTTP); derr == nil && discovered != "" {
				tokenURL = discovered
			}
		}
		clientID = spec.Device.ClientID
		extraHeaders = spec.Device.ExtraHeaders
	default:
		return &current, nil
	}
	if customID := strings.TrimSpace(current.Extra["client_id"]); customID != "" {
		clientID = customID
	}

	if err := validateHTTPSURL(tokenURL, allowTestHTTP); err != nil {
		return nil, err
	}
	headers := map[string]string{"Accept": "application/json"}
	for k, v := range extraHeaders {
		headers[k] = v
	}
	if spec.HeaderStyle == HeaderKimiCLI {
		for k, v := range kimiDeviceHeaders() {
			headers[k] = v
		}
	}

	fields := map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": current.RefreshToken,
	}
	if clientID != "" {
		fields["client_id"] = clientID
	}
	if clientSecret != "" {
		fields["client_secret"] = clientSecret
	}

	var data map[string]any
	var err error
	if useJSON {
		bodyMap := make(map[string]any, len(fields))
		for k, v := range fields {
			bodyMap[k] = v
		}
		data, err = postJSON(ctx, client, tokenURL, bodyMap, headers)
	} else {
		data, err = postForm(ctx, client, tokenURL, fields, headers)
	}
	if err != nil {
		return nil, fmt.Errorf("%s token refresh failed: %w", spec.Name, err)
	}

	updated, err := extractCredentials(spec, current.AuthMode, data, current.EnterpriseURL, &current)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func exchangeGitHubCopilotToken(ctx context.Context, client *http.Client, creds *Credentials, allowTestHTTP bool) error {
	apiBase := "https://api.github.com"
	if creds.EnterpriseURL != "" && creds.EnterpriseURL != "github.com" {
		apiBase = "https://" + creds.EnterpriseURL + "/api/v3"
	}
	if allowTestHTTP && strings.HasPrefix(creds.APIEndpoint, "http://") {
		u, _ := url.Parse(creds.APIEndpoint)
		apiBase = u.Scheme + "://" + u.Host
	}
	endpoint := apiBase + "/copilot_internal/v2/token"
	if err := validateHTTPSURL(endpoint, allowTestHTTP); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+creds.RefreshToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "GitHubCopilotChat/0.26.7")
	req.Header.Set("Editor-Version", "vscode/1.99.0")
	req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.26.7")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub Copilot token exchange failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GitHub Copilot token exchange failed (HTTP %d)", resp.StatusCode)
	}
	var payload struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"`
		Endpoints struct {
			API string `json:"api"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || strings.TrimSpace(payload.Token) == "" {
		return errors.New("GitHub Copilot returned an invalid token payload")
	}
	creds.AccessToken = strings.TrimSpace(payload.Token)
	if payload.ExpiresAt > 0 {
		creds.ExpiresAt = time.Unix(payload.ExpiresAt, 0).UTC()
	} else {
		creds.ExpiresAt = time.Now().UTC().Add(25 * time.Minute)
	}
	if ep := strings.TrimSpace(payload.Endpoints.API); ep != "" {
		creds.APIEndpoint = ep
	}
	return nil
}

func extractCredentials(spec ProviderSpec, mode AuthMode, data map[string]any, domain string, prev *Credentials) (*Credentials, error) {
	accessPath := "access_token"
	refreshPath := "refresh_token"
	noExpiry := false
	if spec.PKCE != nil {
		if spec.PKCE.AccessTokenPath != "" {
			accessPath = spec.PKCE.AccessTokenPath
		}
		if spec.PKCE.RefreshTokenPath != "" {
			refreshPath = spec.PKCE.RefreshTokenPath
		}
		noExpiry = spec.PKCE.NoExpiry
	} else if spec.Device != nil {
		noExpiry = spec.Device.NoExpiry
	}

	access := lookupJSONPath(data, accessPath)
	if access == "" {
		return nil, fmt.Errorf("%s response did not contain %s", spec.Name, accessPath)
	}
	refresh := lookupJSONPath(data, refreshPath)
	if refresh == "" && prev != nil {
		refresh = prev.RefreshToken
	}

	var expiresAt time.Time
	if !noExpiry {
		if sec := intFromAny(data["expires_in"], 0); sec > 0 {
			expiresAt = time.Now().UTC().Add(time.Duration(sec) * time.Second)
		} else if jwtExp := JWTExpiry(access); !jwtExp.IsZero() {
			expiresAt = jwtExp
		}
	}

	accountID := firstString(data, "account_id", "sub")
	email := firstString(data, "email")
	if accountID == "" {
		accountID = lookupJSONPath(data, "account.uuid")
	}
	if accountID == "" {
		accountID = lookupJSONPath(data, "user.id")
	}
	if email == "" {
		email = lookupJSONPath(data, "account.email_address")
	}
	if email == "" {
		email = lookupJSONPath(data, "user.email")
	}
	if email == "" {
		email = lookupJSONPath(data, "data.user.email")
	}
	if accountID == "" {
		accountID = lookupJSONPath(data, "data.user.id")
	}

	if spec.HeaderStyle == HeaderOpenAICodex {
		idTok := firstString(data, "id_token")
		codexAcct, codexEmail := ExtractOpenAICodexIdentity(access, idTok)
		if codexAcct != "" {
			accountID = codexAcct
		}
		if codexEmail != "" {
			email = codexEmail
		}
	} else if accountID == "" || email == "" {
		if claims := DecodeJWTClaims(access); claims != nil {
			if accountID == "" {
				accountID = firstString(claims, "sub", "user_id")
			}
			if email == "" {
				email = firstString(claims, "email")
			}
		}
	}

	if prev != nil {
		if accountID == "" {
			accountID = prev.AccountID
		}
		if email == "" {
			email = prev.Email
		}
	}

	creds := &Credentials{
		ProviderID:    spec.ID,
		AuthMode:      mode,
		AccessToken:   access,
		RefreshToken:  refresh,
		ExpiresAt:     expiresAt,
		AccountID:     accountID,
		Email:         strings.ToLower(strings.TrimSpace(email)),
		EnterpriseURL: domain,
	}
	if prev != nil {
		if prev.APIEndpoint != "" {
			creds.APIEndpoint = prev.APIEndpoint
		}
		if len(prev.Extra) > 0 {
			creds.Extra = make(map[string]string, len(prev.Extra))
			for k, v := range prev.Extra {
				creds.Extra[k] = v
			}
		}
	}
	if spec.HeaderStyle == HeaderOpenAICodex {
		if residency := ExtractOpenAICodexResidency(access); residency != "" {
			if creds.Extra == nil {
				creds.Extra = map[string]string{}
			}
			creds.Extra["residency"] = residency
		}
	}
	return creds, nil
}

func persistCustomClientID(creds *Credentials, customID string) {
	id := strings.TrimSpace(customID)
	if creds == nil || id == "" {
		return
	}
	if creds.Extra == nil {
		creds.Extra = map[string]string{}
	}
	creds.Extra["client_id"] = id
}

func customPKCEClientID(pk *PKCESpec, sess *PendingPKCE) string {
	if sess == nil {
		return ""
	}
	if id := strings.TrimSpace(sess.CustomClientID); id != "" {
		return id
	}
	if pk == nil {
		return ""
	}
	id := strings.TrimSpace(sess.ClientID)
	if id != "" && id != resolveEnvOrDefault(pk.ClientID, pk.ClientIDEnv) {
		return id
	}
	return ""
}

func customDeviceClientID(dev *DeviceSpec, sess *PendingDevice) string {
	if sess == nil {
		return ""
	}
	if id := strings.TrimSpace(sess.CustomClientID); id != "" {
		return id
	}
	if dev == nil {
		return ""
	}
	id := strings.TrimSpace(sess.ClientID)
	if id != "" && id != dev.ClientID && id != dev.EnterpriseID {
		return id
	}
	return ""
}

func discoverOIDCTokenURL(ctx context.Context, client *http.Client, discoveryURL, allowedHostSuffix string, allowTestHTTP bool) (string, error) {
	if err := validateHTTPSURL(discoveryURL, allowTestHTTP); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OIDC discovery HTTP %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	var doc struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	if json.Unmarshal(raw, &doc) != nil || strings.TrimSpace(doc.TokenEndpoint) == "" {
		return "", errors.New("missing token_endpoint in OIDC discovery")
	}
	tokURL := strings.TrimSpace(doc.TokenEndpoint)
	if err := validateHTTPSURL(tokURL, allowTestHTTP); err != nil {
		return "", err
	}
	if allowedHostSuffix != "" {
		u, err := url.Parse(tokURL)
		if err != nil {
			return "", err
		}
		host := strings.ToLower(u.Hostname())
		suffix := strings.ToLower(strings.TrimPrefix(allowedHostSuffix, "."))
		if host != suffix && !strings.HasSuffix(host, "."+suffix) {
			return "", fmt.Errorf("OIDC token_endpoint host %q rejected", host)
		}
	}
	return tokURL, nil
}

func enrichUserInfo(ctx context.Context, client *http.Client, infoURL string, creds *Credentials, allowTestHTTP bool) {
	if validateHTTPSURL(infoURL, allowTestHTTP) != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, infoURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+creds.AccessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	var info map[string]any
	if json.Unmarshal(raw, &info) != nil {
		return
	}
	if creds.Email == "" {
		creds.Email = strings.ToLower(firstString(info, "email"))
	}
	if creds.AccountID == "" {
		creds.AccountID = firstString(info, "sub", "id")
	}
}

func postForm(ctx context.Context, client *http.Client, endpoint string, fields, headers map[string]string) (map[string]any, error) {
	status, raw, err := postFormRaw(ctx, client, endpoint, fields, headers)
	if err != nil {
		return nil, err
	}
	return decodeOAuthJSON(status, raw)
}

func postFormRaw(ctx context.Context, client *http.Client, endpoint string, fields, headers map[string]string) (int, []byte, error) {
	vals := url.Values{}
	for k, v := range fields {
		vals.Set(k, v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(vals.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	return resp.StatusCode, raw, err
}

func postJSON(ctx context.Context, client *http.Client, endpoint string, body map[string]any, headers map[string]string) (map[string]any, error) {
	status, raw, err := postJSONRaw(ctx, client, endpoint, body, headers)
	if err != nil {
		return nil, err
	}
	return decodeOAuthJSON(status, raw)
}

func postJSONRaw(ctx context.Context, client *http.Client, endpoint string, body map[string]any, headers map[string]string) (int, []byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	return resp.StatusCode, raw, err
}

func decodeOAuthJSON(status int, raw []byte) (map[string]any, error) {
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	if status < 200 || status >= 300 {
		code := firstString(data, "error")
		desc := firstString(data, "error_description", "message")
		if code != "" && desc != "" {
			return nil, fmt.Errorf("HTTP %d (%s: %s)", status, clipErrText(code), clipErrText(desc))
		}
		if code != "" {
			return nil, fmt.Errorf("HTTP %d (%s)", status, clipErrText(code))
		}
		return nil, fmt.Errorf("HTTP %d", status)
	}
	if data == nil {
		return nil, errors.New("provider returned non-JSON token response")
	}
	return data, nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func intFromAny(v any, fallback int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return fallback
	}
}

func clipErrText(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}

var (
	kimiDeviceIDOnce sync.Once
	kimiDeviceIDVal  string
)

func kimiProcessDeviceID() string {
	kimiDeviceIDOnce.Do(func() {
		id, err := RandomHex(16)
		if err != nil || id == "" {
			kimiDeviceIDVal = "kudeta-device-id"
			return
		}
		kimiDeviceIDVal = id
	})
	return kimiDeviceIDVal
}

func sanitizeASCIIHeader(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= 0x20 && r <= 0x7E {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return fallback
	}
	return out
}

func kimiDeviceHeaders() map[string]string {
	hostname, _ := os.Hostname()
	osLabel := runtime.GOOS
	switch osLabel {
	case "darwin":
		osLabel = "macOS"
	case "windows":
		osLabel = "Windows"
	case "linux":
		osLabel = "Linux"
	}
	archLabel := runtime.GOARCH
	if archLabel == "amd64" {
		archLabel = "x64"
	}
	return map[string]string{
		"User-Agent":         "KimiCLI/1.0.0",
		"X-Msh-Platform":     "kimi_cli",
		"X-Msh-Version":      "1.0.0",
		"X-Msh-Device-Name":  sanitizeASCIIHeader(hostname, "unknown"),
		"X-Msh-Device-Model": sanitizeASCIIHeader(osLabel+" "+archLabel, "unknown"),
		"X-Msh-Os-Version":   sanitizeASCIIHeader(osLabel, "unknown"),
		"X-Msh-Device-Id":    kimiProcessDeviceID(),
	}
}

// mintZaiAPIKey performs Z.AI's post-exchange business login and durable key
// provisioning sequence so the stored credential works on Z.AI inference routes.
func mintZaiAPIKey(ctx context.Context, client *http.Client, creds *Credentials, allowTestHTTP bool) error {
	bizBase := strings.TrimRight(resolveEnvOrDefault("https://api.z.ai", []string{"ZAI_BIZ_BASE"}), "/")
	bizLoginURL := resolveEnvOrDefault(bizBase+"/api/auth/z/login", []string{"ZAI_BUSINESS_LOGIN_URL"})
	if err := validateHTTPSURL(bizBase, allowTestHTTP); err != nil {
		return err
	}
	if err := validateHTTPSURL(bizLoginURL, allowTestHTTP); err != nil {
		return err
	}

	unwrap := func(raw []byte, op string) (any, error) {
		var top any
		if err := json.Unmarshal(raw, &top); err != nil {
			return nil, fmt.Errorf("Z.AI %s returned invalid JSON", op)
		}
		obj, ok := top.(map[string]any)
		if !ok {
			return top, nil
		}
		_, hasCode := obj["code"]
		_, hasSuccess := obj["success"]
		if !hasCode && !hasSuccess {
			return obj, nil
		}
		if s, ok := obj["success"].(bool); ok && !s {
			msg := firstString(obj, "msg", "message")
			if msg == "" {
				msg = fmt.Sprintf("code %v", obj["code"])
			}
			return nil, fmt.Errorf("Z.AI %s failed: %s", op, clipErrText(msg))
		}
		if hasCode && obj["code"] != nil {
			codeStr := strings.TrimSpace(fmt.Sprintf("%v", obj["code"]))
			if codeStr != "0" && codeStr != "200" {
				msg := firstString(obj, "msg", "message")
				if msg == "" {
					msg = "code " + codeStr
				}
				return nil, fmt.Errorf("Z.AI %s failed: %s", op, clipErrText(msg))
			}
		}
		if d, exists := obj["data"]; exists {
			return d, nil
		}
		return obj, nil
	}

	loginStatus, loginRaw, err := postJSONRaw(ctx, client, bizLoginURL, map[string]any{"token": creds.AccessToken}, nil)
	if err != nil {
		return fmt.Errorf("Z.AI business login failed: %w", err)
	}
	if loginStatus < 200 || loginStatus >= 300 {
		return fmt.Errorf("Z.AI business login failed (HTTP %d)", loginStatus)
	}
	loginData, err := unwrap(loginRaw, "business login")
	if err != nil {
		return err
	}
	loginMap, _ := loginData.(map[string]any)
	bizToken := firstString(loginMap, "access_token", "accessToken")
	if bizToken == "" {
		return errors.New("Z.AI business login returned no access token")
	}

	authHdr := map[string]string{"Authorization": "Bearer " + bizToken}
	getBiz := func(endpoint, op string) (any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		for k, v := range authHdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("Z.AI %s failed: %w", op, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("Z.AI %s failed (HTTP %d)", op, resp.StatusCode)
		}
		return unwrap(raw, op)
	}

	customerAny, err := getBiz(bizBase+"/api/biz/customer/getCustomerInfo", "customer lookup")
	if err != nil {
		return err
	}
	customerMap, _ := customerAny.(map[string]any)
	orgs, _ := customerMap["organizations"].([]any)
	var chosenOrg map[string]any
	for _, rawOrg := range orgs {
		org, ok := rawOrg.(map[string]any)
		if !ok {
			continue
		}
		if chosenOrg == nil {
			chosenOrg = org
		}
		if isDef, _ := org["isDefault"].(bool); isDef {
			chosenOrg = org
			break
		}
	}
	var chosenProj map[string]any
	if chosenOrg != nil {
		projs, _ := chosenOrg["projects"].([]any)
		for _, rawProj := range projs {
			proj, ok := rawProj.(map[string]any)
			if !ok {
				continue
			}
			if chosenProj == nil {
				chosenProj = proj
			}
			if isDef, _ := proj["isDefault"].(bool); isDef {
				chosenProj = proj
				break
			}
		}
	}
	orgID := firstString(chosenOrg, "organizationId")
	projID := firstString(chosenProj, "projectId")
	if orgID == "" || projID == "" {
		return errors.New("Z.AI key provisioning failed: no default organization or project found on account")
	}

	const keyName = "kudeta"
	keysURL := fmt.Sprintf("%s/api/biz/v1/organization/%s/projects/%s/api_keys", bizBase, url.PathEscape(orgID), url.PathEscape(projID))
	listAny, err := getBiz(keysURL, "api key list")
	if err != nil {
		return err
	}
	var entries []map[string]any
	switch v := listAny.(type) {
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				entries = append(entries, m)
			}
		}
	case map[string]any:
		for _, field := range []string{"list", "keys", "apiKeys", "records"} {
			if arr, ok := v[field].([]any); ok {
				for _, item := range arr {
					if m, ok := item.(map[string]any); ok {
						entries = append(entries, m)
					}
				}
				break
			}
		}
	}

	var keyRecord map[string]any
	for _, item := range entries {
		if firstString(item, "name") == keyName {
			keyRecord = item
			break
		}
	}
	if keyRecord == nil {
		createStatus, createRaw, err := postJSONRaw(ctx, client, keysURL, map[string]any{"name": keyName}, authHdr)
		if err != nil {
			return fmt.Errorf("Z.AI api key create failed: %w", err)
		}
		if createStatus < 200 || createStatus >= 300 {
			return fmt.Errorf("Z.AI api key create failed (HTTP %d)", createStatus)
		}
		createdAny, err := unwrap(createRaw, "api key create")
		if err != nil {
			return err
		}
		keyRecord, _ = createdAny.(map[string]any)
	}
	apiKey := firstString(keyRecord, "apiKey")
	if apiKey == "" {
		return errors.New("Z.AI key provisioning returned no apiKey")
	}

	copyAny, err := getBiz(keysURL+"/copy/"+url.PathEscape(apiKey), "api key copy")
	if err != nil {
		return err
	}
	copyMap, _ := copyAny.(map[string]any)
	secretKey := firstString(copyMap, "secretKey")
	if secretKey == "" {
		return errors.New("Z.AI key provisioning returned no secretKey")
	}

	if creds.Extra == nil {
		creds.Extra = map[string]string{}
	}
	creds.Extra["oauth_access_token"] = creds.AccessToken
	creds.AccessToken = apiKey + "." + secretKey
	return nil
}

// mintMuseCodeAPIKey exchanges Meta's OIDC device access token for the
// subscription Model API key required by api.meta.ai.
func mintMuseCodeAPIKey(ctx context.Context, client *http.Client, creds *Credentials, allowTestHTTP bool) error {
	endpoint := resolveEnvOrDefault("https://api.meta.ai/muse-code/key", []string{"KUDETA_MUSE_CODE_KEY_URL"})
	if err := validateHTTPSURL(endpoint, allowTestHTTP); err != nil {
		return err
	}
	status, raw, err := postJSONRaw(ctx, client, endpoint, map[string]any{"onboard": true}, map[string]string{
		"Authorization": "Bearer " + creds.AccessToken,
		"x-api-version": "1.0.0",
	})
	if err != nil {
		return fmt.Errorf("Muse Code key exchange failed: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Muse Code key exchange failed (HTTP %d): %s", status, clipErrText(string(raw)))
	}
	var payload struct {
		APIKey                  string `json:"api_key"`
		RequirePayment          bool   `json:"require_payment"`
		ActionURL               string `json:"action_url"`
		RequirePaymentActionURL string `json:"require_payment_action_url"`
		UserEmail               string `json:"user_email"`
		UserID                  string `json:"user_id"`
		IsSubsActive            *bool  `json:"is_subs_active"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return errors.New("Muse Code key exchange returned invalid JSON")
	}
	if payload.IsSubsActive != nil && !*payload.IsSubsActive {
		return errors.New("Muse Code subscription is inactive")
	}
	apiKey := strings.TrimSpace(payload.APIKey)
	if apiKey == "" {
		actionURL := strings.TrimSpace(payload.ActionURL)
		if actionURL == "" {
			actionURL = strings.TrimSpace(payload.RequirePaymentActionURL)
		}
		if payload.RequirePayment || actionURL != "" {
			if actionURL != "" {
				return fmt.Errorf("Muse Code subscription is required: %s", actionURL)
			}
			return errors.New("Muse Code subscription is required")
		}
		return errors.New("Muse Code key response did not contain api_key")
	}
	if creds.Extra == nil {
		creds.Extra = map[string]string{}
	}
	creds.Extra["oauth_access_token"] = creds.AccessToken
	creds.AccessToken = apiKey
	if email := strings.ToLower(strings.TrimSpace(payload.UserEmail)); email != "" {
		creds.Email = email
	}
	if uid := strings.TrimSpace(payload.UserID); uid != "" {
		creds.AccountID = uid
	} else if creds.AccountID == "" && creds.Email != "" {
		creds.AccountID = creds.Email
	}
	return nil
}
