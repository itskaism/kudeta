// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/itskaism/kudeta/agent"
)

// canonicalLLMOrigin resolves rawURL (falling back to the provider's canonical
// endpoint when empty) to a normalized "scheme://host:port" origin string.
func canonicalLLMOrigin(rawURL, provider string) (string, error) {
	uStr := strings.TrimSpace(rawURL)
	if uStr == "" {
		switch strings.ToLower(strings.TrimSpace(provider)) {
		case "openai", "openai-responses":
			uStr = "https://api.openai.com/v1"
		case "ollama":
			uStr = agent.DefaultOllamaBaseURL
		default:
			uStr = "https://api.anthropic.com"
		}
	}
	u, err := url.Parse(uStr)
	if err != nil {
		return "", fmt.Errorf("invalid endpoint URL: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported endpoint scheme %q", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", errors.New("endpoint URL is missing host")
	}
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port), nil
}

// canonicalLLMProxy normalizes a proxy URL string for equality comparison.
func canonicalLLMProxy(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return trimmed
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
	}
	authority := net.JoinHostPort(host, port)
	if u.User != nil {
		authority = u.User.String() + "@" + authority
	}
	return scheme + "://" + authority
}

// validateStoredLLMDestination ensures that when a test/model-list request
// reuses a stored API key or OAuth credential, the caller cannot redirect that
// secret to a different host origin or through a different proxy.
func validateStoredLLMDestination(storedBaseURL, storedProxy, reqBaseURL, reqProxy, provider string) error {
	allowedOrigin, err := canonicalLLMOrigin(storedBaseURL, provider)
	if err != nil {
		return fmt.Errorf("stored endpoint is invalid: %w", err)
	}
	reqOrigin, err := canonicalLLMOrigin(reqBaseURL, provider)
	if err != nil {
		return err
	}
	if reqOrigin != allowedOrigin {
		return errors.New("stored credentials cannot be sent to a different endpoint origin; provide an explicit API key to test another host")
	}
	if canonicalLLMProxy(reqProxy) != canonicalLLMProxy(storedProxy) {
		return errors.New("stored credentials cannot be sent through a different proxy; provide an explicit API key to test another proxy")
	}
	return nil
}

// sameOriginRedirectPolicy returns an http.Client CheckRedirect callback that
// refuses redirects to a different origin so stored credentials are never
// forwarded across origins.
func sameOriginRedirectPolicy(expectedOrigin string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		got, err := canonicalLLMOrigin(req.URL.String(), "")
		if err != nil || got != expectedOrigin {
			return errors.New("refused cross-origin redirect while using stored credentials")
		}
		return nil
	}
}

// ScrubStartupSecretEnv removes sensitive provider/proxy variables from the
// server process environment after startup configuration has been captured so
// spawned child processes cannot inherit ambient credentials.
func ScrubStartupSecretEnv() {
	for _, key := range []string{
		"GOOGLE_API_KEY",
		"GEMINI_API_KEY",
		"KUDETA_LLM_PROXY",
	} {
		_ = os.Unsetenv(key)
	}
}
