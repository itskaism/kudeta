// SPDX-License-Identifier: AGPL-3.0-or-later
// Package llmauth implements multi-provider LLM authentication: a complete
// catalog of provider presets, native OAuth 2.0 PKCE and Device-Code login
// flows, encrypted-store-backed single-flight token refresh, and per-provider
// wire header injection.
package llmauth

import (
	"os"
	"sort"
	"strings"
)

// AuthMode identifies how a provider authenticates.
type AuthMode string

const (
	AuthAPIKey        AuthMode = "api_key"
	AuthOAuthPKCE     AuthMode = "oauth_pkce"
	AuthDeviceCode    AuthMode = "device_code"
	AuthLocalKeyless  AuthMode = "local"
	AuthGatewayBridge AuthMode = "gateway_bridge"
)

// HeaderStyle selects how the active credential is attached on the wire.
type HeaderStyle string

const (
	HeaderStandard          HeaderStyle = ""                   // use SDK default (x-api-key for anthropic, Bearer for openai)
	HeaderAnthropicOAuth    HeaderStyle = "anthropic_oauth"    // Bearer + Claude Code OAuth headers and system prefix
	HeaderBearerStripAPIKey HeaderStyle = "bearer_strip_key"   // Bearer, strip x-api-key (Anthropic proxy gateways)
	HeaderOpenAICodex       HeaderStyle = "openai_codex"       // Bearer + Codex headers + Responses body/models shaper
	HeaderGitHubCopilot     HeaderStyle = "github_copilot"     // Bearer (exchanged Copilot token) + Copilot headers
	HeaderKimiCLI           HeaderStyle = "kimi_cli"           // Bearer + X-Msh-Platform / device headers
	HeaderXAIOAuth          HeaderStyle = "xai_oauth"          // Bearer + x-grok-conv-id + non-effort SKU body shaper
	HeaderGoogleAntigravity HeaderStyle = "google_antigravity" // OAuth + Cloud Code Assist wire translation (Antigravity)
	HeaderGoogleGeminiCLI   HeaderStyle = "google_gemini_cli"  // OAuth + Cloud Code Assist wire translation (Gemini CLI)
)

// PKCESpec configures an OAuth 2.0 authorization-code (+ optional PKCE) login.
type PKCESpec struct {
	AuthorizeURL       string
	TokenURL           string
	UserInfoURL        string
	ClientID           string
	ClientIDEnv        []string
	ClientSecret       string   // public desktop installed-app client secret when required by the IdP
	ClientSecretEnv    []string // optional env override for client secret
	RedirectURI        string
	RedirectURIEnv     []string
	Scopes             []string
	UsePKCE            bool
	UseState           bool
	TokenBodyJSON      bool
	StandardAuthParams bool
	ExtraAuthParams    map[string]string
	// CustomTokenStyle handles provider-specific non-RFC token exchanges:
	// "" = standard OAuth2 authorization_code, "openrouter" = OpenRouter /auth/keys,
	// "zai" = Z.AI json code exchange.
	CustomTokenStyle string
	// PostExchangeStyle runs provider-specific post-exchange provisioning:
	// "zai_mint_key", "google_antigravity", "google_gemini_cli".
	PostExchangeStyle string
	AccessTokenPath   string // dot-path; default "access_token"
	RefreshTokenPath  string // dot-path; default "refresh_token"
	NoExpiry          bool
	Refreshable       bool
	Instructions      string
}

// DeviceSpec configures an OAuth 2.0 device-code authorization flow.
type DeviceSpec struct {
	DeviceCodeURL   string
	TokenURL        string
	OIDCDiscovery   string // optional HTTPS OIDC discovery URL (e.g. xAI)
	AllowedHostHint string // suffix enforced on discovered token endpoint (e.g. ".x.ai")
	VerificationURL string // fallback display URL when endpoint omits verification_uri
	UserInfoURL     string
	ClientID        string
	EnterpriseID    string // optional Enterprise client ID (GitHub Copilot Enterprise)
	Scopes          []string
	ExtraHeaders    map[string]string
	// CustomStyle handles provider-specific device flows:
	// "" = RFC 8628 standard, "github_copilot" = GitHub device + Copilot bearer exchange,
	// "openai_codex" = ChatGPT deviceauth/usercode + deviceauth/token -> oauth/token,
	// "muse_code" = Meta OIDC device + POST api.meta.ai/muse-code/key API-key minting.
	CustomStyle  string
	Refreshable  bool
	NoExpiry     bool
	Instructions string
}

// ProviderSpec describes one selectable LLM provider in KUDETA.
type ProviderSpec struct {
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	Category      string      `json:"category"` // oauth | device | api_key | local | bridge
	AuthMode      AuthMode    `json:"auth_mode"`
	Format        string      `json:"format"` // anthropic | openai | openai-responses | ollama
	BaseURL       string      `json:"base_url"`
	DefaultModel  string      `json:"default_model"`
	SampleModels  []string    `json:"sample_models,omitempty"`
	HeaderStyle   HeaderStyle `json:"-"`
	SupportsDomain         bool        `json:"supports_domain,omitempty"`         // e.g. GitHub Enterprise / GitLab self-hosted
	EnvRequired            []string    `json:"env_required,omitempty"`            // e.g. BYO OAuth client envs
	RecommendedAlternative string      `json:"recommended_alternative,omitempty"` // headless/device fallback when loopback is unreachable
	KeyURL                 string      `json:"key_url,omitempty"`
	KeyHint                string      `json:"key_hint,omitempty"`
	Description            string      `json:"description,omitempty"`
	PKCE                   *PKCESpec   `json:"-"`
	Device                 *DeviceSpec `json:"-"`
}

