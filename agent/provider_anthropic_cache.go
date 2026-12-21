// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
)

const anthropicMaxCacheBreakpoints = 4

// anthropicCacheTransport wraps an HTTP transport for Anthropic Messages API
// requests and ensures a moving ephemeral cache_control breakpoint sits on the
// last cacheable content block of the final message, respecting Anthropic's
// 4-breakpoint maximum and preserving any existing breakpoints.
type anthropicCacheTransport struct {
	base http.RoundTripper
}

func (t anthropicCacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if req == nil || req.Method != http.MethodPost || req.Body == nil {
		return base.RoundTrip(req)
	}
	raw, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}

	updated, changed := injectAnthropicMessageCacheBreakpoint(raw)
	if !changed {
		updated = raw
	}

	cloned := req.Clone(req.Context())
	cloned.Body = io.NopCloser(bytes.NewReader(updated))
	cloned.ContentLength = int64(len(updated))
	cloned.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(updated)), nil
	}
	return base.RoundTrip(cloned)
}

func injectAnthropicMessageCacheBreakpoint(raw []byte) ([]byte, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return raw, false
	}
	rawMsgs, ok := top["messages"]
	if !ok || len(rawMsgs) == 0 {
		return raw, false
	}

	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(rawMsgs, &messages); err != nil || len(messages) == 0 {
		return raw, false
	}

	// Count existing cache_control breakpoints across tools, system, and messages.
	breakpoints := countCacheControlsInRawArray(top["tools"])
	breakpoints += countCacheControlsInRawArray(top["system"])

	lastIdx := len(messages) - 1
	var lastBlocks []map[string]any
	lastContentIsString := false
	lastContentStr := ""

	for i, msg := range messages {
		rawContent := msg["content"]
		if len(rawContent) == 0 {
			continue
		}
		var blocks []map[string]any
		if err := json.Unmarshal(rawContent, &blocks); err == nil {
			for _, b := range blocks {
				if hasCacheControl(b) {
					breakpoints++
				}
			}
			if i == lastIdx {
				lastBlocks = blocks
			}
			continue
		}
		if i == lastIdx {
			var s string
			if err := json.Unmarshal(rawContent, &s); err == nil {
				lastContentIsString = true
				lastContentStr = s
			}
		}
	}

	if breakpoints >= anthropicMaxCacheBreakpoints {
		return raw, false
	}

	cacheCtrl := map[string]any{"type": "ephemeral"}
	modified := false

	if lastContentIsString {
		if lastContentStr == "" {
			return raw, false
		}
		encoded, err := json.Marshal([]map[string]any{{
			"type":          "text",
			"text":          lastContentStr,
			"cache_control": cacheCtrl,
		}})
		if err != nil {
			return raw, false
		}
		messages[lastIdx]["content"] = encoded
		modified = true
	} else if len(lastBlocks) > 0 {
		target := -1
		for i := len(lastBlocks) - 1; i >= 0; i-- {
			if isAnthropicCacheableBlock(lastBlocks[i]) {
				target = i
				break
			}
		}
		if target < 0 || hasCacheControl(lastBlocks[target]) {
			return raw, false
		}
		lastBlocks[target]["cache_control"] = cacheCtrl
		encoded, err := json.Marshal(lastBlocks)
		if err != nil {
			return raw, false
		}
		messages[lastIdx]["content"] = encoded
		modified = true
	}

	if !modified {
		return raw, false
	}
	encodedMsgs, err := json.Marshal(messages)
	if err != nil {
		return raw, false
	}
	top["messages"] = encodedMsgs
	out, err := json.Marshal(top)
	if err != nil {
		return raw, false
	}
	return out, true
}

func countCacheControlsInRawArray(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return 0
	}
	count := 0
	for _, item := range items {
		if hasCacheControl(item) {
			count++
		}
	}
	return count
}

func hasCacheControl(m map[string]any) bool {
	if m == nil {
		return false
	}
	v, ok := m["cache_control"]
	return ok && v != nil
}

func isAnthropicCacheableBlock(block map[string]any) bool {
	if block == nil {
		return false
	}
	typ, _ := block["type"].(string)
	switch typ {
	case "thinking", "redacted_thinking":
		return false
	case "text":
		text, _ := block["text"].(string)
		return text != ""
	case "tool_result", "tool_use", "image", "document":
		return true
	default:
		return typ != ""
	}
}
