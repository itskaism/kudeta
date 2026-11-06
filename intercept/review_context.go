// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// reviewTextLimit bounds the selected background text in the review envelope.
const reviewTextLimit = 4000

// BackgroundUserMessage is the only accepted background source: the current
// human message, bound explicitly by the application.
const BackgroundUserMessage = "user_message"

// ReviewBackground is background explicitly selected for one run. Generated
// worker summaries never qualify, and background can never override policy.
type ReviewBackground struct {
	Source    string `json:"source"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ReviewInput is everything the judge sees: the current call plus explicitly
// selected background. Execution history belongs to the separate audit record.
type ReviewInput struct {
	Version    int               `json:"version"`
	WorkingDir string            `json:"working_directory,omitempty"`
	Background *ReviewBackground `json:"background,omitempty"`
	Tool       string            `json:"tool_name"`
	Arguments  json.RawMessage   `json:"arguments"`
}

type reviewContextKey struct{}
type reviewEnvironment struct {
	workingDir string
	background ReviewBackground
}

// WithReviewContext binds the working directory and permitted background for
// one run. The raw turn transcript is never used as a fallback because it may
// carry the whole scheduler prompt.
func WithReviewContext(ctx context.Context, workingDir string, background ReviewBackground) context.Context {
	return context.WithValue(ctx, reviewContextKey{}, reviewEnvironment{workingDir, background})
}

// WithReviewWorkingDirectory replaces only the working directory and keeps any
// explicitly selected background. A chat run may be human-initiated or
// scheduled, so provenance is never inferred from the text.
func WithReviewWorkingDirectory(ctx context.Context, workingDir string) context.Context {
	env, _ := ctx.Value(reviewContextKey{}).(reviewEnvironment)
	env.workingDir = workingDir
	return context.WithValue(ctx, reviewContextKey{}, env)
}

// BuildReviewInput assembles envelope version 4 for one call. The arguments are
// copied so later mutation by the caller cannot change the review input.
func BuildReviewInput(ctx context.Context, tool string, arguments json.RawMessage) (ReviewInput, error) {
	if !json.Valid(arguments) {
		return ReviewInput{}, fmt.Errorf("tool arguments are not valid JSON")
	}
	in := ReviewInput{Version: 4, Tool: tool, Arguments: append(json.RawMessage(nil), arguments...)}
	if env, ok := ctx.Value(reviewContextKey{}).(reviewEnvironment); ok {
		in.WorkingDir = env.workingDir
		background := env.background
		if background.Source == BackgroundUserMessage && strings.TrimSpace(background.Text) != "" {
			var cut bool
			background.Text, cut = bounded(background.Text, reviewTextLimit)
			background.Truncated = background.Truncated || cut
			in.Background = &background
		}
	}
	return in, nil
}
