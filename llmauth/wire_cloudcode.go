// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/transcript"
)

const (
	ccaSkipThoughtSignatureSentinel = "skip_thought_signature_validator"
	ccaClaudeThinkingBeta           = "interleaved-thinking-2025-05-14"
)

type antigravityWireProfile struct {
	modelEnum       string
	maxOutputTokens int
}

var antigravityWireProfiles = map[string]antigravityWireProfile{
	"gemini-3.5-flash-extra-low": {modelEnum: "MODEL_PLACEHOLDER_M187", maxOutputTokens: 65536},
	"gemini-3.5-flash-low":       {modelEnum: "MODEL_PLACEHOLDER_M20", maxOutputTokens: 65536},
	"gemini-3-flash-agent":       {modelEnum: "MODEL_PLACEHOLDER_M132", maxOutputTokens: 65536},
	"gemini-3.1-pro-low":         {modelEnum: "MODEL_PLACEHOLDER_M36", maxOutputTokens: 65535},
	"gemini-pro-agent":           {modelEnum: "MODEL_PLACEHOLDER_M16", maxOutputTokens: 65535},
	"claude-sonnet-4-6":          {maxOutputTokens: 64000},
	"claude-opus-4-6-thinking":   {maxOutputTokens: 64000},
}

func resolveGoogleProjectID(creds Credentials) string {
	if pid := strings.TrimSpace(creds.Extra["project_id"]); pid != "" {
		return pid
	}
	if pid := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")); pid != "" {
		return pid
	}
	return strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT_ID"))
}

// cloudCodeAssistRoundTrip translates OpenAI Chat Completions and /models
// requests into Google Cloud Code Assist (/v1internal:streamGenerateContent and
// /v1internal:fetchAvailableModels) for both Antigravity and Gemini CLI.
func cloudCodeAssistRoundTrip(req *http.Request, creds Credentials, base http.RoundTripper, isAntigravity bool) (*http.Response, error) {
	applyAPIEndpoint(req, creds.APIEndpoint)

	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
		return cloudCodeAssistModelsRoundTrip(req, creds, base, isAntigravity)
	}
	if req.Method != http.MethodPost || req.Body == nil {
		ApplyRequestHeaders(req, headerStyleForCCA(isAntigravity), creds)
		return base.RoundTrip(req)
	}

	projectID := resolveGoogleProjectID(creds)
	if projectID == "" {
		return ccaSyntheticErrorResp(req, http.StatusUnauthorized, "Google Cloud Code Assist project_id is missing; sign in again to re-provision your project."), nil
	}

	raw, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}

	var oaReq openAIChatReq
	if err := json.Unmarshal(raw, &oaReq); err != nil {
		return ccaSyntheticErrorResp(req, http.StatusBadRequest, "invalid chat completions JSON payload: "+err.Error()), nil
	}
	model := strings.TrimSpace(oaReq.Model)
	if model == "" {
		if isAntigravity {
			model = "gemini-3.1-pro"
		} else {
			model = "gemini-3.1-pro-preview"
		}
	}

	sessionID := strings.TrimSpace(transcript.SessionIDFrom(req.Context()))
	ccaPayload := buildCloudCodeAssistRequest(oaReq, model, projectID, sessionID, isAntigravity)
	encoded, err := json.Marshal(ccaPayload)
	if err != nil {
		return nil, err
	}

	endpoints := ccaCandidateEndpoints(req.URL, isAntigravity)
	isClaude := strings.Contains(strings.ToLower(model), "claude")

	var lastResp *http.Response
	var lastErr error
	for idx, ep := range endpoints {
		targetURL, parseErr := url.Parse(strings.TrimRight(ep, "/") + "/v1internal:streamGenerateContent?alt=sse")
		if parseErr != nil {
			lastErr = parseErr
			continue
		}
		outReq := req.Clone(req.Context())
		outReq.URL = targetURL
		outReq.Host = targetURL.Host
		outReq.Body = io.NopCloser(bytes.NewReader(encoded))
		outReq.ContentLength = int64(len(encoded))
		outReq.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(encoded)), nil
		}
		outReq.Header = make(http.Header)
		outReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.AccessToken))
		outReq.Header.Set("Content-Type", "application/json")
		outReq.Header.Set("Accept", "text/event-stream")
		if isAntigravity {
			outReq.Header.Set("User-Agent", AntigravityUserAgent())
			if isClaude {
				outReq.Header.Set("anthropic-beta", ccaClaudeThinkingBeta)
			}
		} else {
			for k, v := range GeminiCLIHeaders(model) {
				outReq.Header.Set(k, v)
			}
		}

		resp, err := base.RoundTrip(outReq)
		if err != nil {
			lastErr = err
			if idx < len(endpoints)-1 {
				continue
			}
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			if idx < len(endpoints)-1 && isCCATransientStatus(resp.StatusCode) {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				_ = resp.Body.Close()
				continue
			}
			return rewriteCCAErrorResponse(resp, creds.Email), nil
		}
		lastResp = resp
		break
	}
	if lastResp == nil {
		if lastErr != nil {
			return nil, lastErr
		}
		return ccaSyntheticErrorResp(req, http.StatusBadGateway, "Cloud Code Assist endpoint unreachable"), nil
	}

	if oaReq.Stream {
		return translateCCASSEToOpenAIStream(lastResp, model), nil
	}
	return collapseCCASSEToOpenAIJSON(lastResp, model)
}

