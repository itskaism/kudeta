// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

// Minimal valid headers/payloads for each supported raster image format.
func samplePNG() []byte {
	return []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}
}

func sampleJPEG() []byte {
	return []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xff, 0xd9}
}

func sampleGIF() []byte {
	return []byte{'G', 'I', 'F', '8', '9', 'a', 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x3b}
}

func sampleWEBP() []byte {
	return []byte{'R', 'I', 'F', 'F', 0x10, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' ', 0x00, 0x00, 0x00, 0x00}
}

func TestDetectVisionImageMediaType(t *testing.T) {
	allowed := []struct {
		name string
		data []byte
		want string
	}{
		{"png", samplePNG(), "image/png"},
		{"jpeg", sampleJPEG(), "image/jpeg"},
		{"gif", sampleGIF(), "image/gif"},
		{"webp", sampleWEBP(), "image/webp"},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DetectVisionImageMediaType(tc.data)
			if err != nil {
				t.Fatalf("DetectVisionImageMediaType(%s): %v", tc.name, err)
			}
			if got != tc.want {
				t.Fatalf("media type = %q, want %q", got, tc.want)
			}
		})
	}

	rejected := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{"html", []byte(`<!doctype html><html><body>not an image</body></html>`)},
		{"pdf", []byte(`%PDF-1.7 fake document`)},
		{"plain text", []byte(`just some text pretending to be png`)},
		{"elf binary", []byte{0x7f, 'E', 'L', 'F', 0x02, 0x01, 0x01, 0x00}},
	}
	for _, tc := range rejected {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if got, err := DetectVisionImageMediaType(tc.data); err == nil {
				t.Fatalf("expected error for %s, got media type %q", tc.name, got)
			}
		})
	}
}

func TestVisionClientRejectsOversizedAndInvalidBeforeHTTP(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client, err := NewVisionClient(Config{
		Format:  llm.FormatAnthropic,
		BaseURL: srv.URL,
		APIKey:  "sk-test",
		Model:   "claude-sonnet",
	})
	if err != nil {
		t.Fatal(err)
	}

	oversized := make([]byte, MaxVisionImageBytes+1)
	copy(oversized, samplePNG())
	if _, err := client.AnalyzeImage(context.Background(), VisionRequest{
		Image:  oversized,
		Prompt: "describe",
	}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized error = %v, want size limit error", err)
	}

	if _, err := client.AnalyzeImage(context.Background(), VisionRequest{
		Image:  []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
		Prompt: "describe",
	}); err == nil || !strings.Contains(err.Error(), "unsupported image media type") {
		t.Fatalf("svg error = %v, want unsupported media type", err)
	}

	if hits.Load() != 0 {
		t.Fatalf("server received %d requests for invalid images, want 0", hits.Load())
	}
}

