// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/scope"
)

const (
	dnsLookupDescription = "Resolve DNS records (A, AAAA, CNAME, MX, NS, TXT) for an authorized in-scope hostname via the control plane. Use this instead of dig/nslookup inside the isolated Bash sandbox (which has no raw UDP/53). Out-of-scope hosts and tasks without a pinned authorized scope are refused."
	dnsLookupTimeout     = 10 * time.Second
	dnsMaxRecordsPerType = 64
	dnsMaxTXTBytes       = 2048
)

var (
	defaultDNSRecordTypes = []string{"A", "AAAA", "CNAME", "MX", "NS", "TXT"}
	allowedDNSRecordTypes = map[string]bool{
		"A":     true,
		"AAAA":  true,
		"CNAME": true,
		"MX":    true,
		"NS":    true,
		"TXT":   true,
	}
)

type dnsScopeDocument struct {
	Source string
	Digest string
}

type dnsLookupResolver interface {
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, host string) ([]*net.MX, error)
	LookupNS(ctx context.Context, host string) ([]*net.NS, error)
	LookupTXT(ctx context.Context, host string) ([]string, error)
}

type netDNSResolver struct{}

func (netDNSResolver) LookupIP(ctx context.Context, network, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, network, host)
}
func (netDNSResolver) LookupCNAME(ctx context.Context, host string) (string, error) {
	return net.DefaultResolver.LookupCNAME(ctx, host)
}
func (netDNSResolver) LookupMX(ctx context.Context, host string) ([]*net.MX, error) {
	return net.DefaultResolver.LookupMX(ctx, host)
}
func (netDNSResolver) LookupNS(ctx context.Context, host string) ([]*net.NS, error) {
	return net.DefaultResolver.LookupNS(ctx, host)
}
func (netDNSResolver) LookupTXT(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupTXT(ctx, host)
}

// Injectable test hooks for deterministic offline unit tests.
var (
	dnsScopeLoader                                        = defaultDNSScopeLoader
	dnsResolver    dnsLookupResolver                      = netDNSResolver{}
)

func defaultDNSScopeLoader(ctx context.Context, info RunInfo) (dnsScopeDocument, error) {
	if info.TaskID <= 0 {
		return dnsScopeDocument{}, errors.New("dns_lookup requires an authorized task with a pinned scope")
	}
	if OpenRunStore == nil {
		return dnsScopeDocument{}, errors.New("durable run storage is not configured")
	}
	store, err := OpenRunStore(ctx, info)
	if err != nil {
		return dnsScopeDocument{}, err
	}
	if store == nil {
		return dnsScopeDocument{}, errors.New("durable run storage is unavailable")
	}
	var doc dnsScopeDocument
	err = store.QueryRowContext(
		ctx,
		`SELECT COALESCE(scope.source,''),COALESCE(scope.digest,'') FROM tasks task LEFT JOIN task_scopes scope ON scope.exploration_id=task.exploration_id WHERE task.id=$1 AND task.deleted_at IS NULL`,
		info.TaskID,
	).Scan(&doc.Source, &doc.Digest)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return dnsScopeDocument{}, errors.New("task not found")
		}
		return dnsScopeDocument{}, err
	}
	return doc, nil
}

// dnsLookupTool wraps the CoreTool and implements containedNetworkTool so
// applyExecutionBoundary treats it as a contained control-plane integration.
type dnsLookupTool struct {
	actool.CoreTool
}

func (*dnsLookupTool) closeNetwork() {}

func (t *ToolSet) dnsLookup() actool.CoreTool {
	return newDNSLookupTool()
}

func newDNSLookupTool() actool.CoreTool {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"host"},
		"properties": map[string]any{
			"host": map[string]any{
				"type":        "string",
				"maxLength":   253,
				"description": "Authorized in-scope hostname to resolve (e.g. www.example.com). Must be a plain hostname without scheme, port, path, or literal IP.",
			},
			"types": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "string",
					"enum": []string{"A", "AAAA", "CNAME", "MX", "NS", "TXT"},
				},
				"description": "Optional DNS record types to query. Defaults to all 6: A, AAAA, CNAME, MX, NS, TXT.",
			},
		},
	}
	return &dnsLookupTool{
		CoreTool: actool.Build(actool.Spec{
			Name:        "dns_lookup",
			Description: dnsLookupDescription,
			Schema:      schema,
			ReadOnly:    func(json.RawMessage) bool { return true },
			Concurrent:  func(json.RawMessage) bool { return true },
			Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
			Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
				return runDNSLookup(ctx, in)
			},
		}),
	}
}

type dnsLookupInput struct {
	Host  string   `json:"host"`
	Types []string `json:"types"`
}

type dnsLookupResponse struct {
	Host    string              `json:"host"`
	Records map[string][]string `json:"records"`
	Errors  map[string]string   `json:"errors,omitempty"`
}

func validateDNSHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	if host == "" {
		return "", errors.New("host is required")
	}
	if strings.Contains(host, "://") || strings.ContainsAny(host, "/?#@: \t\r\n\\*[]") {
		return "", errors.New("host must be a plain hostname without scheme, port, path, wildcard, or whitespace")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || len(host) > 253 {
		return "", errors.New("host must be 1 to 253 characters")
	}
	if net.ParseIP(host) != nil {
		return "", errors.New("host must be a hostname, not a literal IP address")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("localhost is not permitted for dns_lookup")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return "", errors.New("host contains an empty or overlong DNS label")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("DNS label cannot start or end with '-'")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				return "", fmt.Errorf("host contains invalid DNS character %q", c)
			}
		}
	}
	return host, nil
}

