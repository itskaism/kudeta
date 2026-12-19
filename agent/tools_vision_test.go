// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

func TestInspectImageToolHappyPathAndStructuredOutput(t *testing.T) {
	work := t.TempDir()
	imgDir := filepath.Join(work, "screenshots")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	imgBytes := samplePNG()
	imgPath := filepath.Join(imgDir, "login.png")
	if err := os.WriteFile(imgPath, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var authHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model": "gpt-4o",
			"choices": [{"message": {"content": "Username and password inputs plus /api/auth/login submit action"}}]
		}`))
	}))
	defer srv.Close()

	cfgProvider := func() (Config, bool) {
		return Config{
			Format:  llm.FormatOpenAI,
			BaseURL: srv.URL + "/v1",
			Model:   "gpt-4o",
			AuthInjector: func(req *http.Request) error {
				req.Header.Set("Authorization", "Bearer tool-oauth-token")
				return nil
			},
		}, true
	}

	tool := InspectImageTool(cfgProvider, work)
	if tool.Name() != "inspect_image" {
		t.Fatalf("tool name = %q, want inspect_image", tool.Name())
	}

	res, err := tool.Call(context.Background(), json.RawMessage(`{"path":"screenshots/login.png","question":"List visible login endpoints and fields"}`), nil)
	if err != nil {
		t.Fatalf("tool.Call error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned error result: %s", res.Flatten())
	}
	if authHeader != "Bearer tool-oauth-token" {
		t.Fatalf("OAuth header = %q, want Bearer tool-oauth-token", authHeader)
	}

	var parsed struct {
		Path      string `json:"path"`
		MediaType string `json:"media_type"`
		Bytes     int    `json:"bytes"`
		Model     string `json:"model"`
		Analysis  string `json:"analysis"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &parsed); err != nil {
		t.Fatalf("decode tool output: %v; raw=%s", err, res.Flatten())
	}
	if parsed.Path != "screenshots/login.png" || parsed.MediaType != "image/png" || parsed.Bytes != len(imgBytes) || parsed.Model != "gpt-4o" {
		t.Fatalf("unexpected structured metadata: %+v", parsed)
	}
	if !strings.HasPrefix(parsed.Analysis, untrustedOpen) || !strings.HasSuffix(parsed.Analysis, untrustedClose) {
		t.Fatalf("analysis not fenced: %q", parsed.Analysis)
	}
	if !strings.Contains(parsed.Analysis, "/api/auth/login") {
		t.Fatalf("analysis content missing: %q", parsed.Analysis)
	}
}

