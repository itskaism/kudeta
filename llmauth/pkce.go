// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

// GeneratePKCE produces a 32-byte RFC 7636 verifier and its S256 challenge.
func GeneratePKCE() (verifier, challenge string, err error) {
	var raw [32]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// RandomHex returns n cryptographic random bytes hex-encoded.
func RandomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// ParseAuthorizationInput accepts either a raw authorization code, Anthropic's
// "code#state" copy-paste format, or a full callback URL containing ?code=...
// (and optional state). Returns extracted code and state (empty if absent).
func ParseAuthorizationInput(raw string) (code, state string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("authorization code or callback URL is required")
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return "", "", errors.New("authorization input must be a single line")
	}
	if strings.Contains(trimmed, "://") {
		u, parseErr := url.Parse(trimmed)
		if parseErr != nil {
			return "", "", errors.New("invalid callback URL")
		}
		q := u.Query()
		if oauthErr := strings.TrimSpace(q.Get("error")); oauthErr != "" {
			desc := strings.TrimSpace(q.Get("error_description"))
			if desc != "" {
				return "", "", errors.New("provider denied authorization: " + oauthErr + ": " + desc)
			}
			return "", "", errors.New("provider denied authorization: " + oauthErr)
		}
		code = strings.TrimSpace(q.Get("code"))
		state = strings.TrimSpace(q.Get("state"))
		if code == "" && u.Fragment != "" {
			if fq, ferr := url.ParseQuery(u.Fragment); ferr == nil {
				code = strings.TrimSpace(fq.Get("code"))
				if state == "" {
					state = strings.TrimSpace(fq.Get("state"))
				}
			}
		}
		if code == "" {
			return "", "", errors.New("callback URL did not contain a code parameter")
		}
		return code, state, nil
	}
	if left, right, hasHash := strings.Cut(trimmed, "#"); hasHash {
		code = strings.TrimSpace(left)
		state = strings.TrimSpace(right)
		if code == "" {
			return "", "", errors.New("authorization code is empty")
		}
		return code, state, nil
	}
	return trimmed, "", nil
}

// VerifyState performs constant-time comparison when expected state is non-empty
// and the callback supplied a state value.
func VerifyState(expected, got string) error {
	if expected == "" || got == "" {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(expected), []byte(got)) != 1 {
		return errors.New("OAuth state mismatch; start a fresh sign-in session")
	}
	return nil
}

// DecodeJWTClaims extracts the unverified JSON payload of a JWT for identity
// and expiry metadata (tokens arrive directly over TLS from the token endpoint).
func DecodeJWTClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[1] == "" {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return nil
		}
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return nil
	}
	return claims
}

// JWTExpiry returns the token's exp claim timestamp if valid.
func JWTExpiry(token string) time.Time {
	claims := DecodeJWTClaims(token)
	if claims == nil {
		return time.Time{}
	}
	switch v := claims["exp"].(type) {
	case float64:
		if v > 0 {
			return time.Unix(int64(v), 0).UTC()
		}
	}
	return time.Time{}
}

// ExtractOpenAICodexIdentity reads chatgpt_account_id and email from Codex JWTs.
func ExtractOpenAICodexIdentity(accessToken, idToken string) (accountID, email string) {
	for _, tok := range []string{accessToken, idToken} {
		claims := DecodeJWTClaims(tok)
		if claims == nil {
			continue
		}
		if accountID == "" {
			if authObj, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
				if id, ok := authObj["chatgpt_account_id"].(string); ok && strings.TrimSpace(id) != "" {
					accountID = strings.TrimSpace(id)
				}
			}
		}
		if email == "" {
			if profObj, ok := claims["https://api.openai.com/profile"].(map[string]any); ok {
				if em, ok := profObj["email"].(string); ok && strings.TrimSpace(em) != "" {
					email = strings.ToLower(strings.TrimSpace(em))
				}
			}
			if em, ok := claims["email"].(string); ok && strings.TrimSpace(em) != "" {
				email = strings.ToLower(strings.TrimSpace(em))
			}
		}
	}
	return accountID, email
}

// ExtractOpenAICodexResidency reads the workspace residency claim from a Codex
// JWT access token. Region-pinned enterprise ChatGPT workspaces reject Codex
// requests with HTTP 401 unless x-openai-internal-codex-residency echoes it.
func ExtractOpenAICodexResidency(accessToken string) string {
	claims := DecodeJWTClaims(accessToken)
	if claims == nil {
		return ""
	}
	authObj, ok := claims["https://api.openai.com/auth"].(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range []string{"chatgpt_data_residency", "chatgpt_compute_residency"} {
		if v, ok := authObj[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// lookupJSONPath reads a dotted field path like "data.zai.access_token".
func lookupJSONPath(root map[string]any, path string) string {
	if root == nil || path == "" {
		return ""
	}
	var cur any = root
	for _, part := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = obj[part]
	}
	s, _ := cur.(string)
	return strings.TrimSpace(s)
}