func normalizeDNSTypes(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return append([]string(nil), defaultDNSRecordTypes...), nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		typ := strings.ToUpper(strings.TrimSpace(item))
		if !allowedDNSRecordTypes[typ] {
			return nil, fmt.Errorf("unsupported DNS record type %q (allowed: A, AAAA, CNAME, MX, NS, TXT)", item)
		}
		if !seen[typ] {
			seen[typ] = true
			out = append(out, typ)
		}
	}
	return out, nil
}

func isDNSNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func dedupSortedCap(values []string, limit int) []string {
	if len(values) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func runDNSLookup(ctx context.Context, in json.RawMessage) (actool.Result, error) {
	var args dnsLookupInput
	if err := decodeJobInput(in, &args); err != nil {
		return actool.Errorf("KUDETA platform control: invalid dns_lookup input: " + err.Error()), nil
	}
	host, err := validateDNSHost(args.Host)
	if err != nil {
		return actool.Errorf("KUDETA platform control: invalid dns_lookup host: " + err.Error()), nil
	}
	types, err := normalizeDNSTypes(args.Types)
	if err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}

	info := RunInfoFrom(ctx)
	if info.TaskID <= 0 {
		return actool.Errorf("KUDETA platform control: dns_lookup requires an authorized task with a pinned scope; unscoped runs are offline"), nil
	}

	loader := dnsScopeLoader
	if loader == nil {
		return actool.Errorf("KUDETA platform control: task scope loader is not configured"), nil
	}
	doc, err := loader(ctx, info)
	if err != nil {
		return actool.Errorf("KUDETA platform control: failed to load authorized task scope: " + err.Error()), nil
	}
	if strings.TrimSpace(doc.Source) == "" {
		return actool.Errorf("KUDETA platform control: dns_lookup refused because this task has no pinned authorized scope"), nil
	}
	policy, err := scope.Compile(doc.Source)
	if err != nil {
		return actool.Errorf("KUDETA platform control: authorized task scope is invalid: " + err.Error()), nil
	}
	if policy.Open() {
		return actool.Errorf("KUDETA platform control: dns_lookup refused because this task's authorized scope is open/unpinned"), nil
	}
	if policy.Digest() != doc.Digest {
		return actool.Errorf("KUDETA platform control: authorized task scope digest mismatch"), nil
	}
	if verdict, why := policy.Check(host, 0, ""); verdict != scope.Allow {
		return actool.Errorf(fmt.Sprintf("KUDETA platform control: dns_lookup refused for host %q: %s (scope %s)", host, why, policy.Digest()[:12])), nil
	}

	resolver := dnsResolver
	if resolver == nil {
		resolver = netDNSResolver{}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
	defer cancel()

	records := make(map[string][]string, len(types))
	errs := make(map[string]string)
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, typ := range types {
		typ := typ
		wg.Add(1)
		go func() {
			defer wg.Done()
			var vals []string
			var lookupErr error
			switch typ {
			case "A":
				ips, e := resolver.LookupIP(lookupCtx, "ip4", host)
				lookupErr = e
				for _, ip := range ips {
					if v4 := ip.To4(); v4 != nil {
						vals = append(vals, v4.String())
					}
				}
				vals = dedupSortedCap(vals, dnsMaxRecordsPerType)
			case "AAAA":
				ips, e := resolver.LookupIP(lookupCtx, "ip6", host)
				lookupErr = e
				for _, ip := range ips {
					if ip.To4() == nil && ip.To16() != nil {
						vals = append(vals, ip.String())
					}
				}
				vals = dedupSortedCap(vals, dnsMaxRecordsPerType)
			case "CNAME":
				cname, e := resolver.LookupCNAME(lookupCtx, host)
				lookupErr = e
				cname = strings.TrimSpace(cname)
				if cname != "" && !strings.EqualFold(strings.TrimSuffix(cname, "."), host) {
					vals = []string{cname}
				} else {
					vals = []string{}
				}
			case "MX":
				mxs, e := resolver.LookupMX(lookupCtx, host)
				lookupErr = e
				sort.Slice(mxs, func(i, j int) bool {
					if mxs[i].Pref != mxs[j].Pref {
						return mxs[i].Pref < mxs[j].Pref
					}
					return mxs[i].Host < mxs[j].Host
				})
				vals = make([]string, 0, min(len(mxs), dnsMaxRecordsPerType))
				for _, mx := range mxs {
					if mx == nil || strings.TrimSpace(mx.Host) == "" {
						continue
					}
					vals = append(vals, fmt.Sprintf("%d %s", mx.Pref, strings.TrimSpace(mx.Host)))
					if len(vals) >= dnsMaxRecordsPerType {
						break
					}
				}
			case "NS":
				nss, e := resolver.LookupNS(lookupCtx, host)
				lookupErr = e
				for _, ns := range nss {
					if ns != nil && strings.TrimSpace(ns.Host) != "" {
						vals = append(vals, strings.TrimSpace(ns.Host))
					}
				}
				vals = dedupSortedCap(vals, dnsMaxRecordsPerType)
			case "TXT":
				txts, e := resolver.LookupTXT(lookupCtx, host)
				lookupErr = e
				for _, txt := range txts {
					if len(txt) > dnsMaxTXTBytes {
						txt = cutUTF8Bytes(txt, dnsMaxTXTBytes) + "…[truncated]"
					}
					vals = append(vals, txt)
				}
				vals = dedupSortedCap(vals, dnsMaxRecordsPerType)
			}
			if vals == nil {
				vals = []string{}
			}
			mu.Lock()
			records[typ] = vals
			if lookupErr != nil && !isDNSNotFound(lookupErr) {
				errs[typ] = lookupErr.Error()
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	resp := dnsLookupResponse{
		Host:    host,
		Records: records,
	}
	if len(errs) > 0 {
		resp.Errors = errs
	}
	return jsonResult(resp)
}
