// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Autumn-27/norma/transcript"
)

func xaiModelRejectsReasoningEffort(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return m == "grok-build" || m == "grok-build-0.1" || strings.HasSuffix(m, "-reasoning")
}

func applyXAIOAuthHeaders(req *http.Request, creds Credentials) {
	token := strings.TrimSpace(creds.AccessToken)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sid := strings.TrimSpace(transcript.SessionIDFrom(req.Context())); sid != "" {
		if req.Header.Get("x-grok-conv-id") == "" {
			req.Header.Set("x-grok-conv-id", sid)
		}
	}
}

func xaiOAuthRoundTrip(req *http.Request, creds Credentials, base http.RoundTripper) (*http.Response, error) {
	applyAPIEndpoint(req, creds.APIEndpoint)
	applyXAIOAuthHeaders(req, creds)

	if req.Method == http.MethodPost && req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		updated, changed := shapeXAIBody(raw)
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

func shapeXAIBody(raw []byte) ([]byte, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return raw, false
	}
	model, _ := body["model"].(string)
	if !xaiModelRejectsReasoningEffort(model) {
		return raw, false
	}
	changed := false
	if _, ok := body["reasoning"]; ok {
		delete(body, "reasoning")
		changed = true
	}
	if _, ok := body["reasoning_effort"]; ok {
		delete(body, "reasoning_effort")
		changed = true
	}
	if !changed {
		return raw, false
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return raw, false
	}
	return encoded, true
}
