// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/Autumn-27/norma/transcript"
)

const (
	defaultCodexClientVersion = "0.155.1"
	codexDefaultInstructions  = "You are a helpful coding and security assistant."
)

func codexClientVersion() string {
	if v := strings.TrimSpace(os.Getenv("KUDETA_CODEX_CLIENT_VERSION")); v != "" {
		return v
	}
	return defaultCodexClientVersion
}

func applyCodexBaseHeaders(req *http.Request, creds Credentials, model string) {
	token := strings.TrimSpace(creds.AccessToken)
	if token == "" {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)

	accountID := strings.TrimSpace(creds.AccountID)
	if accountID == "" {
		accountID, _ = ExtractOpenAICodexIdentity(token, "")
	}
	if accountID != "" {
		req.Header.Set("chatgpt-account-id", accountID)
	}
	req.Header.Set("originator", resolveCodexOriginator())
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	req.Header.Set("version", codexClientVersion())

	residency := strings.TrimSpace(creds.Extra["residency"])
	if residency == "" {
		residency = ExtractOpenAICodexResidency(token)
	}
	if residency != "" && req.Header.Get("x-openai-internal-codex-residency") == "" {
		req.Header.Set("x-openai-internal-codex-residency", residency)
	}
	if strings.TrimSpace(model) != "" {
		req.Header.Set("x-codex-routing-hint", "model="+strings.TrimSpace(model))
	}
	if sid := strings.TrimSpace(transcript.SessionIDFrom(req.Context())); sid != "" {
		if req.Header.Get("session_id") == "" {
			req.Header.Set("session_id", sid)
		}
		if req.Header.Get("conversation_id") == "" {
			req.Header.Set("conversation_id", sid)
		}
	}
}

// codexRoundTrip adapts OpenAI Responses and /models requests to the
// chatgpt.com/backend-api/codex wire contract: strips forbidden parameters
// (max_output_tokens, sampling controls), enforces stream:true + store:false +
// non-empty instructions, attaches required Codex headers, collapses SSE back
// to JSON for non-streaming callers, and translates /codex/models slugs.
func codexRoundTrip(req *http.Request, creds Credentials, base http.RoundTripper) (*http.Response, error) {
	applyAPIEndpoint(req, creds.APIEndpoint)

	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
		return codexModelsRoundTrip(req, creds, base)
	}

	callerWantsStream := true
	model := ""

	if req.Method == http.MethodPost && req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		shaped, parsedModel, origStream, changed := shapeCodexResponsesBody(raw)
		model = parsedModel
		callerWantsStream = origStream
		if !changed {
			shaped = raw
		}
		req.Body = io.NopCloser(bytes.NewReader(shaped))
		req.ContentLength = int64(len(shaped))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(shaped)), nil
		}
	}

	applyCodexBaseHeaders(req, creds, model)
	if req.Method == http.MethodPost {
		req.Header.Set("Accept", "text/event-stream")
	}

	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if !callerWantsStream && resp.StatusCode == http.StatusOK && strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return collapseCodexSSEToJSON(resp)
	}
	return resp, nil
}

func codexModelsRoundTrip(req *http.Request, creds Credentials, base http.RoundTripper) (*http.Response, error) {
	u := *req.URL
	q := u.Query()
	if strings.TrimSpace(q.Get("client_version")) == "" {
		q.Set("client_version", codexClientVersion())
	}
	u.RawQuery = q.Encode()
	req.URL = &u

	applyCodexBaseHeaders(req, creds, "")
	req.Header.Set("Accept", "application/json")

	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return resp, nil
	}

	translated := translateCodexModelsJSON(raw)
	resp.Body = io.NopCloser(bytes.NewReader(translated))
	resp.ContentLength = int64(len(translated))
	resp.Header.Set("Content-Type", "application/json")
	return resp, nil
}

func translateCodexModelsJSON(raw []byte) []byte {
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Slug string `json:"slug"`
			ID   string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return raw
	}
	if len(parsed.Data) > 0 || len(parsed.Models) == 0 {
		return raw
	}
	seen := make(map[string]bool, len(parsed.Models))
	data := make([]map[string]any, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		id := strings.TrimSpace(m.Slug)
		if id == "" {
			id = strings.TrimSpace(m.ID)
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		data = append(data, map[string]any{
			"id":     id,
			"object": "model",
		})
	}
	out, err := json.Marshal(map[string]any{
		"object": "list",
		"data":   data,
	})
	if err != nil {
		return raw
	}
	return out
}

