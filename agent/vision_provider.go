// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
)

const (
	// MaxVisionImageBytes caps raw image input before base64 encoding.
	MaxVisionImageBytes = 5 << 20
	// MaxVisionResponseBytes caps the raw HTTP response body read from a vision endpoint.
	MaxVisionResponseBytes = 1 << 20

	defaultVisionMaxTokens = 1024
	defaultVisionTimeout   = 90 * time.Second

	defaultAnthropicBaseURL = "https://api.anthropic.com"
	defaultOpenAIBaseURL    = "https://api.openai.com/v1"
	anthropicAPIVersion     = "2023-06-01"
)

// VisionRequest carries one single-image analysis request.
type VisionRequest struct {
	Image     []byte
	Prompt    string
	System    string
	MaxTokens int
}

// VisionResult carries the fenced vision analysis and provider metadata.
type VisionResult struct {
	Text      string
	MediaType string
	Model     string
	Usage     llm.Usage
}

// VisionClient sends multimodal image analysis requests over the wire formats
// supported by Config without requiring SDK image-block support.
type VisionClient struct {
	cfg        Config
	httpClient *http.Client
}

// NewVisionClient builds a VisionClient reusing Config's transport, proxy,
// session-header, quota-classification and OAuth injection settings.
func NewVisionClient(cfg Config) (*VisionClient, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("vision: model is required")
	}
	if cfg.NeedsAPIKey() && strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("vision: API key is required for provider %q", cfg.Provider())
	}
	httpClient, err := quotaAwareHTTPClient(cfg.Proxy, cfg.SessionHeaderKey, cfg.AuthInjector, cfg.TransportWrapper)
	if err != nil {
		return nil, err
	}
	httpClient.Timeout = defaultVisionTimeout
	return &VisionClient{cfg: cfg, httpClient: httpClient}, nil
}

// DetectVisionImageMediaType validates size bounds and exact magic headers for
// the supported raster formats (PNG, JPEG, WEBP, GIF).
func DetectVisionImageMediaType(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("vision: image is empty")
	}
	if len(data) > MaxVisionImageBytes {
		return "", fmt.Errorf("vision: image size %d bytes exceeds %d byte limit", len(data), MaxVisionImageBytes)
	}
	detected := http.DetectContentType(data)
	switch {
	case isPNG(data) && detected == "image/png":
		return "image/png", nil
	case isJPEG(data) && detected == "image/jpeg":
		return "image/jpeg", nil
	case isWEBP(data) && detected == "image/webp":
		return "image/webp", nil
	case isGIF(data) && detected == "image/gif":
		return "image/gif", nil
	default:
		return "", fmt.Errorf("vision: unsupported image media type %q (allowed: image/png, image/jpeg, image/webp, image/gif)", detected)
	}
}

func isPNG(data []byte) bool {
	return len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
}

func isJPEG(data []byte) bool {
	return len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff
}

func isGIF(data []byte) bool {
	return len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a")))
}

func isWEBP(data []byte) bool {
	return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP"))
}