func TestInspectImageToolSecurityRejections(t *testing.T) {
	work := t.TempDir()
	outside := t.TempDir()

	// Valid image stored outside workspace.
	outsidePNG := filepath.Join(outside, "secret.png")
	if err := os.WriteFile(outsidePNG, samplePNG(), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink inside workspace escaping to outsidePNG.
	escapeLink := filepath.Join(work, "escape.png")
	if err := os.Symlink(outsidePNG, escapeLink); err != nil {
		t.Fatal(err)
	}
	// Valid PNG inside workspace for absolute-path check.
	insidePNG := filepath.Join(work, "inside.png")
	if err := os.WriteFile(insidePNG, samplePNG(), 0o600); err != nil {
		t.Fatal(err)
	}
	// Disguised SVG inside workspace.
	fakePNG := filepath.Join(work, "disguised.png")
	if err := os.WriteFile(fakePNG, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Oversized (> 5 MiB) PNG inside workspace.
	big := make([]byte, MaxVisionImageBytes+1)
	copy(big, samplePNG())
	bigPNG := filepath.Join(work, "huge.png")
	if err := os.WriteFile(bigPNG, big, 0o600); err != nil {
		t.Fatal(err)
	}
	// Subdirectory inside workspace.
	if err := os.Mkdir(filepath.Join(work, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tool := InspectImageTool(func() (Config, bool) {
		return Config{
			Format:  llm.FormatOpenAI,
			BaseURL: srv.URL + "/v1",
			APIKey:  "sk-test",
			Model:   "gpt-4o",
		}, true
	}, work)

	cases := []struct {
		name      string
		input     map[string]string
		wantSubstr string
	}{
		{
			name:       "symlink_escape",
			input:      map[string]string{"path": "escape.png", "question": "read it"},
			wantSubstr: "workspace",
		},
		{
			name:       "dotdot_traversal",
			input:      map[string]string{"path": "../secret.png", "question": "read it"},
			wantSubstr: "escapes workspace",
		},
		{
			name:       "nested_dotdot_traversal",
			input:      map[string]string{"path": "subdir/../../secret.png", "question": "read it"},
			wantSubstr: "escapes workspace",
		},
		{
			name:       "outside_absolute_path_rejected",
			input:      map[string]string{"path": outsidePNG, "question": "read it"},
			wantSubstr: "escapes workspace",
		},
		{
			name:       "absolute_dotdot_escape_rejected",
			input:      map[string]string{"path": filepath.Join(work, "subdir", "..", "..", "secret.png"), "question": "read it"},
			wantSubstr: "escapes workspace",
		},
		{
			name:       "absolute_symlink_escape_rejected",
			input:      map[string]string{"path": escapeLink, "question": "read it"},
			wantSubstr: "workspace",
		},
		{
			name:       "magic_bytes_rejected",
			input:      map[string]string{"path": "disguised.png", "question": "read it"},
			wantSubstr: "unsupported image media type",
		},
		{
			name:       "oversized_file_rejected",
			input:      map[string]string{"path": "huge.png", "question": "read it"},
			wantSubstr: "exceeds",
		},
		{
			name:       "directory_rejected",
			input:      map[string]string{"path": "subdir", "question": "read it"},
			wantSubstr: "not a regular file",
		},
		{
			name:       "empty_question_rejected",
			input:      map[string]string{"path": "inside.png", "question": "   "},
			wantSubstr: "question",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.input)
			res, err := tool.Call(context.Background(), raw, &actool.ToolContext{WorkingDir: work})
			if err != nil {
				t.Fatalf("unexpected transport error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected tool error for %s, got success: %s", tc.name, res.Flatten())
			}
			if !strings.Contains(strings.ToLower(res.Flatten()), strings.ToLower(tc.wantSubstr)) {
				t.Fatalf("error = %q, want substring %q", res.Flatten(), tc.wantSubstr)
			}
		})
	}

	if hits.Load() != 0 {
		t.Fatalf("vision endpoint hit %d times during rejected calls, want 0", hits.Load())
	}
}

func TestInspectImageToolToolContextOverridesWorkdir(t *testing.T) {
	defaultWork := t.TempDir()
	tcWork := t.TempDir()
	if err := os.WriteFile(filepath.Join(tcWork, "cap.gif"), sampleGIF(), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-5","output_text":"Animated banner"}`))
	}))
	defer srv.Close()

	tool := InspectImageTool(func() (Config, bool) {
		return Config{
			Format:  llm.FormatOpenAIResponses,
			BaseURL: srv.URL + "/v1",
			APIKey:  "sk-test",
			Model:   "gpt-5",
		}, true
	}, defaultWork)

	res, err := tool.Call(context.Background(), json.RawMessage(`{"path":"cap.gif","question":"describe"}`), &actool.ToolContext{WorkingDir: tcWork})
	if err != nil || res.IsError {
		t.Fatalf("Call with ToolContext.WorkingDir failed: err=%v res=%s", err, res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "Animated banner") || !strings.Contains(res.Flatten(), "image/gif") {
		t.Fatalf("unexpected result: %s", res.Flatten())
	}
}

func TestInspectImageToolAcceptsWorkspaceContainedAbsolutePathAndReportsUsage(t *testing.T) {
	work := t.TempDir()
	uploadsDir := filepath.Join(work, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	imgBytes := samplePNG()
	absImg := filepath.Join(uploadsDir, "shot.png")
	if err := os.WriteFile(absImg, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model": "gpt-4o",
			"choices": [{"message": {"content": "Dashboard screenshot showing admin panel"}}],
			"usage": {"prompt_tokens": 321, "completion_tokens": 45}
		}`))
	}))
	defer srv.Close()

	var seenTaskID int64
	var seenUsage llm.Usage
	tool := InspectImageToolWithOptions(InspectImageOptions{
		Workdir: work,
		ConfigProvider: func(ctx context.Context) (Config, bool) {
			seenTaskID = RunInfoFrom(ctx).TaskID
			return Config{
				Format:  llm.FormatOpenAI,
				BaseURL: srv.URL + "/v1",
				APIKey:  "sk-test",
				Model:   "gpt-4o",
			}, true
		},
		OnUsage: func(_ context.Context, res VisionResult) {
			seenUsage = res.Usage
		},
	})

	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 77, AgentKey: "mainagent"})
	raw, _ := json.Marshal(map[string]string{"path": absImg, "question": "Describe the screen"})
	res, err := tool.Call(ctx, raw, &actool.ToolContext{WorkingDir: work})
	if err != nil || res.IsError {
		t.Fatalf("expected absolute workspace path to succeed: err=%v res=%s", err, res.Flatten())
	}
	var parsed struct {
		Path     string `json:"path"`
		Analysis string `json:"analysis"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &parsed); err != nil {
		t.Fatalf("decode output: %v (%s)", err, res.Flatten())
	}
	if parsed.Path != "uploads/shot.png" {
		t.Fatalf("normalized path = %q, want uploads/shot.png", parsed.Path)
	}
	if seenTaskID != 77 {
		t.Fatalf("ConfigProvider saw TaskID=%d, want 77", seenTaskID)
	}
	if seenUsage.InputTokens != 321 || seenUsage.OutputTokens != 45 {
		t.Fatalf("OnUsage saw %+v, want 321/45", seenUsage)
	}
}