func headerStyleForCCA(isAntigravity bool) HeaderStyle {
	if isAntigravity {
		return HeaderGoogleAntigravity
	}
	return HeaderGoogleGeminiCLI
}

func isCCATransientStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusInternalServerError ||
		code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func ccaCandidateEndpoints(reqURL *url.URL, isAntigravity bool) []string {
	if reqURL != nil && reqURL.Host != "" {
		base := reqURL.Scheme + "://" + reqURL.Host
		if isAntigravity {
			clean := strings.TrimRight(base, "/")
			if clean == antigravityDailyEndpoint {
				return []string{antigravityDailyEndpoint, antigravitySandboxEndpoint}
			}
			if clean == antigravitySandboxEndpoint {
				return []string{antigravitySandboxEndpoint, antigravityDailyEndpoint}
			}
		}
		return []string{base}
	}
	if isAntigravity {
		return []string{antigravityDailyEndpoint, antigravitySandboxEndpoint}
	}
	return []string{geminiCLIEndpoint}
}

func cloudCodeAssistModelsRoundTrip(req *http.Request, creds Credentials, base http.RoundTripper, isAntigravity bool) (*http.Response, error) {
	projectID := resolveGoogleProjectID(creds)
	endpoints := ccaCandidateEndpoints(req.URL, isAntigravity)
	bodyBytes, _ := json.Marshal(map[string]any{"project": projectID})

	for _, ep := range endpoints {
		targetURL, err := url.Parse(strings.TrimRight(ep, "/") + "/v1internal:fetchAvailableModels")
		if err != nil {
			continue
		}
		outReq := req.Clone(req.Context())
		outReq.Method = http.MethodPost
		outReq.URL = targetURL
		outReq.Host = targetURL.Host
		outReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		outReq.ContentLength = int64(len(bodyBytes))
		outReq.Header = make(http.Header)
		outReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.AccessToken))
		outReq.Header.Set("Content-Type", "application/json")
		outReq.Header.Set("Accept", "application/json")
		if isAntigravity {
			outReq.Header.Set("User-Agent", AntigravityUserAgent())
		} else {
			for k, v := range GeminiCLIHeaders("") {
				outReq.Header.Set(k, v)
			}
		}
		resp, err := base.RoundTrip(outReq)
		if err != nil || resp == nil {
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return ccaSyntheticErrorResp(req, resp.StatusCode, string(raw)), nil
		}
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var parsed struct {
			Models map[string]any `json:"models"`
		}
		if json.Unmarshal(raw, &parsed) == nil && len(parsed.Models) > 0 {
			ids := make([]string, 0, len(parsed.Models))
			for id := range parsed.Models {
				if trimmed := strings.TrimSpace(id); trimmed != "" {
					ids = append(ids, trimmed)
				}
			}
			sort.Strings(ids)
			return ccaModelsListResp(req, ids), nil
		}
	}

	if isAntigravity {
		return ccaModelsListResp(req, []string{
			"gemini-3.1-pro",
			"gemini-3-flash-agent",
			"claude-sonnet-4-6",
			"claude-opus-4-6-thinking",
		}), nil
	}
	return ccaModelsListResp(req, []string{
		"gemini-3.1-pro-preview",
		"gemini-2.5-pro",
		"gemini-2.5-flash",
	}), nil
}

func ccaModelsListResp(req *http.Request, ids []string) *http.Response {
	data := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		data = append(data, map[string]any{"id": id, "object": "model"})
	}
	encoded, _ := json.Marshal(map[string]any{"object": "list", "data": data})
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(encoded)),
		ContentLength: int64(len(encoded)),
		Request:       req,
	}
}