// AnalyzeImage validates the image bytes, dispatches a multimodal request using
// the configured wire format, bounds the response body, and fences the reply.
func (c *VisionClient) AnalyzeImage(ctx context.Context, req VisionRequest) (VisionResult, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return VisionResult{}, errors.New("vision: prompt is required")
	}
	mediaType, err := DetectVisionImageMediaType(req.Image)
	if err != nil {
		return VisionResult{}, err
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = c.cfg.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = defaultVisionMaxTokens
	}

	b64 := base64.StdEncoding.EncodeToString(req.Image)
	endpoint, payload, headers, err := c.buildWireRequest(mediaType, b64, prompt, strings.TrimSpace(req.System), maxTokens)
	if err != nil {
		return VisionResult{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return VisionResult{}, fmt.Errorf("vision: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return VisionResult{}, fmt.Errorf("vision: request failed: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxVisionResponseBytes+1))
	if err != nil {
		return VisionResult{}, fmt.Errorf("vision: read response: %w", err)
	}
	if len(raw) > MaxVisionResponseBytes {
		return VisionResult{}, fmt.Errorf("vision: response body exceeds %d byte limit", MaxVisionResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := sanitizeControlAndUTF8(strings.TrimSpace(string(raw)))
		if len(snippet) > 512 {
			snippet = cutUTF8Bytes(snippet, 512) + "…"
		}
		if snippet == "" {
			return VisionResult{}, fmt.Errorf("vision: HTTP %d", resp.StatusCode)
		}
		return VisionResult{}, fmt.Errorf("vision: HTTP %d: %s", resp.StatusCode, snippet)
	}

	text, model, usage, err := c.parseWireResponse(raw)
	if err != nil {
		return VisionResult{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return VisionResult{}, errors.New("vision: model returned empty analysis")
	}
	if model == "" {
		model = c.cfg.Model
	}
	return VisionResult{
		Text:      fenceBody(text),
		MediaType: mediaType,
		Model:     model,
		Usage:     usage,
	}, nil
}

func (c *VisionClient) buildWireRequest(mediaType, b64, prompt, system string, maxTokens int) (string, []byte, map[string]string, error) {
	headers := map[string]string{}
	dataURL := "data:" + mediaType + ";base64," + b64

	switch c.cfg.Format {
	case llm.FormatOpenAI, FormatOllama:
		base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
		if base == "" {
			if c.cfg.Format == FormatOllama {
				base = DefaultOllamaBaseURL
			} else {
				base = defaultOpenAIBaseURL
			}
		}
		endpoint := base
		if !strings.HasSuffix(endpoint, "/chat/completions") {
			endpoint += "/chat/completions"
		}

		messages := make([]map[string]any, 0, 2)
		if system != "" {
			messages = append(messages, map[string]any{
				"role":    "system",
				"content": system,
			})
		}
		messages = append(messages, map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": prompt},
				{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
			},
		})

		body := map[string]any{
			"model":    c.cfg.Model,
			"messages": messages,
		}
		if c.cfg.MaxTokensField == "max_completion_tokens" {
			body["max_completion_tokens"] = maxTokens
		} else {
			body["max_tokens"] = maxTokens
		}

		if c.cfg.AuthInjector == nil && c.cfg.TransportWrapper == nil {
			key := strings.TrimSpace(c.cfg.APIKey)
			if key == "" && c.cfg.Format == FormatOllama {
				key = ollamaPlaceholderKey
			}
			if key != "" {
				headers["Authorization"] = "Bearer " + key
			}
		}
		raw, err := json.Marshal(body)
		return endpoint, raw, headers, err

	case llm.FormatOpenAIResponses:
		base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
		if base == "" {
			base = defaultOpenAIBaseURL
		}
		endpoint := base
		if !strings.HasSuffix(endpoint, "/responses") {
			endpoint += "/responses"
		}

		body := map[string]any{
			"model":             c.cfg.Model,
			"max_output_tokens": maxTokens,
			"input": []map[string]any{
				{
					"role": "user",
					"content": []map[string]any{
						{"type": "input_text", "text": prompt},
						{"type": "input_image", "image_url": dataURL},
					},
				},
			},
		}
		if system != "" {
			body["instructions"] = system
		}
		if c.cfg.AuthInjector == nil && c.cfg.TransportWrapper == nil && strings.TrimSpace(c.cfg.APIKey) != "" {
			headers["Authorization"] = "Bearer " + strings.TrimSpace(c.cfg.APIKey)
		}
		raw, err := json.Marshal(body)
		return endpoint, raw, headers, err

	default: // Anthropic
		base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
		if base == "" {
			base = defaultAnthropicBaseURL
		}
		endpoint := base
		switch {
		case strings.HasSuffix(endpoint, "/v1/messages"):
		case strings.HasSuffix(endpoint, "/v1"):
			endpoint += "/messages"
		default:
			endpoint += "/v1/messages"
		}

		body := map[string]any{
			"model":      c.cfg.Model,
			"max_tokens": maxTokens,
			"messages": []map[string]any{
				{
					"role": "user",
					"content": []map[string]any{
						{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": mediaType,
								"data":       b64,
							},
						},
						{
							"type": "text",
							"text": prompt,
						},
					},
				},
			},
		}
		if system != "" {
			body["system"] = system
		}
		headers["anthropic-version"] = anthropicAPIVersion
		if c.cfg.AuthInjector == nil && c.cfg.TransportWrapper == nil && strings.TrimSpace(c.cfg.APIKey) != "" {
			headers["x-api-key"] = strings.TrimSpace(c.cfg.APIKey)
		}
		raw, err := json.Marshal(body)
		return endpoint, raw, headers, err
	}
}

func (c *VisionClient) parseWireResponse(raw []byte) (string, string, llm.Usage, error) {
	switch c.cfg.Format {
	case llm.FormatOpenAI, FormatOllama:
		var parsed struct {
			Model   string `json:"model"`
			Choices []struct {
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return "", "", llm.Usage{}, fmt.Errorf("vision: decode openai response: %w", err)
		}
		if len(parsed.Choices) == 0 {
			return "", parsed.Model, llm.Usage{}, errors.New("vision: openai response contained no choices")
		}
		text := extractOpenAIContent(parsed.Choices[0].Message.Content)
		usage := llm.Usage{
			InputTokens:     parsed.Usage.PromptTokens,
			OutputTokens:    parsed.Usage.CompletionTokens,
			CacheReadTokens: parsed.Usage.PromptTokensDetails.CachedTokens,
		}
		return text, parsed.Model, usage, nil

	case llm.FormatOpenAIResponses:
		var parsed struct {
			Model      string `json:"model"`
			OutputText string `json:"output_text"`
			Output     []struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Usage struct {
				InputTokens        int `json:"input_tokens"`
				OutputTokens       int `json:"output_tokens"`
				InputTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return "", "", llm.Usage{}, fmt.Errorf("vision: decode openai-responses payload: %w", err)
		}
		text := strings.TrimSpace(parsed.OutputText)
		if text == "" {
			var sb strings.Builder
			for _, item := range parsed.Output {
				for _, part := range item.Content {
					if (part.Type == "output_text" || part.Type == "text") && part.Text != "" {
						if sb.Len() > 0 {
							sb.WriteByte('\n')
						}
						sb.WriteString(part.Text)
					}
				}
			}
			text = sb.String()
		}
		usage := llm.Usage{
			InputTokens:     parsed.Usage.InputTokens,
			OutputTokens:    parsed.Usage.OutputTokens,
			CacheReadTokens: parsed.Usage.InputTokensDetails.CachedTokens,
		}
		return text, parsed.Model, usage, nil

	default: // Anthropic
		var parsed struct {
			Model   string `json:"model"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Usage struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return "", "", llm.Usage{}, fmt.Errorf("vision: decode anthropic response: %w", err)
		}
		var sb strings.Builder
		for _, block := range parsed.Content {
			if block.Type == "text" && block.Text != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(block.Text)
			}
		}
		usage := llm.Usage{
			InputTokens:      parsed.Usage.InputTokens,
			OutputTokens:     parsed.Usage.OutputTokens,
			CacheReadTokens:  parsed.Usage.CacheReadInputTokens,
			CacheWriteTokens: parsed.Usage.CacheCreationInputTokens,
		}
		return sb.String(), parsed.Model, usage, nil
	}
}

func extractOpenAIContent(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			if sb.Len() > 0 {
				sb.WriteByte('\n')
			}
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}