// PublicProviderInfo is the JSON-safe projection served by GET /api/llm/providers.
type PublicProviderInfo struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Category               string   `json:"category"`
	AuthMode               AuthMode `json:"auth_mode"`
	Format                 string   `json:"format"`
	BaseURL                string   `json:"base_url"`
	DefaultModel           string   `json:"default_model"`
	SampleModels           []string `json:"sample_models,omitempty"`
	SupportsDomain         bool     `json:"supports_domain,omitempty"`
	EnvRequired            []string `json:"env_required,omitempty"`
	EnvConfigured          bool     `json:"env_configured"`
	RecommendedAlternative string   `json:"recommended_alternative,omitempty"`
	LoopbackBlocked        bool     `json:"loopback_blocked,omitempty"`
	KeyURL                 string   `json:"key_url,omitempty"`
	KeyHint                string   `json:"key_hint,omitempty"`
	Description            string   `json:"description,omitempty"`
	Refreshable            bool     `json:"refreshable"`
}

// PublicInfo projects a ProviderSpec for the UI, checking whether any required
// BYO OAuth env vars are currently populated (without exposing their values).
func (p ProviderSpec) PublicInfo() PublicProviderInfo {
	configured := true
	for _, envName := range p.EnvRequired {
		if strings.TrimSpace(os.Getenv(envName)) == "" {
			configured = false
			break
		}
	}
	refreshable := (p.PKCE != nil && p.PKCE.Refreshable) || (p.Device != nil && p.Device.Refreshable)
	return PublicProviderInfo{
		ID:                     p.ID,
		Name:                   p.Name,
		Category:               p.Category,
		AuthMode:               p.AuthMode,
		Format:                 p.Format,
		BaseURL:                p.BaseURL,
		DefaultModel:           p.DefaultModel,
		SampleModels:           append([]string(nil), p.SampleModels...),
		SupportsDomain:         p.SupportsDomain,
		EnvRequired:            append([]string(nil), p.EnvRequired...),
		EnvConfigured:          configured,
		RecommendedAlternative: p.RecommendedAlternative,
		KeyURL:                 p.KeyURL,
		KeyHint:                p.KeyHint,
		Description:            p.Description,
		Refreshable:            refreshable,
	}
}

