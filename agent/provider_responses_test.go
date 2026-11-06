// SPDX-License-Identifier: AGPL-3.0-or-later
// openai-responses wiring: format, endpoint reduction, defaults, construction.

package agent

import (
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestProviderResponsesFormat(t *testing.T) {
	c := ConfigFrom("openai-responses", "", "https://gw.example/v1/responses/", "sk-x", "")
	if c.Format != llm.FormatOpenAIResponses {
		t.Fatalf("format = %v, want openai-responses", c.Format)
	}
	if c.BaseURL != "https://gw.example/v1" {
		t.Fatalf("base URL = %q, want the endpoint suffix and slash gone", c.BaseURL)
	}
	if c.Model != "gpt-5" {
		t.Fatalf("default model = %q", c.Model)
	}
	if c.Provider() != "openai-responses" {
		t.Fatalf("provider name = %q", c.Provider())
	}
	if !c.Stream {
		t.Fatal("streaming should default on")
	}
	if _, err := c.NewProvider(); err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
}

func TestProviderNamesRoundTripFormats(t *testing.T) {
	cases := map[string]string{
		"anthropic":        "anthropic",
		"openai":           "openai",
		"openai-responses": "openai-responses",
		"ollama":           "ollama",
		"unknown":          "anthropic",
	}
	for input, want := range cases {
		if got := ConfigFrom(input, "m", "", "k", "").Provider(); got != want {
			t.Errorf("ConfigFrom(%q).Provider() = %q, want %q", input, got, want)
		}
	}
}