func TestVisionClientAnthropicWireFormat(t *testing.T) {
	img := samplePNG()
	wantB64 := base64.StdEncoding.EncodeToString(img)

	var gotPath, gotVersion, gotKey string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("anthropic-version")
		gotKey = r.Header.Get("x-api-key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model": "claude-sonnet-4",
			"content": [{"type": "text", "text": "Login form\u0000\u0007 with CSRF token"}],
			"usage": {"input_tokens": 120, "output_tokens": 35}
		}`))
	}))
	defer srv.Close()

	client, err := NewVisionClient(Config{
		Format:  llm.FormatAnthropic,
		BaseURL: srv.URL,
		APIKey:  "sk-ant-test",
		Model:   "claude-sonnet-4",
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := client.AnalyzeImage(context.Background(), VisionRequest{
		Image:  img,
		Prompt: "What form fields are visible?",
		System: "Describe UI only.",
	})
	if err != nil {
		t.Fatalf("AnalyzeImage: %v", err)
	}

	if gotPath != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages", gotPath)
	}
	if gotVersion != "2023-06-01" {
		t.Fatalf("anthropic-version = %q, want 2023-06-01", gotVersion)
	}
	if gotKey != "sk-ant-test" {
		t.Fatalf("x-api-key = %q, want sk-ant-test", gotKey)
	}
	if gotBody["system"] != "Describe UI only." {
		t.Fatalf("system = %v", gotBody["system"])
	}

	msgs := gotBody["messages"].([]any)
	content := msgs[0].(map[string]any)["content"].([]any)
	imgBlock := content[0].(map[string]any)
	src := imgBlock["source"].(map[string]any)
	if imgBlock["type"] != "image" || src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] != wantB64 {
		t.Fatalf("unexpected anthropic image block: %#v", imgBlock)
	}
	txtBlock := content[1].(map[string]any)
	if txtBlock["type"] != "text" || txtBlock["text"] != "What form fields are visible?" {
		t.Fatalf("unexpected anthropic text block: %#v", txtBlock)
	}

	if res.MediaType != "image/png" || res.Model != "claude-sonnet-4" {
		t.Fatalf("result metadata: %+v", res)
	}
	if res.Usage.InputTokens != 120 || res.Usage.OutputTokens != 35 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if !strings.HasPrefix(res.Text, untrustedOpen) || !strings.HasSuffix(res.Text, untrustedClose) {
		t.Fatalf("reply not fenced: %q", res.Text)
	}
	if strings.ContainsRune(res.Text, 0) || strings.ContainsRune(res.Text, 0x07) {
		t.Fatalf("control bytes survived sanitization: %q", res.Text)
	}
	if !strings.Contains(res.Text, "Login form") || !strings.Contains(res.Text, "with CSRF token") {
		t.Fatalf("missing sanitized reply text: %q", res.Text)
	}
}

func TestVisionClientOpenAIAndOllamaWireFormat(t *testing.T) {
	img := sampleJPEG()
	wantDataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(img)

	for _, tc := range []struct {
		name           string
		format         llm.Format
		apiKey         string
		maxTokensField string
		wantAuth       string
		wantMaxKey     string
		responseBody   string
	}{
		{
			name:           "openai_string_content",
			format:         llm.FormatOpenAI,
			apiKey:         "sk-openai",
			maxTokensField: "max_completion_tokens",
			wantAuth:       "Bearer sk-openai",
			wantMaxKey:     "max_completion_tokens",
			responseBody:   `{"model":"gpt-4o","choices":[{"message":{"content":"Dashboard header visible"}}],"usage":{"prompt_tokens":90,"completion_tokens":18}}`,
		},
		{
			name:         "ollama_keyless_array_content",
			format:       FormatOllama,
			apiKey:       "",
			wantAuth:     "Bearer " + ollamaPlaceholderKey,
			wantMaxKey:   "max_tokens",
			responseBody: `{"model":"llava","choices":[{"message":{"content":[{"type":"text","text":"Admin panel"}]}}],"usage":{"prompt_tokens":44,"completion_tokens":9}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotAuth string
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &gotBody)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.responseBody))
			}))
			defer srv.Close()

			client, err := NewVisionClient(Config{
				Format:         tc.format,
				BaseURL:        srv.URL + "/v1",
				APIKey:         tc.apiKey,
				Model:          "vision-model",
				MaxTokensField: tc.maxTokensField,
			})
			if err != nil {
				t.Fatal(err)
			}

			res, err := client.AnalyzeImage(context.Background(), VisionRequest{
				Image:  img,
				Prompt: "Inspect screenshot",
			})
			if err != nil {
				t.Fatalf("AnalyzeImage: %v", err)
			}
			if gotPath != "/v1/chat/completions" {
				t.Fatalf("path = %q, want /v1/chat/completions", gotPath)
			}
			if gotAuth != tc.wantAuth {
				t.Fatalf("Authorization = %q, want %q", gotAuth, tc.wantAuth)
			}
			if _, ok := gotBody[tc.wantMaxKey]; !ok {
				t.Fatalf("missing %s in body: %#v", tc.wantMaxKey, gotBody)
			}
			msgs := gotBody["messages"].([]any)
			content := msgs[0].(map[string]any)["content"].([]any)
			if content[0].(map[string]any)["type"] != "text" {
				t.Fatalf("content[0] = %#v", content[0])
			}
			imgPart := content[1].(map[string]any)
			imgURL := imgPart["image_url"].(map[string]any)["url"]
			if imgPart["type"] != "image_url" || imgURL != wantDataURL {
				t.Fatalf("image_url part = %#v", imgPart)
			}
			if !strings.HasPrefix(res.Text, untrustedOpen) || !strings.HasSuffix(res.Text, untrustedClose) {
				t.Fatalf("reply not fenced: %q", res.Text)
			}
			if res.MediaType != "image/jpeg" {
				t.Fatalf("media type = %q, want image/jpeg", res.MediaType)
			}
		})
	}
}