func ccaSyntheticErrorResp(req *http.Request, status int, msg string) *http.Response {
	encoded, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": strings.TrimSpace(msg),
			"type":    "cloud_code_assist_error",
		},
	})
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(encoded)),
		ContentLength: int64(len(encoded)),
		Request:       req,
	}
}

func rewriteCCAErrorResponse(resp *http.Response, email string) *http.Response {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	msg := strings.TrimSpace(string(raw))
	if vmsg := formatGoogleValidationErr(msg, email); vmsg != "" {
		msg = vmsg
	}
	encoded, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("Cloud Code Assist API error (%d): %s", resp.StatusCode, msg),
			"type":    "cloud_code_assist_error",
		},
	})
	resp.Header.Set("Content-Type", "application/json")
	resp.Body = io.NopCloser(bytes.NewReader(encoded))
	resp.ContentLength = int64(len(encoded))
	return resp
}

// ---- OpenAI Chat Completions input structs ----

type openAIChatReq struct {
	Model               string          `json:"model"`
	Messages            []openAIChatMsg `json:"messages"`
	Tools               []openAIToolDef `json:"tools"`
	ToolChoice          any             `json:"tool_choice"`
	MaxTokens           int             `json:"max_tokens"`
	MaxCompletionTokens int             `json:"max_completion_tokens"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	Stream              bool            `json:"stream"`
	ReasoningEffort     string          `json:"reasoning_effort"`
	Thinking            *struct {
		Type string `json:"type"`
	} `json:"thinking"`
}

type openAIChatMsg struct {
	Role             string           `json:"role"`
	Content          json.RawMessage  `json:"content"`
	ReasoningContent string           `json:"reasoning_content"`
	ToolCalls        []openAIToolCall `json:"tool_calls"`
	ToolCallID       string           `json:"tool_call_id"`
	Name             string           `json:"name"`
}

type openAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
	ExtraContent *struct {
		Google *struct {
			ThoughtSignature string `json:"thought_signature"`
		} `json:"google"`
	} `json:"extra_content"`
}

type openAIToolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

func parseOpenAIMsgParts(raw json.RawMessage) []map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var asStr string
	if json.Unmarshal(trimmed, &asStr) == nil {
		if asStr == "" {
			return nil
		}
		return []map[string]any{{"text": asStr}}
	}
	var arr []map[string]any
	if json.Unmarshal(trimmed, &arr) != nil {
		return nil
	}
	parts := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		typ, _ := item["type"].(string)
		switch typ {
		case "text", "input_text":
			if txt, _ := item["text"].(string); txt != "" {
				parts = append(parts, map[string]any{"text": txt})
			}
		case "image_url":
			if imgObj, ok := item["image_url"].(map[string]any); ok {
				if u, _ := imgObj["url"].(string); strings.HasPrefix(u, "data:") {
					if mime, b64, ok := parseDataURI(u); ok {
						parts = append(parts, map[string]any{
							"inlineData": map[string]any{"mimeType": mime, "data": b64},
						})
					}
				}
			}
		}
	}
	return parts
}

func parseDataURI(uri string) (mime, b64 string, ok bool) {
	rest, found := strings.CutPrefix(uri, "data:")
	if !found {
		return "", "", false
	}
	meta, data, found := strings.Cut(rest, ",")
	if !found || !strings.Contains(meta, ";base64") {
		return "", "", false
	}
	mime = strings.TrimSpace(strings.Split(meta, ";")[0])
	if mime == "" {
		mime = "image/png"
	}
	return mime, strings.TrimSpace(data), data != ""
}

func flattenOpenAIMsgText(raw json.RawMessage) string {
	parts := parseOpenAIMsgParts(raw)
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if txt, ok := p["text"].(string); ok {
			b.WriteString(txt)
		}
	}
	return b.String()
}

func buildCloudCodeAssistRequest(oa openAIChatReq, model, projectID, sessionKey string, isAntigravity bool) map[string]any {
	lowerModel := strings.ToLower(model)
	isClaude := strings.Contains(lowerModel, "claude")
	isGemini3 := strings.Contains(lowerModel, "gemini-3")

	var systemParts []map[string]any
	contents := make([]map[string]any, 0, len(oa.Messages))
	toolNameByID := map[string]string{}

	appendContent := func(role string, parts []map[string]any) {
		if len(parts) == 0 {
			return
		}
		if len(contents) > 0 && contents[len(contents)-1]["role"] == role {
			existing := contents[len(contents)-1]["parts"].([]map[string]any)
			contents[len(contents)-1]["parts"] = append(existing, parts...)
			return
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": parts,
		})
	}

	for _, msg := range oa.Messages {
		switch msg.Role {
		case "system", "developer":
			if txt := strings.TrimSpace(flattenOpenAIMsgText(msg.Content)); txt != "" {
				systemParts = append(systemParts, map[string]any{"text": txt})
			}
		case "user":
			parts := parseOpenAIMsgParts(msg.Content)
			if len(parts) == 0 {
				parts = []map[string]any{{"text": ""}}
			}
			appendContent("user", parts)
		case "assistant":
			parts := parseOpenAIMsgParts(msg.Content)
			for i, tc := range msg.ToolCalls {
				if tc.ID != "" && tc.Function.Name != "" {
					toolNameByID[tc.ID] = tc.Function.Name
				}
				args := map[string]any{}
				if strings.TrimSpace(tc.Function.Arguments) != "" {
					if json.Unmarshal([]byte(tc.Function.Arguments), &args) != nil || args == nil {
						args = map[string]any{}
					}
				}
				fc := map[string]any{
					"name": tc.Function.Name,
					"args": args,
				}
				if tc.ID != "" {
					fc["id"] = tc.ID
				}
				part := map[string]any{"functionCall": fc}
				sig := ""
				if tc.ExtraContent != nil && tc.ExtraContent.Google != nil {
					sig = strings.TrimSpace(tc.ExtraContent.Google.ThoughtSignature)
				}
				if sig != "" {
					part["thoughtSignature"] = sig
				} else if i == 0 && isGemini3 {
					part["thoughtSignature"] = ccaSkipThoughtSignatureSentinel
				}
				parts = append(parts, part)
			}
			appendContent("model", parts)
		case "tool":
			name := strings.TrimSpace(msg.Name)
			if name == "" && msg.ToolCallID != "" {
				name = toolNameByID[msg.ToolCallID]
			}
			if name == "" {
				name = "tool"
			}
			fr := map[string]any{
				"name":     name,
				"response": map[string]any{"output": flattenOpenAIMsgText(msg.Content)},
			}
			if msg.ToolCallID != "" {
				fr["id"] = msg.ToolCallID
			}
			appendContent("user", []map[string]any{{"functionResponse": fr}})
		}
	}

	reqBody := map[string]any{
		"contents": contents,
	}
	if len(systemParts) > 0 {
		sys := map[string]any{"parts": systemParts}
		if isAntigravity {
			sys["role"] = "user"
		}
		reqBody["systemInstruction"] = sys
	}

	// Tools & toolConfig
	if len(oa.Tools) > 0 {
		decls := make([]map[string]any, 0, len(oa.Tools))
		for _, t := range oa.Tools {
			if t.Function.Name == "" {
				continue
			}
			decl := map[string]any{
				"name":        t.Function.Name,
				"description": t.Function.Description,
				"parameters":  sanitizeCCASchema(t.Function.Parameters),
			}
			decls = append(decls, decl)
		}
		if len(decls) > 0 {
			reqBody["tools"] = []map[string]any{{"functionDeclarations": decls}}
		}
		if tc := mapOpenAIToolChoiceToCCA(oa.ToolChoice); tc != nil {
			reqBody["toolConfig"] = tc
		} else if isAntigravity {
			reqBody["toolConfig"] = map[string]any{
				"functionCallingConfig": map[string]any{"mode": "VALIDATED"},
			}
		}
	} else if isAntigravity && isClaude {
		reqBody["toolConfig"] = map[string]any{
			"functionCallingConfig": map[string]any{"mode": "VALIDATED"},
		}
	}

	// GenerationConfig
	genCfg := map[string]any{}
	if oa.Temperature != nil {
		genCfg["temperature"] = *oa.Temperature
	}
	if oa.TopP != nil {
		genCfg["topP"] = *oa.TopP
	}
	maxOut := oa.MaxCompletionTokens
	if maxOut <= 0 {
		maxOut = oa.MaxTokens
	}
	if isAntigravity {
		if prof, ok := antigravityWireProfiles[model]; ok {
			maxOut = prof.maxOutputTokens
		} else if isClaude && (maxOut <= 0 || maxOut > 64000) {
			maxOut = 64000
		}
	}
	if maxOut > 0 {
		genCfg["maxOutputTokens"] = maxOut
	}
	if tc := buildCCAThinkingConfig(oa, model); tc != nil {
		genCfg["thinkingConfig"] = tc
	}
	if len(genCfg) > 0 {
		reqBody["generationConfig"] = genCfg
	}

	if isAntigravity {
		agentID := randomUUIDv4()
		trajID := randomUUIDv4()
		sessNum := deriveSignedDecimalSessionID(sessionKey)
		reqID := fmt.Sprintf("agent/%s/%d/%s/2", agentID, time.Now().UnixMilli(), trajID)
		usedClaude := "false"
		if isClaude {
			usedClaude = "true"
		}
		labels := map[string]string{
			"last_step_index":          "1",
			"trajectory_id":            trajID,
			"used_claude":              usedClaude,
			"used_claude_conservative": usedClaude,
		}
		if prof, ok := antigravityWireProfiles[model]; ok && prof.modelEnum != "" {
			labels["model_enum"] = prof.modelEnum
		}
		reqBody["labels"] = labels
		reqBody["sessionId"] = sessNum
		return map[string]any{
			"project":     projectID,
			"requestId":   reqID,
			"request":     reqBody,
			"model":       model,
			"userAgent":   "antigravity",
			"requestType": "agent",
		}
	}

	return map[string]any{
		"project": projectID,
		"model":   model,
		"request": reqBody,
	}
}

func buildCCAThinkingConfig(oa openAIChatReq, model string) map[string]any {
	effort := strings.ToLower(strings.TrimSpace(oa.ReasoningEffort))
	thinkingOn := oa.Thinking != nil && strings.EqualFold(oa.Thinking.Type, "enabled")
	if effort == "" && !thinkingOn {
		return nil
	}
	if effort == "none" || (oa.Thinking != nil && strings.EqualFold(oa.Thinking.Type, "disabled")) {
		return map[string]any{"includeThoughts": false}
	}
	lower := strings.ToLower(model)
	cfg := map[string]any{"includeThoughts": true}
	if strings.Contains(lower, "gemini-3") {
		switch effort {
		case "minimal":
			cfg["thinkingLevel"] = "MINIMAL"
		case "low":
			cfg["thinkingLevel"] = "LOW"
		case "medium":
			cfg["thinkingLevel"] = "MEDIUM"
		case "high", "xhigh", "max":
			cfg["thinkingLevel"] = "HIGH"
		default:
			cfg["thinkingLevel"] = "MEDIUM"
		}
		return cfg
	}
	switch effort {
	case "minimal", "low":
		cfg["thinkingBudget"] = 2048
	case "medium":
		cfg["thinkingBudget"] = 8192
	case "high", "xhigh", "max":
		cfg["thinkingBudget"] = 16384
	default:
		cfg["thinkingBudget"] = 8192
	}
	return cfg
}

func mapOpenAIToolChoiceToCCA(choice any) map[string]any {
	if choice == nil {
		return nil
	}
	switch v := choice.(type) {
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "none":
			return map[string]any{"functionCallingConfig": map[string]any{"mode": "NONE"}}
		case "required", "any":
			return map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}
		}
	case map[string]any:
		if fn, ok := v["function"].(map[string]any); ok {
			if name, _ := fn["name"].(string); strings.TrimSpace(name) != "" {
				return map[string]any{
					"functionCallingConfig": map[string]any{
						"mode":                 "ANY",
						"allowedFunctionNames": []string{strings.TrimSpace(name)},
					},
				}
			}
		}
	}
	return nil
}

// sanitizeCCASchema strips JSON Schema keywords rejected by Google's Cloud Code
// Assist function declaration validator and normalizes nullable union types.
func sanitizeCCASchema(raw map[string]any) map[string]any {
	if raw == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	cleaned := sanitizeCCASchemaNode(raw)
	obj, ok := cleaned.(map[string]any)
	if !ok {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if _, hasType := obj["type"]; !hasType {
		obj["type"] = "object"
	}
	if obj["type"] == "object" {
		if _, hasProps := obj["properties"]; !hasProps {
			obj["properties"] = map[string]any{}
		}
	}
	return obj
}

var ccaUnsupportedSchemaKeys = map[string]bool{
	"$schema":              true,
	"$id":                  true,
	"$defs":                true,
	"definitions":          true,
	"additionalProperties": true,
	"default":              true,
	"examples":             true,
	"title":                true,
	"const":                true,
	"pattern":              true,
	"format":               true,
	"minLength":            true,
	"maxLength":            true,
	"minimum":              true,
	"maximum":              true,
	"exclusiveMinimum":     true,
	"exclusiveMaximum":     true,
	"minItems":             true,
	"maxItems":             true,
	"uniqueItems":          true,
}

func sanitizeCCASchemaNode(node any) any {
	m, ok := node.(map[string]any)
	if !ok {
		return node
	}
	// Unwrap anyOf/oneOf nullable union to the first non-null branch.
	for _, unionKey := range []string{"anyOf", "oneOf"} {
		if branches, ok := m[unionKey].([]any); ok && len(branches) > 0 {
			for _, br := range branches {
				bm, ok := br.(map[string]any)
				if !ok {
					continue
				}
				if typ, _ := bm["type"].(string); typ == "null" {
					continue
				}
				merged := make(map[string]any, len(bm)+1)
				for k, v := range bm {
					merged[k] = v
				}
				if desc, ok := m["description"]; ok && merged["description"] == nil {
					merged["description"] = desc
				}
				return sanitizeCCASchemaNode(merged)
			}
		}
	}

	out := make(map[string]any, len(m))
	for k, v := range m {
		if ccaUnsupportedSchemaKeys[k] {
			continue
		}
		switch k {
		case "type":
			switch tv := v.(type) {
			case string:
				if tv != "null" {
					out["type"] = tv
				}
			case []any:
				for _, item := range tv {
					if s, ok := item.(string); ok && s != "" && s != "null" {
						out["type"] = s
						break
					}
				}
			}
		case "properties":
			if props, ok := v.(map[string]any); ok {
				cleanedProps := make(map[string]any, len(props))
				for pk, pv := range props {
					cleanedProps[pk] = sanitizeCCASchemaNode(pv)
				}
				out["properties"] = cleanedProps
			}
		case "items":
			out["items"] = sanitizeCCASchemaNode(v)
		case "enum":
			if arr, ok := v.([]any); ok {
				strEnum := make([]string, 0, len(arr))
				for _, item := range arr {
					if s, ok := item.(string); ok {
						strEnum = append(strEnum, s)
					} else if item != nil {
						strEnum = append(strEnum, fmt.Sprintf("%v", item))
					}
				}
				if len(strEnum) > 0 {
					out["enum"] = strEnum
				}
			}
		case "required":
			if arr, ok := v.([]any); ok {
				req := make([]string, 0, len(arr))
				for _, item := range arr {
					if s, ok := item.(string); ok && s != "" {
						req = append(req, s)
					}
				}
				if len(req) > 0 {
					out["required"] = req
				}
			}
		default:
			out[k] = v
		}
	}
	return out
}

func randomUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func deriveSignedDecimalSessionID(seed string) string {
	var raw [8]byte
	if strings.TrimSpace(seed) != "" {
		sum := sha256.Sum256([]byte(seed))
		copy(raw[:], sum[:8])
	} else {
		_, _ = rand.Read(raw[:])
	}
	v := binary.BigEndian.Uint64(raw[:]) & ((1 << 63) - 1)
	return "-" + strconv.FormatUint(v, 10)
}

// ---- Cloud Code Assist SSE -> OpenAI Chat Completions translation ----

type ccaStreamChunk struct {
	Response *struct {
		Candidates []struct {
			Content *struct {
				Parts []struct {
					Text             string `json:"text"`
					Thought          bool   `json:"thought"`
					ThoughtSignature string `json:"thoughtSignature"`
					FunctionCall     *struct {
						ID   string         `json:"id"`
						Name string         `json:"name"`
						Args map[string]any `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata *struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
			TotalTokenCount         int `json:"totalTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
		ResponseID     string `json:"responseId"`
		PromptFeedback *struct {
			BlockReason        string `json:"blockReason"`
			BlockReasonMessage string `json:"blockReasonMessage"`
		} `json:"promptFeedback"`
	} `json:"response"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func mapCCAFinishReason(reason string, sawToolCall bool) string {
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "STOP", "":
		if sawToolCall {
			return "tool_calls"
		}
		return "stop"
	case "MAX_TOKENS":
		if sawToolCall {
			return "tool_calls"
		}
		return "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return "content_filter"
	default:
		if sawToolCall {
			return "tool_calls"
		}
		return "stop"
	}
}

