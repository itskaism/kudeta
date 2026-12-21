// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

// Tools exposes the captured traffic to work agents, so they interrogate what was
// already recorded instead of curling it again.
func (t *Traffic) Tools() []actool.CoreTool {
	allow := func(context.Context, json.RawMessage, permission.Context) permission.Decision {
		return permission.Allowed()
	}
	readOnly := func(json.RawMessage) bool { return true }
	concurrent := func(json.RawMessage) bool { return true }

	search := actool.Build(actool.Spec{
		Name:        "traffic_search",
		Description: TrafficSearchDescription,
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"host":          map[string]any{"type": "string", "description": "Filter by host (required; e.g. '107.172.96.177', '107.172.96.177:8082', or 'http://107.172.96.177:8082/path')"},
				"contains":      map[string]any{"type": "string", "description": "URL substring filter (optional, e.g. 'api' / 'login')"},
				"body_contains": map[string]any{"type": "string", "description": "Full-text body search (optional, at least 3 characters); matches request/response headers and bodies, e.g. 'password' / 'root:x:0' / 'internal test'"},
				"limit":         map[string]any{"type": "integer", "description": "Page size, default 3, max 10"},
				"page":          map[string]any{"type": "integer", "description": "Page number starting at 0, default 0 (paginated by ts descending)"},
			},
			"required": []any{"host"},
		},
		ReadOnly:    readOnly,
		Concurrent:  concurrent,
		Permissions: allow,
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var args struct {
				Host, Contains string
				BodyContains   string `json:"body_contains"`
				Limit          int
				Page           int
			}
			_ = json.Unmarshal(in, &args)
			if strings.TrimSpace(args.Host) == "" {
				return actool.Errorf("host is a required parameter: specify a bare host, host:port, or full URL to avoid a full-database scan."), nil
			}
			rows, err := t.query(args.Host, args.Contains, args.BodyContains, args.Page, args.Limit)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(rows) == 0 {
				return actool.Text("No matching traffic."), nil
			}
			// Only what locates a record plus status/length: no response content.
			type liteRow struct {
				ID      string `json:"id"`
				Method  string `json:"method"`
				URL     string `json:"url"`
				Status  int    `json:"status"`
				RespLen int    `json:"resp_len"`
			}
			lite := make([]liteRow, 0, len(rows))
			for _, row := range rows {
				lite = append(lite, liteRow{ID: row.ID, Method: row.Method, URL: row.URL, Status: row.Status, RespLen: row.RespLen})
			}
			encoded, _ := json.Marshal(lite)
			return actool.Text(string(encoded)), nil
		},
	})

	get := actool.Build(actool.Spec{
		Name:        "traffic_get",
		Description: "Fetch the raw request/response of one captured traffic record by id (truncated when too large). Use together with traffic_search to avoid re-curling.",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string", "description": "the id returned by traffic_search"}},
			"required":   []any{"id"},
		},
		ReadOnly:    readOnly,
		Concurrent:  concurrent,
		Permissions: allow,
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var args struct{ ID string }
			_ = json.Unmarshal(in, &args)
			req, resp, err := t.Get(args.ID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text("=== REQUEST ===\n" + clip(req, 2500) + "\n\n=== RESPONSE ===\n" + clip(resp, 4000)), nil
		},
	})

	blob := actool.Build(actool.Spec{
		Name:        "traffic_blob",
		Description: "Read oversized request/response bodies in segments. Anything traffic_get shows as '…[truncated] @blob sha256:<hash>' lives here; pass that hash in to fetch the full content. Returns at most 8KB per call; use offset to keep reading further (the result reports the total length). Suited to browsing backup files, source-code leaks, large JSON exports, and other responses beyond the inline threshold.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"hash":   map[string]any{"type": "string", "description": "the 64-character hex value after @blob sha256: in traffic_get"},
				"offset": map[string]any{"type": "integer", "description": "starting byte offset, default 0"},
				"length": map[string]any{"type": "integer", "description": "bytes to read this call, default and max 8192"},
			},
			"required": []any{"hash"},
		},
		ReadOnly:    readOnly,
		Concurrent:  concurrent,
		Permissions: allow,
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var args struct {
				Hash   string
				Offset int64
				Length int64
			}
			_ = json.Unmarshal(in, &args)
			if args.Length <= 0 || args.Length > maxBlobRead {
				args.Length = maxBlobRead
			}
			t.Flush()
			data, total, err := t.BlobRange(args.Hash, args.Offset, args.Length)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(data) == 0 {
				return actool.Text(fmt.Sprintf("Offset %d is beyond the content length (total %d bytes).", args.Offset, total)), nil
			}
			head := fmt.Sprintf("[offset=%d chunk=%d total=%d]\n", args.Offset, len(data), total)
			if isBinaryBody("", data) {
				return actool.Text(head + "Binary content; first 512 bytes shown as hex:\n" + hex.EncodeToString(clipBytes(data, 512))), nil
			}
			return actool.Text(head + truncateUTF8(data, len(data))), nil
		},
	})

	passive := actool.Build(actool.Spec{
		Name:        "traffic_passive_scan",
		Description: "Run a zero-packet passive security scan over already-captured traffic in the local store (no extra network requests are sent). Detects leaked secrets (redacted), risky CORS with credentials, server stack traces and SQL errors, insecure HTTPS session cookies, exposed .env/.git/config or SourceMap headers, and JWTs in URL query parameters. Results are deduplicated by rule, host, and path template with representative exchange_id for follow-up via traffic_get.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"host":         map[string]any{"type": "string", "description": "Optional host filter (bare host, host:port, or full URL)"},
				"task_id":      map[string]any{"type": "integer", "description": "Optional task id to restrict scan to exchanges captured under that task"},
				"min_severity": map[string]any{"type": "string", "enum": []any{"high", "medium", "low", "info"}, "description": "Optional minimum severity filter: high, medium, low, or info (default info)"},
				"limit":        map[string]any{"type": "integer", "description": "Maximum deduplicated findings to return (default 50, max 200)"},
			},
		},
		ReadOnly:    readOnly,
		Concurrent:  concurrent,
		Permissions: allow,
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var args PassiveScanOptions
			if len(in) > 0 {
				if err := json.Unmarshal(in, &args); err != nil {
					return actool.Errorf(fmt.Sprintf("invalid arguments: %v", err)), nil
				}
			}
			findings, err := t.PassiveScan(ctx, args)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(findings) == 0 {
				return actool.Text("No passive security findings detected."), nil
			}
			encoded, err := json.Marshal(findings)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(string(encoded)), nil
		},
	})

	return []actool.CoreTool{search, get, blob, passive}
}

// SeedToolMetas builds the tools on a zero receiver for catalog seeding; only the
// metadata is used there.
func SeedToolMetas() []actool.CoreTool { return (&Traffic{}).Tools() }

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n... [truncated, %d bytes total; full content in the traffic file tree] ...", len(s))
}
