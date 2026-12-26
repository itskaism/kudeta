// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/Autumn-27/norma/transcript"
)

const (
	defaultClaudeCodeVersion    = "2.1.280"
	claudeCodeSystemInstruction = "You are Claude Code, Anthropic's official CLI for Claude."
)

var anthropicOAuthRequiredBetas = []string{
	"claude-code-20250219",
	"oauth-2025-04-20",
	"interleaved-thinking-2025-05-14",
	"context-management-2025-06-27",
	"prompt-caching-scope-2026-01-05",
}

func claudeCodeVersion() string {
	if v := strings.TrimSpace(os.Getenv("KUDETA_CLAUDE_CODE_VERSION")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("PI_AI_CLAUDE_CODE_VERSION")); v != "" {
		return v
	}
	return defaultClaudeCodeVersion
}

func mergeAnthropicOAuthBetas(existing string) string {
	seen := make(map[string]bool, len(anthropicOAuthRequiredBetas)+4)
	out := make([]string, 0, len(anthropicOAuthRequiredBetas)+4)
	add := func(tok string) {
		t := strings.TrimSpace(tok)
		// Subscription OAuth tokens do not carry long-context credit balances;
		// advertising context-1m triggers hard 429 errors regardless of prompt size.
		if t == "" || t == "context-1m-2025-08-07" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, b := range anthropicOAuthRequiredBetas {
		add(b)
	}
	for _, b := range strings.Split(existing, ",") {
		add(b)
	}
	return strings.Join(out, ",")
}

func applyAnthropicOAuthHeaders(req *http.Request, creds Credentials) {
	token := strings.TrimSpace(creds.AccessToken)
	if token == "" {
		return
	}
	req.Header.Del("x-api-key")
	req.Header.Del("X-Api-Key")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", mergeAnthropicOAuthBetas(req.Header.Get("anthropic-beta")))
	req.Header.Set("anthropic-dangerous-direct-browser-access", "true")
	req.Header.Set("x-app", "cli")
	if ua := strings.TrimSpace(req.Header.Get("User-Agent")); !strings.HasPrefix(strings.ToLower(ua), "claude-cli/") {
		req.Header.Set("User-Agent", fmt.Sprintf("claude-cli/%s (external, cli)", claudeCodeVersion()))
	}
	if sid := strings.TrimSpace(transcript.SessionIDFrom(req.Context())); sid != "" {
		if req.Header.Get("X-Claude-Code-Session-Id") == "" {
			req.Header.Set("X-Claude-Code-Session-Id", sid)
		}
	}
}

func anthropicOAuthRoundTrip(req *http.Request, creds Credentials, base http.RoundTripper) (*http.Response, error) {
	applyAPIEndpoint(req, creds.APIEndpoint)
	applyAnthropicOAuthHeaders(req, creds)

	if req.Method == http.MethodPost && req.Body != nil && strings.HasSuffix(req.URL.Path, "/messages") {
		raw, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		updated, changed := injectAnthropicOAuthSystemPrefix(raw)
		if !changed {
			updated = raw
		}
		req.Body = io.NopCloser(bytes.NewReader(updated))
		req.ContentLength = int64(len(updated))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(updated)), nil
		}
	}
	return base.RoundTrip(req)
}

func injectAnthropicOAuthSystemPrefix(raw []byte) ([]byte, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return raw, false
	}
	// Only mutate real Anthropic Messages requests, leaving probes/test payloads untouched.
	if _, hasMessages := top["messages"]; !hasMessages {
		return raw, false
	}

	prefixBlock := map[string]any{
		"type": "text",
		"text": claudeCodeSystemInstruction,
	}

	rawSys, hasSys := top["system"]
	if !hasSys || len(bytes.TrimSpace(rawSys)) == 0 || string(bytes.TrimSpace(rawSys)) == "null" {
		encoded, err := json.Marshal([]map[string]any{prefixBlock})
		if err != nil {
			return raw, false
		}
		top["system"] = encoded
		out, err := json.Marshal(top)
		if err != nil {
			return raw, false
		}
		return out, true
	}

	var sysStr string
	if err := json.Unmarshal(rawSys, &sysStr); err == nil {
		if strings.Contains(sysStr, claudeCodeSystemInstruction) {
			return raw, false
		}
		blocks := []map[string]any{prefixBlock}
		if strings.TrimSpace(sysStr) != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": sysStr})
		}
		encoded, err := json.Marshal(blocks)
		if err != nil {
			return raw, false
		}
		top["system"] = encoded
		out, err := json.Marshal(top)
		if err != nil {
			return raw, false
		}
		return out, true
	}

	var sysBlocks []map[string]any
	if err := json.Unmarshal(rawSys, &sysBlocks); err == nil {
		if len(sysBlocks) > 0 {
			if firstText, _ := sysBlocks[0]["text"].(string); strings.Contains(firstText, claudeCodeSystemInstruction) {
				return raw, false
			}
		}
		updatedBlocks := make([]map[string]any, 0, len(sysBlocks)+1)
		updatedBlocks = append(updatedBlocks, prefixBlock)
		updatedBlocks = append(updatedBlocks, sysBlocks...)
		encoded, err := json.Marshal(updatedBlocks)
		if err != nil {
			return raw, false
		}
		top["system"] = encoded
		out, err := json.Marshal(top)
		if err != nil {
			return raw, false
		}
		return out, true
	}

	return raw, false
}
