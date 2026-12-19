// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/scope"
)

// Only adapters implemented here can satisfy this private interface. A tool's
// name, catalog description or MCP annotations cannot grant network authority.
type containedNetworkTool interface {
	closeNetwork()
}

func containedNetwork(t actool.CoreTool) containedNetworkTool {
	for {
		switch v := t.(type) {
		case containedNetworkTool:
			return v
		case *overriddenTool:
			t = v.CoreTool
		case *aliasTool:
			t = v.CoreTool
		default:
			return nil
		}
	}
}

type boundedSearchTool struct {
	actool.CoreTool
	mu     sync.Mutex
	config actool.WebSearchConfig
	roots  *x509.CertPool
	tool   actool.CoreTool
	close  func()
	closed bool
}

func appendWebSearch(base []actool.CoreTool, opts WebSearchOpts) []actool.CoreTool {
	if !opts.Enabled {
		return base
	}
	t := &boundedSearchTool{config: actool.WebSearchConfig{
		Backend: opts.Backend, BraveAPIKey: opts.BraveKey, TavilyAPIKey: opts.TavilyKey,
		DeepSeekBaseURL: opts.DeepSeekBaseURL, DeepSeekAPIKey: opts.DeepSeekAPIKey,
		DeepSeekModel: opts.DeepSeekModel, Proxy: opts.Proxy,
	}}
	t.CoreTool = actool.Build(actool.Spec{
		Name:        "web_search",
		Description: "Search the configured provider for ranked titles, source URLs and snippets. This does not visit result URLs. Cite the returned URLs; use WebFetch or the browser to verify page contents within the task's authorized scope.",
		Schema: map[string]any{
			"type": "object", "required": []any{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Search query; site:, quoted phrases and provider-supported operators are allowed.", "maxLength": 4096},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum results; default 5."},
			},
		},
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.AskUser("search the web through the configured provider?")
		},
		Run: t.call,
	})
	return append(base, t)
}

func (t *boundedSearchTool) call(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	var req struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(input, &req) != nil || strings.TrimSpace(req.Query) == "" || len(req.Query) > 4096 {
		return actool.Errorf("query must contain 1–4096 bytes"), nil
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return actool.Errorf("web search session is closed"), nil
	}
	if t.tool == nil {
		var err error
		t.tool, t.close, err = openSearchProvider(t.config, t.roots)
		if err != nil {
			t.mu.Unlock()
			return actool.Errorf("configured web search could not start; check its backend, credentials and dedicated proxy"), nil
		}
	}
	provider := t.tool
	t.mu.Unlock()
	result, err := provider.Call(ctx, input, tc)
	if err != nil || result.IsError {
		return actool.Errorf("web search failed; check provider availability and configuration"), nil
	}
	return result, nil
}

func (t *boundedSearchTool) closeNetwork() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	if t.close != nil {
		t.close()
	}
}

func searchEndpoint(cfg actool.WebSearchConfig) (string, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Backend)) {
	case "", "ddgs":
		return "https://html.duckduckgo.com/html/", nil
	case "brave-free":
		return "https://api.search.brave.com/res/v1/web/search", nil
	case "tavily":
		return "https://api.tavily.com/search", nil
	case "deepseek":
		base := strings.TrimRight(strings.TrimSpace(cfg.DeepSeekBaseURL), "/")
		u, err := url.Parse(base)
		if err != nil || u.Hostname() == "" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", errors.New("DeepSeek search requires a valid HTTPS endpoint")
		}
		if strings.HasSuffix(base, "/v1/messages") {
			return base, nil
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/messages", nil
		}
		return base + "/v1/messages", nil
	default:
		return "", errors.New("unknown search backend")
	}
}

// Search is a provider service, not target execution. Its separate configured
// route may be direct, but only the fixed provider endpoint is admitted. Search
// result URLs never become network permissions; redirects and DNS are rechecked.
func openSearchProvider(cfg actool.WebSearchConfig, roots *x509.CertPool) (actool.CoreTool, func(), error) {
	endpoint, err := searchEndpoint(cfg)
	if err != nil {
		return nil, nil, err
	}
	policy, err := scope.Compile("allow " + endpoint)
	if err != nil {
		return nil, nil, err
	}
	dial, err := egress.FixedDialer(cfg.Proxy, cfg.Proxy == "")
	if err != nil {
		return nil, nil, err
	}
	gateway, err := egress.New(egress.Options{Policy: func(context.Context) (*scope.Policy, error) { return policy, nil }, Dial: dial, Roots: roots})
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "kudeta-search-")
	if err != nil {
		_ = gateway.Close()
		return nil, nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = gateway.Close()
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	// Scope checks host, port and path, but a redirect can downgrade on the same port.
	httpsOnly := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "search requires HTTPS", http.StatusForbidden)
			return
		}
		gateway.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: httpsOnly, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10}
	close := func() {
		_ = server.Close()
		_ = listener.Close()
		_ = gateway.Close()
		_ = os.RemoveAll(dir)
	}
	cfg.Proxy = "http://" + listener.Addr().String()
	cfg.CACert = filepath.Join(dir, "ca.pem")
	cfg.InsecureTLS = false
	if err := os.WriteFile(cfg.CACert, gateway.RootPEM(), 0o600); err != nil {
		close()
		return nil, nil, err
	}
	provider, err := actool.NewWebSearch(cfg)
	if err != nil {
		close()
		return nil, nil, err
	}
	go func() { _ = server.Serve(listener) }()
	return provider, close, nil
}