func buildOpenAIUsageFromCCA(u *struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
}) map[string]any {
	if u == nil {
		return nil
	}
	completionTokens := u.CandidatesTokenCount + u.ThoughtsTokenCount
	total := u.TotalTokenCount
	if total <= 0 {
		total = u.PromptTokenCount + completionTokens
	}
	usage := map[string]any{
		"prompt_tokens":     u.PromptTokenCount,
		"completion_tokens": completionTokens,
		"total_tokens":      total,
	}
	if u.CachedContentTokenCount > 0 {
		usage["prompt_tokens_details"] = map[string]any{
			"cached_tokens": u.CachedContentTokenCount,
		}
	}
	return usage
}

func translateCCASSEToOpenAIStream(upstream *http.Response, model string) *http.Response {
	srcBody := upstream.Body
	pr, pw := io.Pipe()
	created := time.Now().Unix()
	completionID := "chatcmpl-" + randomUUIDv4()[:12]

	upstream.Header.Set("Content-Type", "text/event-stream")
	upstream.ContentLength = -1
	upstream.Body = pr

	go func() {
		defer srcBody.Close()
		defer pw.Close()

		writeChunk := func(payload map[string]any) bool {
			encoded, err := json.Marshal(payload)
			if err != nil {
				return false
			}
			_, err = fmt.Fprintf(pw, "data: %s\n\n", encoded)
			return err == nil
		}

		scanner := bufio.NewScanner(srcBody)
		scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

		var (
			dataLines     []string
			toolIdx       int
			sawToolCall   bool
			sentRole      bool
			finishEmitted bool
			lastUsage     map[string]any
		)

		process := func() bool {
			if len(dataLines) == 0 {
				return true
			}
			payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
			dataLines = dataLines[:0]
			if payload == "" || payload == "[DONE]" {
				return true
			}
			var chunk ccaStreamChunk
			if json.Unmarshal([]byte(payload), &chunk) != nil {
				return true
			}
			if chunk.Error != nil {
				msg := strings.TrimSpace(chunk.Error.Message)
				if msg == "" {
					msg = strings.TrimSpace(chunk.Error.Status)
				}
				_ = writeChunk(map[string]any{
					"error": map[string]any{"message": "Cloud Code Assist stream error: " + msg},
				})
				return false
			}
			if chunk.Response == nil {
				return true
			}
			if chunk.Response.ResponseID != "" {
				completionID = chunk.Response.ResponseID
			}
			if chunk.Response.UsageMetadata != nil {
				lastUsage = buildOpenAIUsageFromCCA(chunk.Response.UsageMetadata)
			}
			if len(chunk.Response.Candidates) == 0 {
				return true
			}
			cand := chunk.Response.Candidates[0]
			if cand.Content != nil {
				for _, part := range cand.Content.Parts {
					if part.Text != "" {
						delta := map[string]any{}
						if !sentRole {
							delta["role"] = "assistant"
							sentRole = true
						}
						if part.Thought {
							delta["reasoning_content"] = part.Text
						} else {
							delta["content"] = part.Text
						}
						if !writeChunk(map[string]any{
							"id":      completionID,
							"object":  "chat.completion.chunk",
							"created": created,
							"model":   model,
							"choices": []map[string]any{{
								"index":         0,
								"delta":         delta,
								"finish_reason": nil,
							}},
						}) {
							return false
						}
					}
					if part.FunctionCall != nil {
						sawToolCall = true
						callID := strings.TrimSpace(part.FunctionCall.ID)
						if callID == "" {
							callID = fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, toolIdx)
						}
						argsBytes, _ := json.Marshal(part.FunctionCall.Args)
						if len(argsBytes) == 0 || string(argsBytes) == "null" {
							argsBytes = []byte("{}")
						}
						tc := map[string]any{
							"index": toolIdx,
							"id":    callID,
							"type":  "function",
							"function": map[string]any{
								"name":      part.FunctionCall.Name,
								"arguments": string(argsBytes),
							},
						}
						if sig := strings.TrimSpace(part.ThoughtSignature); sig != "" {
							tc["extra_content"] = map[string]any{
								"google": map[string]any{"thought_signature": sig},
							}
						}
						toolIdx++
						delta := map[string]any{
							"tool_calls": []map[string]any{tc},
						}
						if !sentRole {
							delta["role"] = "assistant"
							sentRole = true
						}
						if !writeChunk(map[string]any{
							"id":      completionID,
							"object":  "chat.completion.chunk",
							"created": created,
							"model":   model,
							"choices": []map[string]any{{
								"index":         0,
								"delta":         delta,
								"finish_reason": nil,
							}},
						}) {
							return false
						}
					}
				}
			}
			if cand.FinishReason != "" {
				finishEmitted = true
				finish := mapCCAFinishReason(cand.FinishReason, sawToolCall)
				if !writeChunk(map[string]any{
					"id":      completionID,
					"object":  "chat.completion.chunk",
					"created": created,
					"model":   model,
					"choices": []map[string]any{{
						"index":         0,
						"delta":         map[string]any{},
						"finish_reason": finish,
					}},
				}) {
					return false
				}
			}
			return true
		}

		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if !process() {
					return
				}
				continue
			}
			if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if !process() {
			return
		}
		if !finishEmitted {
			finish := "stop"
			if sawToolCall {
				finish = "tool_calls"
			}
			_ = writeChunk(map[string]any{
				"id":      completionID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   model,
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": finish,
				}},
			})
		}
		if lastUsage != nil {
			_ = writeChunk(map[string]any{
				"id":      completionID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   model,
				"choices": []map[string]any{},
				"usage":   lastUsage,
			})
		}
		_, _ = io.WriteString(pw, "data: [DONE]\n\n")
	}()

	return upstream
}