func TestVisionClientOpenAIResponsesWireFormat(t *testing.T) {
	img := sampleWEBP()
	wantDataURL := "data:image/webp;base64," + base64.StdEncoding.EncodeToString(img)

	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model": "gpt-5",
			"output": [{"type":"message","content":[{"type":"output_text","text":"Stack trace exposes /srv/app/config.yml"}]}],
			"usage": {"input_tokens": 210, "output_tokens": 24}
		}`))
	}))
	defer srv.Close()

	client, err := NewVisionClient(Config{
		Format:  llm.FormatOpenAIResponses,
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-resp",
		Model:   "gpt-5",
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := client.AnalyzeImage(context.Background(), VisionRequest{
		Image:  img,
		Prompt: "Any error paths shown?",
		System: "Extract paths only.",
	})
	if err != nil {
		t.Fatalf("AnalyzeImage: %v", err)
	}
	if gotPath != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", gotPath)
	}
	if gotAuth != "Bearer sk-resp" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotBody["instructions"] != "Extract paths only." {
		t.Fatalf("instructions = %v", gotBody["instructions"])
	}

	input := gotBody["input"].([]any)
	content := input[0].(map[string]any)["content"].([]any)
	textPart := content[0].(map[string]any)
	imgPart := content[1].(map[string]any)
	if textPart["type"] != "input_text" || textPart["text"] != "Any error paths shown?" {
		t.Fatalf("text part = %#v", textPart)
	}
	if imgPart["type"] != "input_image" || imgPart["image_url"] != wantDataURL {
		t.Fatalf("image part = %#v", imgPart)
	}
	if !strings.Contains(res.Text, "/srv/app/config.yml") || !strings.HasPrefix(res.Text, untrustedOpen) {
		t.Fatalf("fenced text = %q", res.Text)
	}
	if res.Usage.InputTokens != 210 || res.Usage.OutputTokens != 24 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

func TestVisionClientOAuthInjectorSessionHeaderAndResponseBounds(t *testing.T) {
	img := sampleGIF()

	t.Run("oauth_and_session_header", func(t *testing.T) {
		var gotAuth, gotAPIKey, gotSession, gotCustom string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotAPIKey = r.Header.Get("x-api-key")
			gotSession = r.Header.Get("x-session-id")
			gotCustom = r.Header.Get("anthropic-beta")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"claude-sonnet-4","content":[{"type":"text","text":"CAPTCHA image"}]}`))
		}))
		defer srv.Close()

		var injected atomic.Int32
		client, err := NewVisionClient(Config{
			Format:           llm.FormatAnthropic,
			BaseURL:          srv.URL,
			Model:            "claude-sonnet-4",
			SessionHeaderKey: "x-session-id",
			AuthInjector: func(req *http.Request) error {
				injected.Add(1)
				req.Header.Set("Authorization", "Bearer oauth-access-token")
				req.Header.Set("anthropic-beta", "oauth-2025-04-20")
				return nil
			},
		})
		if err != nil {
			t.Fatalf("NewVisionClient with AuthInjector: %v", err)
		}

		ctx := transcript.WithSessionID(context.Background(), "sess-vision-99")
		res, err := client.AnalyzeImage(ctx, VisionRequest{Image: img, Prompt: "read image"})
		if err != nil {
			t.Fatalf("AnalyzeImage: %v", err)
		}
		if injected.Load() != 1 {
			t.Fatalf("AuthInjector called %d times, want 1", injected.Load())
		}
		if gotAuth != "Bearer oauth-access-token" || gotCustom != "oauth-2025-04-20" {
			t.Fatalf("OAuth headers = auth:%q beta:%q", gotAuth, gotCustom)
		}
		if gotAPIKey != "" {
			t.Fatalf("x-api-key leaked alongside OAuth: %q", gotAPIKey)
		}
		if gotSession != "sess-vision-99" {
			t.Fatalf("session header = %q, want sess-vision-99", gotSession)
		}
		if !strings.Contains(res.Text, "CAPTCHA image") {
			t.Fatalf("unexpected text: %q", res.Text)
		}
	})

	t.Run("response_size_cap", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(bytes.Repeat([]byte("a"), MaxVisionResponseBytes+512))
		}))
		defer srv.Close()

		client, err := NewVisionClient(Config{
			Format:  llm.FormatOpenAI,
			BaseURL: srv.URL,
			APIKey:  "sk-test",
			Model:   "gpt-4o",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.AnalyzeImage(context.Background(), VisionRequest{Image: img, Prompt: "inspect"}); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("oversized response error = %v, want exceeds error", err)
		}
	})

	t.Run("quota_429_upgraded_to_402", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota: credit balance exhausted"}}`))
		}))
		defer srv.Close()

		client, err := NewVisionClient(Config{
			Format:  llm.FormatOpenAI,
			BaseURL: srv.URL,
			APIKey:  "sk-test",
			Model:   "gpt-4o",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.AnalyzeImage(context.Background(), VisionRequest{Image: img, Prompt: "inspect"}); err == nil || !strings.Contains(err.Error(), "HTTP 402") {
			t.Fatalf("quota error = %v, want HTTP 402 from quotaAwareTransport", err)
		}
	})
}