func resolveEnvOrDefault(defaultVal string, envs []string) string {
	for _, name := range envs {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return defaultVal
}

var catalogList = buildCatalog()
var catalogIndex = func() map[string]ProviderSpec {
	m := make(map[string]ProviderSpec, len(catalogList))
	for _, p := range catalogList {
		m[p.ID] = p
	}
	return m
}()

// Catalog returns all registered providers in stable display order.
func Catalog() []ProviderSpec {
	out := make([]ProviderSpec, len(catalogList))
	copy(out, catalogList)
	return out
}

// PublicCatalog returns JSON-safe provider descriptors for the console UI.
func PublicCatalog() []PublicProviderInfo {
	out := make([]PublicProviderInfo, len(catalogList))
	for i, p := range catalogList {
		out[i] = p.PublicInfo()
	}
	return out
}

// Lookup finds a provider specification by canonical ID.
func Lookup(id string) (ProviderSpec, bool) {
	p, ok := catalogIndex[strings.ToLower(strings.TrimSpace(id))]
	return p, ok
}

// ProviderIDs returns sorted canonical provider IDs.
func ProviderIDs() []string {
	ids := make([]string, 0, len(catalogIndex))
	for id := range catalogIndex {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func apiPreset(id, name, format, baseURL, defaultModel, keyURL, keyHint string, samples ...string) ProviderSpec {
	if len(samples) == 0 && defaultModel != "" {
		samples = []string{defaultModel}
	}
	return ProviderSpec{
		ID:           id,
		Name:         name,
		Category:     "api_key",
		AuthMode:     AuthAPIKey,
		Format:       format,
		BaseURL:      baseURL,
		DefaultModel: defaultModel,
		SampleModels: samples,
		KeyURL:       keyURL,
		KeyHint:      keyHint,
	}
}

func localPreset(id, name, format, baseURL, defaultModel, desc string) ProviderSpec {
	return ProviderSpec{
		ID:           id,
		Name:         name,
		Category:     "local",
		AuthMode:     AuthLocalKeyless,
		Format:       format,
		BaseURL:      baseURL,
		DefaultModel: defaultModel,
		Description:  desc,
	}
}

func bridgePreset(id, name, format, defaultURL, defaultModel, desc string) ProviderSpec {
	return ProviderSpec{
		ID:           id,
		Name:         name,
		Category:     "bridge",
		AuthMode:     AuthGatewayBridge,
		Format:       format,
		BaseURL:      defaultURL,
		DefaultModel: defaultModel,
		Description:  desc,
	}
}

func resolveCodexOriginator() string {
	if v := strings.TrimSpace(os.Getenv("KUDETA_CODEX_ORIGINATOR")); v != "" {
		return v
	}
	return "omp"
}

func buildCatalog() []ProviderSpec {
	const anthropicClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	const codexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	const kimiClientID = "17e5f671-d194-4dfb-9706-5516cb48c098"

	return []ProviderSpec{
		// ---- OAuth 2.0 PKCE Subscription & Provider Logins ----
		{
			ID:           "anthropic",
			Name:         "Anthropic (Claude Pro/Max)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "anthropic",
			BaseURL:      "https://api.anthropic.com",
			DefaultModel: "claude-sonnet-4-6",
			SampleModels: []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-sonnet-4-5", "claude-haiku-4-5"},
			HeaderStyle:  HeaderAnthropicOAuth,
			Description:  "Sign in with your Claude Pro/Max subscription using OAuth 2.0 PKCE and Claude Code wire compatibility.",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://claude.ai/oauth/authorize",
				TokenURL:           "https://api.anthropic.com/v1/oauth/token",
				ClientID:           anthropicClientID,
				RedirectURI:        "https://console.anthropic.com/oauth/code/callback",
				RedirectURIEnv:     []string{"ANTHROPIC_OAUTH_REDIRECT_URI"},
				Scopes:             []string{"org:create_api_key", "user:profile", "user:inference", "user:sessions:claude_code", "user:mcp_servers", "user:file_upload"},
				UsePKCE:            true,
				UseState:           true,
				TokenBodyJSON:      true,
				StandardAuthParams: true,
				ExtraAuthParams:    map[string]string{"code": "true"},
				Refreshable:        true,
				Instructions:       "Open the authorization URL in your browser, approve access, then paste the displayed authorization code (or full callback URL) below.",
			},
		},
		{
			ID:           "anthropic-long-lived",
			Name:         "Anthropic (Claude Pro/Max · 1-year token)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "anthropic",
			BaseURL:      "https://api.anthropic.com",
			DefaultModel: "claude-sonnet-4-6",
			SampleModels: []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-sonnet-4-5", "claude-haiku-4-5"},
			HeaderStyle:  HeaderAnthropicOAuth,
			Description:  "Long-lived OAuth 2.0 PKCE token for Claude Pro/Max accounts.",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://claude.ai/oauth/authorize",
				TokenURL:           "https://api.anthropic.com/v1/oauth/token",
				ClientID:           anthropicClientID,
				RedirectURI:        "https://console.anthropic.com/oauth/code/callback",
				RedirectURIEnv:     []string{"ANTHROPIC_OAUTH_REDIRECT_URI"},
				Scopes:             []string{"user:inference"},
				UsePKCE:            true,
				UseState:           true,
				TokenBodyJSON:      true,
				StandardAuthParams: true,
				ExtraAuthParams:    map[string]string{"code": "true"},
				Refreshable:        true,
				Instructions:       "Open the authorization URL in your browser, approve access, then paste the displayed code or callback URL.",
			},
		},
		{
			ID:                     "openai-codex",
			Name:                   "ChatGPT Plus/Pro (Codex Subscription)",
			Category:               "oauth",
			AuthMode:               AuthOAuthPKCE,
			Format:                 "openai-responses",
			BaseURL:                "https://chatgpt.com/backend-api/codex",
			DefaultModel:           "gpt-5.4",
			SampleModels:           []string{"gpt-5.4", "gpt-5.3-codex", "gpt-5.2-codex", "gpt-5.1-codex-mini"},
			HeaderStyle:            HeaderOpenAICodex,
			RecommendedAlternative: "openai-codex-device",
			Description:            "Sign in with ChatGPT Plus/Pro via OAuth 2.0 PKCE and auto-refresh. In Docker, use Device Code if localhost:1455 cannot be reached automatically.",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://auth.openai.com/oauth/authorize",
				TokenURL:           "https://auth.openai.com/oauth/token",
				ClientID:           codexClientID,
				RedirectURI:        "http://localhost:1455/auth/callback",
				Scopes:             []string{"openid", "profile", "email", "offline_access", "api.connectors.read", "api.connectors.invoke"},
				UsePKCE:            true,
				UseState:           true,
				StandardAuthParams: true,
				ExtraAuthParams: map[string]string{
					"id_token_add_organizations": "true",
					"codex_cli_simplified_flow":  "true",
					"originator":                 resolveCodexOriginator(),
				},
				Refreshable:  true,
				Instructions: "Complete OpenAI login in your browser. If the browser shows connection refused on localhost:1455, copy the full http://localhost:1455/auth/callback?... URL from your address bar and paste it below.",
			},
		},
		{
			ID:           "google-antigravity",
			Name:         "Antigravity (Gemini 3, Claude, GPT-OSS)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "openai",
			BaseURL:      "https://daily-cloudcode-pa.googleapis.com",
			DefaultModel: "gemini-3.1-pro",
			SampleModels: []string{"gemini-3.1-pro", "gemini-3-flash-agent", "claude-sonnet-4-6", "claude-opus-4-6-thinking"},
			HeaderStyle:  HeaderGoogleAntigravity,
			EnvRequired:  []string{"KUDETA_ANTIGRAVITY_CLIENT_ID", "KUDETA_ANTIGRAVITY_CLIENT_SECRET"},
			Description:  "Native Google OAuth 2.0 PKCE + Cloud Code Assist project onboarding and wire translation for Antigravity (configure KUDETA_ANTIGRAVITY_CLIENT_ID and KUDETA_ANTIGRAVITY_CLIENT_SECRET in server env, or use OMP Auth Gateway).",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:           "https://oauth2.googleapis.com/token",
				UserInfoURL:        "https://www.googleapis.com/oauth2/v1/userinfo?alt=json",
				ClientIDEnv:        []string{"KUDETA_ANTIGRAVITY_CLIENT_ID"},
				ClientSecretEnv:    []string{"KUDETA_ANTIGRAVITY_CLIENT_SECRET"},
				RedirectURI:        "http://127.0.0.1:51121/oauth-callback",
				RedirectURIEnv:     []string{"KUDETA_ANTIGRAVITY_REDIRECT_URI"},
				Scopes:             []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile", "https://www.googleapis.com/auth/cclog", "https://www.googleapis.com/auth/experimentsandconfigs"},
				UsePKCE:            true,
				UseState:           true,
				StandardAuthParams: true,
				ExtraAuthParams:    map[string]string{"access_type": "offline", "prompt": "consent"},
				PostExchangeStyle:  "google_antigravity",
				Refreshable:        true,
				Instructions:       "Sign in with your Google account. If running in Docker or remotely, copy the full http://127.0.0.1:51121/oauth-callback?... URL from your browser address bar and paste it below.",
			},
		},
		{
			ID:           "google-gemini-cli",
			Name:         "Google Cloud Code Assist (Gemini CLI)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "openai",
			BaseURL:      "https://cloudcode-pa.googleapis.com",
			DefaultModel: "gemini-3.1-pro-preview",
			SampleModels: []string{"gemini-3.1-pro-preview", "gemini-2.5-pro", "gemini-2.5-flash"},
			HeaderStyle:  HeaderGoogleGeminiCLI,
			EnvRequired:  []string{"KUDETA_GEMINI_CLI_CLIENT_ID", "KUDETA_GEMINI_CLI_CLIENT_SECRET"},
			Description:  "Native Google OAuth 2.0 PKCE + Cloud Code Assist project onboarding and wire translation for Gemini CLI (configure KUDETA_GEMINI_CLI_CLIENT_ID and KUDETA_GEMINI_CLI_CLIENT_SECRET in server env, or use OMP Auth Gateway).",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:           "https://oauth2.googleapis.com/token",
				UserInfoURL:        "https://www.googleapis.com/oauth2/v1/userinfo?alt=json",
				ClientIDEnv:        []string{"KUDETA_GEMINI_CLI_CLIENT_ID"},
				ClientSecretEnv:    []string{"KUDETA_GEMINI_CLI_CLIENT_SECRET"},
				RedirectURI:        "http://127.0.0.1:8085/oauth2callback",
				RedirectURIEnv:     []string{"KUDETA_GEMINI_CLI_REDIRECT_URI"},
				Scopes:             []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile"},
				UsePKCE:            true,
				UseState:           true,
				StandardAuthParams: true,
				ExtraAuthParams:    map[string]string{"access_type": "offline", "prompt": "consent"},
				PostExchangeStyle:  "google_gemini_cli",
				Refreshable:        true,
				Instructions:       "Sign in with your Google account. If running in Docker or remotely, copy the full http://127.0.0.1:8085/oauth2callback?... URL from your browser address bar and paste it below.",
			},
		},
		{
			ID:           "openrouter",
			Name:         "OpenRouter (OAuth PKCE)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "openai",
			BaseURL:      "https://openrouter.ai/api/v1",
			DefaultModel: "anthropic/claude-sonnet-4.5",
			SampleModels: []string{"anthropic/claude-sonnet-4.5", "openai/gpt-5", "deepseek/deepseek-chat"},
			Description:  "Sign in with OpenRouter OAuth PKCE to mint and store an API key automatically.",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://openrouter.ai/auth",
				TokenURL:           "https://openrouter.ai/api/v1/auth/keys",
				RedirectURI:        "http://localhost:54549/callback",
				UsePKCE:            true,
				UseState:           false,
				TokenBodyJSON:      true,
				StandardAuthParams: false,
				CustomTokenStyle:   "openrouter",
				AccessTokenPath:    "key",
				NoExpiry:           true,
				Refreshable:        false,
				Instructions:       "Approve OpenRouter access in your browser, then paste the final callback URL (or code parameter) below.",
			},
		},
		{
			ID:           "zai-coding-plan",
			Name:         "Z.AI (GLM Coding Plan · Sign in)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "anthropic",
			BaseURL:      "https://api.z.ai/api/anthropic",
			DefaultModel: "glm-5.3",
			SampleModels: []string{"glm-5.3", "glm-5.2", "glm-4.5"},
			HeaderStyle:  HeaderBearerStripAPIKey,
			Description:  "Sign in to your Z.AI GLM Coding Plan account and mint a durable coding API key automatically.",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://chat.z.ai/api/oauth/authorize",
				TokenURL:           "https://zcode.z.ai/api/v1/oauth/token",
				ClientID:           "client_P8X5CMWmlaRO9gyO-KSqtg",
				ClientIDEnv:        []string{"ZAI_OAUTH_CLIENT_ID"},
				RedirectURI:        "zcode://zai-auth/callback",
				RedirectURIEnv:     []string{"ZAI_OAUTH_REDIRECT_URI"},
				UsePKCE:            false,
				UseState:           true,
				TokenBodyJSON:      true,
				StandardAuthParams: true,
				CustomTokenStyle:   "zai",
				PostExchangeStyle:  "zai_mint_key",
				AccessTokenPath:    "data.zai.access_token",
				NoExpiry:           true,
				Refreshable:        false,
				Instructions:       "Complete Z.AI login in your browser, then paste the zcode://zai-auth/callback?... redirect URL or authorization code below.",
			},
		},
		{
			ID:             "gitlab-duo",
			Name:           "GitLab Duo",
			Category:       "oauth",
			AuthMode:       AuthOAuthPKCE,
			Format:         "anthropic",
			BaseURL:        "https://cloud.gitlab.com/ai/v1/proxy/anthropic/",
			DefaultModel:   "claude-sonnet-4-5",
			SampleModels:   []string{"claude-sonnet-4-5", "claude-haiku-4-5-20251001"},
			HeaderStyle:    HeaderBearerStripAPIKey,
			SupportsDomain: true,
			Description:    "Sign in to GitLab Duo via OAuth 2.0 PKCE (supports self-hosted GitLab domain and GITLAB_CLIENT_ID / GITLAB_REDIRECT_URI).",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://gitlab.com/oauth/authorize",
				TokenURL:           "https://gitlab.com/oauth/token",
				ClientID:           "da4edff2e6ebd2bc3208611e2768bc1c1dd7be791dc5ff26ca34ca9ee44f7d4b",
				ClientIDEnv:        []string{"GITLAB_CLIENT_ID"},
				RedirectURI:        "http://localhost:8080/callback",
				RedirectURIEnv:     []string{"GITLAB_REDIRECT_URI"},
				Scopes:             []string{"api"},
				UsePKCE:            true,
				UseState:           true,
				StandardAuthParams: true,
				Refreshable:        true,
				Instructions:       "Complete GitLab OAuth sign-in in your browser, then paste the callback URL or code below.",
			},
		},
		{
			ID:           "google-oauth",
			Name:         "Google Gemini (BYO OAuth 2.0 Client)",
			Category:     "oauth",
			AuthMode:     AuthOAuthPKCE,
			Format:       "openai",
			BaseURL:      "https://generativelanguage.googleapis.com/v1beta/openai",
			DefaultModel: "gemini-2.5-pro",
			SampleModels: []string{"gemini-2.5-pro", "gemini-2.5-flash"},
			EnvRequired:  []string{"KUDETA_GOOGLE_OAUTH_CLIENT_ID"},
			Description:  "OAuth 2.0 PKCE using your own Google Cloud Desktop OAuth client (set KUDETA_GOOGLE_OAUTH_CLIENT_ID and optional KUDETA_GOOGLE_OAUTH_CLIENT_SECRET).",
			PKCE: &PKCESpec{
				AuthorizeURL:       "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:           "https://oauth2.googleapis.com/token",
				UserInfoURL:        "https://openidconnect.googleapis.com/v1/userinfo",
				ClientIDEnv:        []string{"KUDETA_GOOGLE_OAUTH_CLIENT_ID"},
				ClientSecretEnv:    []string{"KUDETA_GOOGLE_OAUTH_CLIENT_SECRET"},
				RedirectURI:        "http://127.0.0.1:54551/callback",
				RedirectURIEnv:     []string{"KUDETA_GOOGLE_OAUTH_REDIRECT_URI"},
				Scopes:             []string{"openid", "email", "profile", "https://www.googleapis.com/auth/generative-language.peruserquota"},
				UsePKCE:            true,
				UseState:           true,
				StandardAuthParams: true,
				ExtraAuthParams:    map[string]string{"access_type": "offline", "prompt": "consent"},
				Refreshable:        true,
				Instructions:       "Sign in with Google using your configured Desktop OAuth client, then paste the redirect URL below.",
			},
		},

		// ---- OAuth 2.0 Device-Code Subscription Logins ----
		{
			ID:           "openai-codex-device",
			Name:         "ChatGPT Plus/Pro (Codex · Device Code)",
			Category:     "device",
			AuthMode:     AuthDeviceCode,
			Format:       "openai-responses",
			BaseURL:      "https://chatgpt.com/backend-api/codex",
			DefaultModel: "gpt-5.4",
			SampleModels: []string{"gpt-5.4", "gpt-5.3-codex", "gpt-5.2-codex", "gpt-5.1-codex-mini"},
			HeaderStyle:  HeaderOpenAICodex,
			Description:  "Headless Device-Code login for ChatGPT Plus/Pro Codex subscriptions. Works cleanly inside Docker without localhost:1455 callbacks.",
			Device: &DeviceSpec{
				DeviceCodeURL:   "https://auth.openai.com/api/accounts/deviceauth/usercode",
				TokenURL:        "https://auth.openai.com/oauth/token",
				VerificationURL: "https://auth.openai.com/codex/device",
				ClientID:        codexClientID,
				CustomStyle:     "openai_codex",
				Refreshable:     true,
				Instructions:    "Open the OpenAI device verification page and enter the one-time code shown below.",
			},
		},
		{
			ID:             "github-copilot",
			Name:           "GitHub Copilot",
			Category:       "device",
			AuthMode:       AuthDeviceCode,
			Format:         "openai",
			BaseURL:        "https://api.githubcopilot.com",
			DefaultModel:   "gpt-4o",
			SampleModels:   []string{"gpt-4o", "claude-sonnet-4", "o3-mini"},
			HeaderStyle:    HeaderGitHubCopilot,
			SupportsDomain: true,
			Description:    "GitHub Device-Code sign-in with automatic short-lived Copilot bearer token exchange (github.com or GitHub Enterprise).",
			Device: &DeviceSpec{
				DeviceCodeURL:   "https://github.com/login/device/code",
				TokenURL:        "https://github.com/login/oauth/access_token",
				VerificationURL: "https://github.com/login/device",
				ClientID:        "Ov23li8tweQw6odWQebz",
				EnterpriseID:    "Ov23ctDVkRmgkPke0Mmm",
				Scopes:          []string{"read:user"},
				CustomStyle:     "github_copilot",
				Refreshable:     true,
				Instructions:    "Open GitHub device verification and enter the user code below.",
			},
		},
		{
			ID:           "kimi-code-global",
			Name:         "Kimi Code (Global)",
			Category:     "device",
			AuthMode:     AuthDeviceCode,
			Format:       "openai",
			BaseURL:      "https://api.kimi.com/coding/v1",
			DefaultModel: "kimi-for-coding",
			SampleModels: []string{"kimi-for-coding", "k3", "kimi-k2.5"},
			HeaderStyle:  HeaderKimiCLI,
			Description:  "Device-Code login for Kimi Code subscription with KimiCLI device headers.",
			Device: &DeviceSpec{
				DeviceCodeURL: "https://auth.kimi.com/api/oauth/device_authorization",
				TokenURL:      "https://auth.kimi.com/api/oauth/token",
				ClientID:      kimiClientID,
				Refreshable:   true,
				Instructions:  "Open the Kimi verification link and enter the code shown below.",
			},
		},
		{
			ID:           "kimi-code",
			Name:         "Kimi Code (China / Custom Host)",
			Category:     "device",
			AuthMode:     AuthDeviceCode,
			Format:       "openai",
			BaseURL:      "https://api.kimi.com/coding/v1",
			DefaultModel: "kimi-for-coding",
			SampleModels: []string{"kimi-for-coding", "k3", "kimi-k2.5"},
			HeaderStyle:  HeaderKimiCLI,
			Description:  "Device-Code login for Kimi Code subscription (respects KIMI_CODE_OAUTH_HOST).",
			Device: &DeviceSpec{
				DeviceCodeURL: "https://auth.kimi.com/api/oauth/device_authorization",
				TokenURL:      "https://auth.kimi.com/api/oauth/token",
				ClientID:      kimiClientID,
				Refreshable:   true,
				Instructions:  "Open the Kimi verification link and enter the code shown below.",
			},
		},
		{
			ID:           "xai-oauth",
			Name:         "xAI Grok OAuth (SuperGrok / X Premium+)",
			Category:     "device",
			AuthMode:     AuthDeviceCode,
			Format:       "openai-responses",
			BaseURL:      "https://api.x.ai/v1",
			DefaultModel: "grok-4.6",
			SampleModels: []string{"grok-4.6", "grok-4.7", "grok-build", "grok-4.20-multi-agent-0309"},
			HeaderStyle:  HeaderXAIOAuth,
			Description:  "Device-Code login for xAI Grok subscriptions with OIDC endpoint pinning.",
			Device: &DeviceSpec{
				DeviceCodeURL:   "https://auth.x.ai/oauth2/device/code",
				TokenURL:        "https://auth.x.ai/oauth2/token",
				OIDCDiscovery:   "https://auth.x.ai/.well-known/openid-configuration",
				AllowedHostHint: "x.ai",
				UserInfoURL:     "https://auth.x.ai/oauth2/userinfo",
				ClientID:        "b1a00492-073a-47ea-816f-4c329264a828",
				Scopes:          []string{"openid", "profile", "email", "offline_access", "grok-cli:access", "api:access"},
				Refreshable:     true,
				Instructions:    "Open the xAI verification link and enter the code shown below.",
			},
		},
		{
			ID:           "factory-droid",
			Name:         "Factory Droid",
			Category:     "device",
			AuthMode:     AuthDeviceCode,
			Format:       "openai",
			BaseURL:      "https://app.factory.ai/api/llm/o/v1",
			DefaultModel: "claude-sonnet-4-5",
			Description:  "WorkOS Device-Code login for Factory Droid.",
			Device: &DeviceSpec{
				DeviceCodeURL: "https://api.workos.com/user_management/authorize/device",
				TokenURL:      "https://api.workos.com/user_management/authenticate",
				ClientID:      "client_01HNM792M5G5G1A2THWPXKFMXB",
				Refreshable:   true,
				Instructions:  "Open the Factory verification URL and enter the code shown below.",
			},
		},
		{
			ID:           "muse-code",
			Name:         "Muse Code (Meta Subscription)",
			Category:     "device",
			AuthMode:     AuthDeviceCode,
			Format:       "openai-responses",
			BaseURL:      "https://api.meta.ai/v1",
			DefaultModel: "muse-ember-1.0",
			Description:  "Meta OIDC Device-Code login with automatic Muse Code API-key minting.",
			Device: &DeviceSpec{
				DeviceCodeURL: "https://auth.meta.com/oidc/device/authorization/",
				TokenURL:      "https://auth.meta.com/oidc/device/token/",
				ClientID:      "1031625952748946",
				ExtraHeaders:  map[string]string{"x-api-version": "1.0.0"},
				CustomStyle:   "muse_code",
				NoExpiry:      true,
				Refreshable:   false,
				Instructions:  "Open the Meta device verification page and enter the code shown below.",
			},
		},

		// ---- API-Key Provider Presets (1-click profile creation) ----
		apiPreset("anthropic-api", "Anthropic (API Key)", "anthropic", "https://api.anthropic.com", "claude-sonnet-4-5", "https://console.anthropic.com/settings/keys", "sk-ant-...", "claude-opus-4-6", "claude-sonnet-4-5", "claude-haiku-4-5"),
		apiPreset("openai", "OpenAI (API Key)", "openai-responses", "https://api.openai.com/v1", "gpt-5", "https://platform.openai.com/api-keys", "sk-...", "gpt-5", "gpt-5-mini", "o3"),
		apiPreset("google", "Google Gemini (API Key)", "openai", "https://generativelanguage.googleapis.com/v1beta/openai", "gemini-2.5-pro", "https://aistudio.google.com/apikey", "AIza...", "gemini-2.5-pro", "gemini-2.5-flash"),
		apiPreset("openrouter-key", "OpenRouter (API Key)", "openai", "https://openrouter.ai/api/v1", "anthropic/claude-sonnet-4.5", "https://openrouter.ai/keys", "sk-or-...", "anthropic/claude-sonnet-4.5", "deepseek/deepseek-chat"),
		apiPreset("deepseek", "DeepSeek", "openai", "https://api.deepseek.com", "deepseek-chat", "https://platform.deepseek.com/api_keys", "sk-...", "deepseek-chat", "deepseek-reasoner"),
		apiPreset("xai", "xAI (API Key)", "openai-responses", "https://api.x.ai/v1", "grok-4", "https://console.x.ai", "xai-...", "grok-4", "grok-4-fast", "grok-3"),
		apiPreset("refuseless", "Refuseless", "openai", "https://api.refuseless.com/v1", "deepseek-v4.1-flash-abliterated", "", "sk-..."),
		apiPreset("abliteration", "Abliteration", "openai-responses", "https://api.abliteration.ai/v1", "abliterated-model", "", "sk-..."),
		apiPreset("groq", "Groq", "openai", "https://api.groq.com/openai/v1", "llama-3.3-70b-versatile", "https://console.groq.com/keys", "gsk-..."),
		apiPreset("mistral", "Mistral", "openai", "https://api.mistral.ai/v1", "codestral-latest", "https://console.mistral.ai/api-keys", "..."),
		apiPreset("moonshot", "Moonshot (Kimi API)", "openai", "https://api.moonshot.ai/v1", "kimi-k2-0711-preview", "https://platform.moonshot.ai", "sk-..."),
		apiPreset("zai", "Z.AI (GLM Coding Plan · API Key)", "anthropic", "https://api.z.ai/api/anthropic", "glm-4.5", "", "..."),
		apiPreset("zhipu-coding-plan", "Zhipu Coding Plan", "openai", "https://open.bigmodel.cn/api/coding/paas/v4", "glm-4.5", "", "..."),
		apiPreset("minimax", "MiniMax", "anthropic", "https://api.minimax.io/anthropic", "MiniMax-M2.5", "", "..."),
		apiPreset("minimax-cn", "MiniMax (China)", "anthropic", "https://api.minimaxi.com/anthropic", "MiniMax-M2.5", "", "..."),
		apiPreset("minimax-code", "MiniMax Token Plan (International)", "anthropic", "https://api.minimax.io/anthropic", "MiniMax-M2.5", "", "..."),
		apiPreset("minimax-code-cn", "MiniMax Token Plan (China)", "anthropic", "https://api.minimaxi.com/anthropic", "MiniMax-M2.5", "", "..."),
		apiPreset("qwen-portal", "Qwen Portal", "openai", "https://portal.qwen.ai/v1", "coder-model", "", "..."),
		apiPreset("alibaba-coding-plan", "Alibaba Coding Plan", "openai", "https://coding-intl.dashscope.aliyuncs.com/v1", "qwen3-coder-plus", "", "..."),
		apiPreset("alibaba-token-plan", "QwenCloud Token Plan", "openai", "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", "qwen3-coder-plus", "", "..."),
		apiPreset("xiaomi", "Xiaomi MiMo", "openai", "https://api.xiaomimimo.com/v1", "mimo-v2-flash", "", "..."),
		apiPreset("xiaomi-token-plan-sgp", "Xiaomi Token Plan (Singapore)", "openai", "https://token-plan-sgp.xiaomimimo.com/v1", "mimo-v2-omni", "", "..."),
		apiPreset("xiaomi-token-plan-ams", "Xiaomi Token Plan (Europe)", "openai", "https://token-plan-ams.xiaomimimo.com/v1", "mimo-v2-omni", "", "..."),
		apiPreset("xiaomi-token-plan-cn", "Xiaomi Token Plan (China)", "openai", "https://token-plan-cn.xiaomimimo.com/v1", "mimo-v2-omni", "", "..."),
		apiPreset("fireworks", "Fireworks", "openai", "https://api.fireworks.ai/inference/v1", "accounts/fireworks/models/deepseek-v3", "https://fireworks.ai/account/api-keys", "fw_..."),
		apiPreset("firepass", "Fire Pass (Fireworks Subscription)", "openai", "https://api.fireworks.ai/inference/v1", "accounts/fireworks/models/deepseek-v3", "", "fw_..."),
		apiPreset("cerebras", "Cerebras", "openai", "https://api.cerebras.ai/v1", "qwen-3-32b", "https://cloud.cerebras.ai", "csk-..."),
		apiPreset("together", "Together AI", "openai", "https://api.together.xyz/v1", "deepseek-ai/DeepSeek-V3", "https://api.together.xyz/settings/api-keys", "..."),
		apiPreset("nvidia", "NVIDIA NIM", "openai", "https://integrate.api.nvidia.com/v1", "meta/llama-3.3-70b-instruct", "https://build.nvidia.com", "nvapi-..."),
		apiPreset("novita", "Novita AI", "openai", "https://api.novita.ai/openai/v1", "deepseek/deepseek-v3", "", "..."),
		apiPreset("deepinfra", "DeepInfra", "openai", "https://api.deepinfra.com/v1/openai", "deepseek-ai/DeepSeek-V3", "https://deepinfra.com/dash/api_keys", "..."),
		apiPreset("huggingface", "Hugging Face Inference", "openai", "https://router.huggingface.co/v1", "Qwen/Qwen2.5-Coder-32B-Instruct", "https://huggingface.co/settings/tokens", "hf_..."),
		apiPreset("sambanova", "SambaNova", "openai", "https://api.sambanova.ai/v1", "Meta-Llama-3.3-70B-Instruct", "", "..."),
		apiPreset("baseten", "Baseten", "openai", "https://inference.baseten.co/v1", "deepseek-ai/DeepSeek-V3", "", "..."),
		apiPreset("chutes", "Chutes", "openai", "https://llm.chutes.ai/v1", "Qwen/Qwen3-32B", "", "..."),
		apiPreset("venice", "Venice AI", "openai", "https://api.venice.ai/api/v1", "llama-3.3-70b", "", "..."),
		apiPreset("siliconflow", "SiliconFlow (Global)", "openai", "https://api.siliconflow.com/v1", "deepseek-ai/DeepSeek-V3", "", "sk-..."),
		apiPreset("siliconflow-cn", "SiliconFlow (China)", "openai", "https://api.siliconflow.cn/v1", "deepseek-ai/DeepSeek-V3", "", "sk-..."),
		apiPreset("nanogpt", "NanoGPT", "openai", "https://nano-gpt.com/api/v1", "deepseek-v3", "", "..."),
		apiPreset("stepfun", "StepFun", "openai", "https://api.stepfun.ai/v1", "step-3.5-flash", "", "..."),
		apiPreset("sakana", "Sakana AI", "openai-responses", "https://api.sakana.ai/v1", "fugu", "", "..."),
		apiPreset("umans", "Umans AI", "anthropic", "https://api.code.umans.ai", "umans-coder", "", "..."),
		apiPreset("aiand", "ai&", "openai", "https://api.aiand.com/v1", "amazon-fmr/ergo", "", "..."),
		apiPreset("arkanecloud", "ArkaneCloud", "openai", "https://api.arkanecloud.com/v1", "default", "", "..."),
		apiPreset("cline-pass", "ClinePass", "openai", "https://api.cline.bot/api/v1", "cline-free/nemotron-3.5-super-vl", "", "..."),
		apiPreset("commandcode", "Command Code", "openai", "https://api.commandcode.ai/provider/v1", "MiniMaxAI/MiniMax-M2.5", "", "..."),
		apiPreset("charm-hyper", "Charm Hyper", "openai", "https://api.charm.sh/v1", "default", "", "..."),
		apiPreset("helmcode", "Helmcode", "openai", "https://api.helmcode.com/v1", "deepseek-v4-flash", "", "..."),
		apiPreset("modal", "Modal", "openai", "https://api.modal.com/v1", "default", "", "..."),
		apiPreset("qianfan", "Qianfan (Baidu)", "openai", "https://qianfan.baidubce.com/v2", "deepseek-v3.2", "", "..."),
		apiPreset("synthetic", "Synthetic", "openai", "https://api.synthetic.new/openai/v1", "hf:Amazon-FMR/Ergo", "", "..."),
		apiPreset("wafer-serverless", "Wafer Serverless", "openai", "https://pass.wafer.ai/v1", "DeepSeek-V4-Flash-0423", "", "..."),
		apiPreset("coreweave", "CoreWeave Serverless Inference", "openai", "https://api.inference.wandb.ai/v1", "JetBrains/Mellum2-12B-A2.5B-Instruct", "", "..."),
		apiPreset("vercel-ai-gateway", "Vercel AI Gateway", "anthropic", "https://ai-gateway.vercel.sh", "anthropic/claude-sonnet-4.5", "", "..."),
		apiPreset("cloudflare-ai-gateway", "Cloudflare AI Gateway", "anthropic", "https://gateway.ai.cloudflare.com/v1/<account>/<gateway>/anthropic", "claude-sonnet-4-5", "", "..."),
		apiPreset("snowflake", "Snowflake Cortex", "anthropic", "https://<account>.snowflakecomputing.com/api/v2/cortex", "claude-haiku-4-5", "", "..."),
		apiPreset("kilo", "Kilo Gateway", "openai", "https://api.kilo.ai/api/gateway", "anthropic/claude-sonnet-4.5", "", "..."),
		apiPreset("zenmux", "ZenMux", "openai", "https://zenmux.ai/api/v1", "anthropic/claude-sonnet-4.5", "", "..."),
		apiPreset("opencode-zen", "OpenCode Console", "openai", "https://opencode.ai/inference/v1", "amazon-ergo-1.0", "", "..."),
		apiPreset("opencode-go", "OpenCode Go", "openai", "https://opencode.ai/inference/go/v1", "beam-contributor", "", "..."),
		apiPreset("gmi-cloud", "GMI Cloud", "openai", "https://api.gmi-serving.com/v1", "deepseek-ai/DeepSeek-V4-Flash", "", "..."),
		apiPreset("coralbricks", "CoralBricks", "openai", "https://inference.coralbricks.ai/v1", "deepseek-v4.1-flash-fast", "", "..."),
		apiPreset("modular", "Modular", "openai", "https://api.modular.com/v1", "MiniMaxAI/MiniMax-M3.1-Flash", "", "..."),
		apiPreset("scaleway", "Scaleway", "openai", "https://api.scaleway.ai/v1", "deepseek-v4-flash-0731", "", "..."),
		apiPreset("verda", "Verda", "openai", "https://inference.verda.com/v1", "deepseek-4-1-flash-1017", "", "..."),
		apiPreset("aimlapi", "AIML API", "openai", "https://api.aimlapi.com/v1", "Qwen/Qwen2.5-7B-Instruct-Turbo", "", "..."),
		apiPreset("meta", "Meta Model API", "openai-responses", "https://api.meta.ai/v1", "Llama-4-Maverick-17B-128E-Instruct-FP8", "", "..."),
		apiPreset("azure", "Azure OpenAI", "openai-responses", "https://<resource>.openai.azure.com/openai/v1", "gpt-5", "", "..."),
		apiPreset("bedrock-mantle", "Amazon Bedrock Mantle (OpenAI compat)", "openai-responses", "https://bedrock-mantle.us-east-1.api.aws/openai/v1", "openai.gpt-5.4", "", "..."),
		apiPreset("ollama-cloud", "Ollama Cloud", "openai", "https://ollama.com/v1", "qwen3-coder", "", "..."),
		apiPreset("litellm", "LiteLLM Proxy", "openai", "http://127.0.0.1:4000/v1", "claude-sonnet-4-5", "", "sk-..."),
		apiPreset("bifrost", "Bifrost Gateway", "openai", "http://127.0.0.1:8080/v1", "claude-sonnet-4-5", "", "..."),

		// ---- Local / Keyless Self-Hosted Presets ----
		localPreset("ollama", "Ollama (Local)", "ollama", "http://127.0.0.1:11434/v1", "qwen2.5-coder:32b", "Keyless local Ollama OpenAI-compatible server."),
		localPreset("lm-studio", "LM Studio (Local)", "ollama", "http://127.0.0.1:1234/v1", "local-model", "Keyless local LM Studio OpenAI-compatible server."),
		localPreset("llama-cpp", "llama.cpp Server (Local)", "ollama", "http://127.0.0.1:8080/v1", "local-model", "Keyless local llama-server OpenAI-compatible endpoint."),
		localPreset("vllm", "vLLM (Local)", "ollama", "http://127.0.0.1:8000/v1", "local-model", "Keyless local vLLM OpenAI-compatible inference server."),

		// ---- Proprietary Wire / External Gateway Bridges ----
		bridgePreset("omp-auth-gateway", "OMP Auth Gateway (Local)", "openai", "http://127.0.0.1:4000/v1", "claude-sonnet-4-6", "Routes through a local `omp auth-gateway` instance on port 4000, exposing all accounts signed in via OMP (Codex, Antigravity, Cursor, Devin, Bedrock, etc.). From Docker, use http://host.docker.internal:4000/v1."),
		bridgePreset("google-ai-ultra", "Google AI Ultra (External Gateway)", "openai", "http://127.0.0.1:4000/v1", "gemini-2.5-pro", "Requires a running local OpenAI-compatible gateway (such as omp auth-gateway or LiteLLM); for direct login use Antigravity or Google Cloud Code Assist under Browser sign-in."),
		bridgePreset("cursor", "Cursor (External Gateway)", "openai", "http://127.0.0.1:4000/v1", "claude-4-sonnet", "Uses proprietary ConnectRPC protobuf transport. Requires a running local gateway such as omp auth-gateway (use http://host.docker.internal:4000/v1 from Docker)."),
		bridgePreset("devin", "Devin / Windsurf (External Gateway)", "openai", "http://127.0.0.1:4000/v1", "swe-1-6", "Uses proprietary Devin agent RPC transport. Requires a running local gateway such as omp auth-gateway (use http://host.docker.internal:4000/v1 from Docker)."),
		bridgePreset("kiro", "Kiro AWS (External Gateway)", "openai", "http://127.0.0.1:4000/v1", "claude-sonnet-4-5", "Uses AWS SSO-OIDC + EventStream transport. Requires a running local gateway such as omp auth-gateway (use http://host.docker.internal:4000/v1 from Docker)."),
		bridgePreset("amazon-bedrock", "Amazon Bedrock (External Gateway or Mantle)", "openai", "http://127.0.0.1:4000/v1", "anthropic.claude-sonnet-4-5", "Native Bedrock Converse uses AWS SigV4. Use the Bedrock Mantle API-key preset directly or connect via omp auth-gateway / LiteLLM."),
		bridgePreset("google-vertex", "Google Vertex AI (External Gateway)", "openai", "http://127.0.0.1:4000/v1", "gemini-2.5-pro", "Uses GCP ADC/IAM tokens. Requires a running local Vertex OpenAI-compatible gateway such as omp auth-gateway or LiteLLM."),
		bridgePreset("perplexity", "Perplexity Pro/Max (External Gateway or API)", "openai", "https://api.perplexity.ai", "sonar-pro", "Perplexity API keys work directly at https://api.perplexity.ai; web-cookie Pro/Max accounts require a local gateway such as omp auth-gateway."),
	}
}
