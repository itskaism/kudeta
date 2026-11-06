// SPDX-License-Identifier: AGPL-3.0-or-later
// End to end: the capture rides the context through the real SDK provider and
// stores exactly the bytes the server received.

package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/llmrec"
)

func TestProviderCaptureReachesHTTPTransport(t *testing.T) {
	frames := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_e2e","usage":{"input_tokens":9,"output_tokens":1}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var path, serverSaw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("server read: %v", err)
		}
		serverSaw = string(body)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, frames)
	}))
	defer srv.Close()

	prov, err := (Config{
		Format:  llm.FormatAnthropic,
		BaseURL: srv.URL,
		APIKey:  "k",
		Model:   "claude-e2e",
	}).NewProvider()
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	ctx, capt := llmrec.NewCapture(context.Background())
	req := llm.CompletionRequest{
		System:   []string{"scan"},
		Messages: []llm.Message{{Role: "user", Content: []llm.ContentBlock{{Type: "text", Text: "start"}}}},
		Tools: []llm.ToolSchema{{
			Name:        "curl",
			Description: "fetch a URL",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}},
		}},
		MaxTokens: 2048,
	}

	var answer strings.Builder
	for ev, err := range prov.Stream(ctx, req) {
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		if ev.Type == llm.SETextDelta {
			answer.WriteString(ev.Text)
		}
	}
	if answer.String() != "world" {
		t.Fatalf("answer = %q, delivery was altered", answer.String())
	}
	if path != "/v1/messages" {
		t.Fatalf("path = %q", path)
	}

	raw := capt.RawRequest()
	if raw == "" {
		t.Fatal("no request captured: the context never reached the transport")
	}
	if raw != serverSaw {
		t.Fatalf("captured request differs from the wire:\n got %q\nsaw %q", raw, serverSaw)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("captured request is not JSON: %v\n%s", err, raw)
	}
	if body["model"] != "claude-e2e" || body["stream"] != true {
		t.Fatalf("model/stream = %v/%v", body["model"], body["stream"])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	first, _ := tools[0].(map[string]any)
	if first["description"] != "fetch a URL" || first["input_schema"] == nil {
		t.Fatalf("tool schema lost: %v", first)
	}
	if capt.RawResponse() != frames {
		t.Fatalf("RawResponse differs from the stream:\n got %q\nwant %q", capt.RawResponse(), frames)
	}
}