func shapeCodexResponsesBody(raw []byte) (shaped []byte, model string, origStream bool, changed bool) {
	origStream = true
	if len(raw) == 0 {
		return raw, "", true, false
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return raw, "", true, false
	}
	// Only shape Responses payloads (must carry model or input).
	_, hasInput := body["input"]
	m, _ := body["model"].(string)
	model = strings.TrimSpace(m)
	if !hasInput && model == "" {
		return raw, "", true, false
	}
	if s, ok := body["stream"].(bool); ok {
		origStream = s
	}

	// Codex backend mandates store:false and stream:true.
	body["store"] = false
	body["stream"] = true

	// Strip parameters that chatgpt.com/backend-api/codex/responses rejects with HTTP 400.
	for _, forbidden := range []string{
		"max_output_tokens",
		"max_completion_tokens",
		"max_tokens",
		"temperature",
		"top_p",
		"top_k",
		"min_p",
		"presence_penalty",
		"frequency_penalty",
		"repetition_penalty",
		"stop",
	} {
		delete(body, forbidden)
	}

	// Codex requires a non-empty top-level instructions field.
	if inst, _ := body["instructions"].(string); strings.TrimSpace(inst) == "" {
		body["instructions"] = codexDefaultInstructions
	}

	// Filter unsupported item_reference entries, strip item ids, and clamp call_ids <= 64 chars.
	if rawInput, ok := body["input"].([]any); ok {
		cleaned := make([]any, 0, len(rawInput))
		for _, entry := range rawInput {
			item, ok := entry.(map[string]any)
			if !ok {
				cleaned = append(cleaned, entry)
				continue
			}
			typ, _ := item["type"].(string)
			if typ == "item_reference" {
				continue
			}
			if typ != "computer_call" {
				delete(item, "id")
			}
			if cid, ok := item["call_id"].(string); ok && cid != "" {
				item["call_id"] = sanitizeCodexCallID(cid)
			}
			cleaned = append(cleaned, item)
		}
		body["input"] = cleaned
	}

	// Request encrypted reasoning items for stateless multi-turn replay.
	var includes []string
	seenEnc := false
	if existing, ok := body["include"].([]any); ok {
		for _, v := range existing {
			if s, ok := v.(string); ok && s != "" {
				includes = append(includes, s)
				if s == "reasoning.encrypted_content" {
					seenEnc = true
				}
			}
		}
	}
	if !seenEnc {
		includes = append(includes, "reasoning.encrypted_content")
	}
	body["include"] = includes

	encoded, err := json.Marshal(body)
	if err != nil {
		return raw, model, origStream, false
	}
	return encoded, model, origStream, true
}

func sanitizeCodexCallID(raw string) string {
	base := raw
	if idx := strings.IndexAny(base, "\n|"); idx > 0 {
		base = base[:idx]
	} else if idx == 0 {
		base = base[1:]
	}
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	sanitized := strings.TrimRight(b.String(), "_")
	if len(sanitized) > 0 && len(sanitized) <= 64 && sanitized == base {
		return sanitized
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := hex.EncodeToString(sum[:6])
	prefix := sanitized
	if prefix == "" {
		prefix = "call"
	}
	maxPrefix := 64 - 1 - len(suffix)
	if len(prefix) > maxPrefix {
		prefix = prefix[:maxPrefix]
	}
	return prefix + "_" + suffix
}

// collapseCodexSSEToJSON reads a Codex Responses SSE stream and returns the
// final response JSON object from response.completed / response.incomplete so
// non-streaming callers receive a normal application/json body.
func collapseCodexSSEToJSON(resp *http.Response) (*http.Response, error) {
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	var (
		dataLines     []string
		finalResponse json.RawMessage
		fallbackText  strings.Builder
		lastErr       string
	)
	processEvent := func() {
		if len(dataLines) == 0 {
			return
		}
		payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = dataLines[:0]
		if payload == "" || payload == "[DONE]" {
			return
		}
		var ev struct {
			Type     string          `json:"type"`
			Delta    string          `json:"delta"`
			Response json.RawMessage `json:"response"`
			Error    *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(payload), &ev) != nil {
			return
		}
		switch ev.Type {
		case "response.completed", "response.done", "response.incomplete":
			if len(ev.Response) > 0 {
				finalResponse = append(json.RawMessage(nil), ev.Response...)
			}
		case "response.output_text.delta":
			fallbackText.WriteString(ev.Delta)
		case "response.failed", "error":
			if ev.Error != nil && ev.Error.Message != "" {
				lastErr = ev.Error.Message
			}
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			processEvent()
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	processEvent()

	if len(finalResponse) == 0 {
		if lastErr != "" {
			errBody, _ := json.Marshal(map[string]any{"error": map[string]any{"message": lastErr}})
			resp.StatusCode = http.StatusBadGateway
			resp.Status = "502 Bad Gateway"
			resp.Header.Set("Content-Type", "application/json")
			resp.Body = io.NopCloser(bytes.NewReader(errBody))
			resp.ContentLength = int64(len(errBody))
			return resp, nil
		}
		synth := map[string]any{
			"status": "completed",
			"output": []map[string]any{
				{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{
						{"type": "output_text", "text": fallbackText.String()},
					},
				},
			},
		}
		finalResponse, _ = json.Marshal(synth)
	}

	resp.Header.Set("Content-Type", "application/json")
	resp.Body = io.NopCloser(bytes.NewReader(finalResponse))
	resp.ContentLength = int64(len(finalResponse))
	return resp, nil
}