func collapseCCASSEToOpenAIJSON(upstream *http.Response, model string) (*http.Response, error) {
	defer upstream.Body.Close()

	scanner := bufio.NewScanner(upstream.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	var (
		dataLines     []string
		textBuf       strings.Builder
		thinkingBuf   strings.Builder
		toolCalls     []map[string]any
		finishReason  string
		completionID  = "chatcmpl-" + randomUUIDv4()[:12]
		lastUsage     map[string]any
		streamErrText string
	)

	process := func() {
		if len(dataLines) == 0 {
			return
		}
		payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = dataLines[:0]
		if payload == "" || payload == "[DONE]" {
			return
		}
		var chunk ccaStreamChunk
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			return
		}
		if chunk.Error != nil {
			streamErrText = strings.TrimSpace(chunk.Error.Message)
			if streamErrText == "" {
				streamErrText = strings.TrimSpace(chunk.Error.Status)
			}
			return
		}
		if chunk.Response == nil {
			return
		}
		if chunk.Response.ResponseID != "" {
			completionID = chunk.Response.ResponseID
		}
		if chunk.Response.UsageMetadata != nil {
			lastUsage = buildOpenAIUsageFromCCA(chunk.Response.UsageMetadata)
		}
		if len(chunk.Response.Candidates) == 0 {
			return
		}
		cand := chunk.Response.Candidates[0]
		if cand.Content != nil {
			for _, part := range cand.Content.Parts {
				if part.Text != "" {
					if part.Thought {
						thinkingBuf.WriteString(part.Text)
					} else {
						textBuf.WriteString(part.Text)
					}
				}
				if part.FunctionCall != nil {
					callID := strings.TrimSpace(part.FunctionCall.ID)
					if callID == "" {
						callID = fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, len(toolCalls))
					}
					argsBytes, _ := json.Marshal(part.FunctionCall.Args)
					if len(argsBytes) == 0 || string(argsBytes) == "null" {
						argsBytes = []byte("{}")
					}
					tc := map[string]any{
						"id":   callID,
						"type": "function",
						"function": map[string]any{
							"name":      part.FunctionCall.Name,
							"arguments": string(argsBytes),
						},
					}
					if sig := strings.TrimSpace(part.ThoughtSignature); sig != "" {
						tc["extra_content"] = map[string]any{
							"google": map[string]any{"thought_signature": sig},
						}
					}
					toolCalls = append(toolCalls, tc)
				}
			}
		}
		if cand.FinishReason != "" {
			finishReason = cand.FinishReason
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			process()
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	process()
	if err := scanner.Err(); err != nil {
		return nil, errors.New("failed reading Cloud Code Assist stream: " + err.Error())
	}
	if streamErrText != "" {
		return ccaSyntheticErrorResp(upstream.Request, http.StatusBadGateway, "Cloud Code Assist stream error: "+streamErrText), nil
	}

	msg := map[string]any{
		"role":    "assistant",
		"content": textBuf.String(),
	}
	if thinkingBuf.Len() > 0 {
		msg["reasoning_content"] = thinkingBuf.String()
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	outObj := map[string]any{
		"id":      completionID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": mapCCAFinishReason(finishReason, len(toolCalls) > 0),
		}},
	}
	if lastUsage != nil {
		outObj["usage"] = lastUsage
	}
	encoded, err := json.Marshal(outObj)
	if err != nil {
		return nil, err
	}
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Body = io.NopCloser(bytes.NewReader(encoded))
	upstream.ContentLength = int64(len(encoded))
	return upstream, nil
}
