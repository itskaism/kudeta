// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

// assetInterceptCandidates collects the domain/IP/URL strings of one insertion
// item for the asset gate. A URL's host is extracted and classified, so a
// service carrying only a URL still meets domain/IP rules.
func assetInterceptCandidates(item assetInputItem) (domains, ips, urls []string) {
	add := func(dst *[]string, value string) {
		if value = strings.TrimSpace(value); value != "" {
			*dst = append(*dst, value)
		}
	}
	add(&domains, item.Domain)
	for _, domain := range item.BoundDomains {
		add(&domains, domain)
	}
	add(&ips, item.IP)
	add(&ips, item.ServiceIP)
	add(&urls, item.URL)
	if item.URL != "" {
		if parsed, err := url.Parse(item.URL); err == nil {
			if host := parsed.Hostname(); host != "" {
				if net.ParseIP(host) != nil {
					add(&ips, host)
				} else {
					add(&domains, host)
				}
			}
		}
	}
	return domains, ips, urls
}

// assetInputLabel names an item in interception messages.
func assetInputLabel(item assetInputItem) string {
	typ := strings.TrimSpace(item.Type)
	var target string
	switch {
	case strings.TrimSpace(item.Domain) != "":
		target = strings.TrimSpace(item.Domain)
	case strings.TrimSpace(item.URL) != "":
		target = strings.TrimSpace(item.URL)
	case strings.TrimSpace(item.IP) != "":
		target = strings.TrimSpace(item.IP)
	case strings.TrimSpace(item.ServiceIP) != "":
		target = strings.TrimSpace(item.ServiceIP)
	default:
		target = "(unknown)"
	}
	if typ != "" {
		return fmt.Sprintf("[%s] %s", typ, target)
	}
	return target
}

// SetAssetStore enables the asset and company tools.
func (t *ToolSet) SetAssetStore(as *db.AssetStore, cs *db.CompanyStore) {
	t.as = as
	t.cs = cs
}

// assetInputItem is one element of insert_assets.
type assetInputItem struct {
	Type string `json:"type"`

	Domain      string   `json:"domain"`
	ICP         string   `json:"icp"`
	RecordType  string   `json:"record_type"`
	RecordValue []string `json:"record_value"`

	IP           string           `json:"ip"`
	BoundDomains []string         `json:"bound_domains"`
	OpenPorts    []db.PortService `json:"open_ports"`

	AppName     string `json:"app_name"`
	BundleID    string `json:"bundle_id"`
	Category    string `json:"category"`
	Description string `json:"description"`
	AppICP      string `json:"app_icp"`
	CompanyID   *int64 `json:"company_id"`

	URL           string           `json:"url"`
	Technologies  []string         `json:"technologies"`
	StatusCode    *int             `json:"status_code"`
	ContentLength *int64           `json:"content_length"`
	PageTitle     string           `json:"page_title"`
	FaviconMMH3   string           `json:"favicon_mmh3"`
	Auth          []map[string]any `json:"auth"`
	ServiceName   string           `json:"service_name"`
	ServiceIP     string           `json:"service_ip"`

	Port  int    `json:"port"`
	Proto string `json:"proto"`

	Method string           `json:"method"`
	Params []map[string]any `json:"params"`
}

func (t *ToolSet) insertAssets() actool.CoreTool {
	return writeTool(
		"insert_assets",
		"Register newly discovered assets in bulk; multiple types can be mixed in one call (see the type enum).\n"+
			"Required fields per type: root_domain→domain; ip→ip (must be IPv4/IPv6, not a hostname); subdomain→domain; app→app_name; service(HTTP)→url; service(non-HTTP)→service_name+port (at least one of ip/domain); endpoint→url+method. See each field's own description for the rest.\n"+
			"auth/technologies/params are append-merged, not overwritten.\n"+
			"Returns: {results:[{index,id,type}], errors:[{index,error}]}",
		obj(map[string]any{
			"assets": map[string]any{
				"type":        "array",
				"description": "asset array; each element is one asset record",
				"items": obj(map[string]any{
					"type": map[string]any{
						"type":        "string",
						"enum":        []string{"root_domain", "ip", "subdomain", "app", "service", "endpoint"},
						"description": "asset type",
					},
					"domain":      str("root domain or subdomain (required for root_domain/subdomain)"),
					"icp":         str("ICP registration number (optional)"),
					"record_type": str("DNS record type: A/AAAA/CNAME/MX etc. (optional for subdomain)"),
					"record_value": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "list of DNS record values (optional for subdomain, e.g. [\"1.2.3.4\",\"2.3.4.5\"])",
					},
					"ip": str("IP address — must be an IPv4/IPv6 address, not a hostname (for a hostname use the domain field of type=subdomain); required for ip type; may be filled for service/endpoint types to link the IP"),
					"bound_domains": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "list of domains bound to this IP (optional for ip type)",
					},
					"open_ports": map[string]any{
						"type":        "array",
						"description": "list of open ports (optional for ip type)",
						"items": obj(map[string]any{
							"port":    intp("port number"),
							"service": str("service name, e.g. http/ssh/mysql (optional)"),
						}, "port"),
					},
					"app_name":    str("application name (required for app type)"),
					"bundle_id":   str("Bundle ID (optional for app type)"),
					"category":    str("application category (optional)"),
					"description": str("application description (optional)"),
					"app_icp":     str("application ICP registration (optional)"),
					"company_id":  intp("owning company id (optional for app type; an app cannot be auto-attributed via scope, so specify it explicitly. The id is returned by add_company_scope)"),
					"url":         str("full URL, including scheme and port (required for HTTP service; service_type is auto-set to http)"),
					"status_code": intp("HTTP response status code, e.g. 200/301/403/404 (optional)"),
					"content_length": map[string]any{
						"type":        "integer",
						"description": "HTTP response body size in bytes (optional)",
					},
					"page_title":   str("page <title> content (optional)"),
					"favicon_mmh3": str("favicon MMH3 hash (optional)"),
					"technologies": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "fingerprint/tech-stack list, e.g. [\"Nginx\",\"Vue\",\"Bootstrap\"] (optional)",
					},
					"auth": map[string]any{
						"type":        "array",
						"description": "list of discovered credentials, each with fields like type/username/password (optional, appended not overwritten)",
						"items":       map[string]any{"type": "object"},
					},
					"service_name": str("service name, e.g. ssh/mysql/redis (required for non-HTTP service)"),
					"port":         intp("port number (required for non-HTTP service)"),
					"method":       str("HTTP method: GET/POST/PUT/PATCH/DELETE etc. (required for endpoint)"),
					"params": map[string]any{
						"type":        "array",
						"description": "list of request parameters, each with location(query/body/header/path)/name/value/type (optional, appended not overwritten)",
						"items":       map[string]any{"type": "object"},
					},
				}, "type"),
			},
		}, "assets"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("insert_assets is not enabled: AssetStore is not initialized"), nil
			}
			var input struct {
				Assets []assetInputItem `json:"assets"`
			}
			if err := json.Unmarshal(in, &input); err != nil {
				return actool.Errorf("invalid input: " + err.Error()), nil
			}
			// The task comes from the program, never the model.
			taskID := t.taskID

			type result struct {
				Index int    `json:"index"`
				ID    int64  `json:"id"`
				Type  string `json:"type"`
			}
			type errEntry struct {
				Index int    `json:"index"`
				Error string `json:"error"`
			}
			var results []result
			var errs []errEntry

			// Gate rules load once; a read error only skips the check.
			blockRules, _ := t.as.ListAssetInterceptRules()
			var allowRules []db.AssetInterceptRule
			if t.taskID > 0 {
				if taskBlock, taskAllow, err := t.as.TaskInterceptRulesSplit(t.taskID); err == nil {
					blockRules = append(blockRules, taskBlock...)
					allowRules = taskAllow
				}
			}

			for i, item := range input.Assets {
				domains, ips, urls := assetInterceptCandidates(item)
				if decision := db.EvaluateAssetGate(blockRules, allowRules, domains, ips, urls); !decision.Allowed {
					errs = append(errs, errEntry{
						Index: i,
						Error: fmt.Sprintf("asset %s %s; insertion forbidden", assetInputLabel(item), decision.Reason),
					})
					continue
				}

				typ := strings.TrimSpace(item.Type)
				var id int64
				var err error
				switch typ {
				case "root_domain":
					id, err = t.as.UpsertRootDomain(db.UpsertRootDomainReq{Domain: item.Domain, ICP: item.ICP, TaskID: taskID})
				case "ip":
					id, err = t.as.UpsertIP(db.UpsertIPReq{IP: item.IP, BoundDomains: item.BoundDomains, OpenPorts: item.OpenPorts, TaskID: taskID})
				case "subdomain":
					id, err = t.as.UpsertSubdomain(db.UpsertSubdomainReq{Domain: item.Domain, RecordType: item.RecordType, RecordValue: item.RecordValue, ICP: item.ICP, TaskID: taskID})
				case "app":
					id, err = t.as.UpsertApp(db.UpsertAppReq{Name: item.AppName, BundleID: item.BundleID, Category: item.Category, Description: item.Description, ICP: item.AppICP, CompanyID: item.CompanyID, TaskID: taskID})
				case "service":
					if item.URL != "" {
						serviceIP := item.ServiceIP
						if serviceIP == "" {
							serviceIP = item.IP
						}
						id, err = t.as.UpsertHTTPService(db.UpsertHTTPServiceReq{
							URL: item.URL, Technologies: item.Technologies, StatusCode: item.StatusCode,
							ContentLength: item.ContentLength, PageTitle: item.PageTitle, FaviconMMH3: item.FaviconMMH3,
							Auth: item.Auth, IP: serviceIP, TaskID: taskID,
						})
					} else {
						id, err = t.as.UpsertOtherService(db.UpsertOtherServiceReq{
							Domain: item.Domain, IP: item.IP, Port: item.Port,
							ServiceName: item.ServiceName, Auth: item.Auth, TaskID: taskID,
						})
					}
				case "endpoint":
					id, err = t.as.UpsertEndpoint(db.UpsertEndpointReq{URL: item.URL, Method: item.Method, Params: item.Params, IP: item.ServiceIP, TaskID: taskID})
				default:
					errs = append(errs, errEntry{Index: i, Error: "unknown type: " + typ})
					continue
				}
				if err != nil {
					errs = append(errs, errEntry{Index: i, Error: err.Error()})
					continue
				}
				results = append(results, result{Index: i, ID: id, Type: typ})
				t.writes.Assets++
				t.anchorOwner(id)
				if taskID > 0 {
					var sourceNodeID *int64
					if t.ownerNode > 0 {
						nodeID := t.ownerNode
						sourceNodeID = &nodeID
					}
					summary := "registered by the agent via insert_assets"
					if t.ownerNode > 0 {
						summary = fmt.Sprintf("registered via insert_assets by worker intent #%d", t.ownerNode)
					}
					_ = t.as.SetTaskAssetSource(taskID, id, "agent", summary, sourceNodeID)
				}
				// Auto-scope the item's own anchor. Independent of the coverage
				// switch: the scope is the task boundary, coverage only uses it as a
				// denominator.
				serviceIP := item.ServiceIP
				if serviceIP == "" {
					serviceIP = item.IP
				}
				_ = t.as.AddAutoScope(taskID, typ, item.Domain, item.URL, serviceIP)
			}
			return jsonResult(map[string]any{"results": results, "errors": errs})
		},
	)
}

func (t *ToolSet) addCompanyScope() actool.CoreTool {
	return writeTool(
		"add_company_scope",
		"Add domains/IPs/CIDRs/ICP registrations/company keywords to a company's [asset scope] — domains, networks, and ICPs automatically claim matching assets; keywords are only provided to the agent as scope hints.\n"+
			"Company names are unique: if the company doesn't exist it is created; if it exists it is reused (the scope is just merged in).\n"+
			"scope is one entry per line; the system auto-recognizes: root domain / URL / single IP / CIDR range / ICP registration / company keyword.\n"+
			"Always give reason explaining the attribution basis (whois/certificates/ASN etc.).\n"+
			"Guardrails: bare TLDs and overly wide ranges are rejected (IPv4 prefixes must be /16-/32, IPv6 prefixes /32-/128); invalid lines are skipped and reported in errors.",
		obj(map[string]any{
			"company": str("company name (created if absent, reused if present; names are unique)"),
			"scope":   str("asset scope, one entry per line: domain / URL / IP / CIDR / ICP registration / company keyword"),
			"reason":  str("attribution basis (evidence/source); required"),
			"logo":    str("company logo URL (optional; only effective when creating a new company)"),
		}, "company", "scope"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.cs == nil {
				return actool.Errorf("add_company_scope is not enabled: CompanyStore is not initialized"), nil
			}
			var input struct {
				Company string `json:"company"`
				Scope   string `json:"scope"`
				Reason  string `json:"reason"`
				Logo    string `json:"logo"`
			}
			if err := json.Unmarshal(in, &input); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if strings.TrimSpace(input.Company) == "" {
				return actool.Errorf("company must not be empty"), nil
			}
			companyID, _, err := t.cs.UpsertCompany(input.Company, input.Logo)
			if err != nil {
				return actool.Errorf("failed to create/get company: " + err.Error()), nil
			}
			added, skipped, invalid, errs := t.cs.AddScope(companyID, splitLines(input.Scope), input.Reason)
			out := map[string]any{"company_id": companyID, "added": added, "skipped": skipped, "invalid": invalid}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		},
	)
}

func (t *ToolSet) addTaskScope() actool.CoreTool {
	return writeTool(
		"add_task_scope",
		"Record entries in [this task's] asset-coverage tracking scope ONLY (the denominator for asset test coverage and list_assets/list_untested_assets). "+
			"This tool NEVER modifies or expands the operator-pinned authorized execution scope (task_scopes); newly discovered hosts remain blocked by the execution gateway until the operator adds an allow rule.\n"+
			"Supported kinds: company (all assets under the company) / root_domain (a whole root domain, including all subdomains) / subdomain (a single precise subdomain) / ip / cidr / icp / keyword.\n"+
			"Note: hosts a worker touches one by one are [automatically] added to asset-coverage tracking by the system (precise subdomains); this tool is for [deliberate asset-tracking widening] — pulling in a whole root domain / whole company, or tracking a specific subdomain/IP.\n"+
			"value: for company pass the company name or id (the company must already exist); for root_domain/subdomain pass a domain; for ip/cidr pass an IP or range; for icp/keyword pass an ICP number or company keyword.\n"+
			"Always give reason explaining the basis (auditable). Use the entries array for multiple entries.",
		obj(map[string]any{
			"entries": map[string]any{"type": "array", "description": "batch: [{kind, value}]. kind ∈ company/root_domain/subdomain/ip/cidr/icp/keyword.", "items": map[string]any{"type": "object"}},
			"kind":    str("[single] company / root_domain / subdomain / ip / cidr / icp / keyword"),
			"value":   str("[single] company name or id / domain / IP / CIDR / ICP / keyword"),
			"reason":  str("basis for adding (for audit); required"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("add_task_scope is not enabled: AssetStore is not initialized"), nil
			}
			if t.taskID <= 0 {
				return actool.Errorf("add_task_scope requires a task context (no current task)"), nil
			}
			type scopeEntry struct {
				Kind  string `json:"kind"`
				Value string `json:"value"`
			}
			var input struct {
				Entries []scopeEntry `json:"entries"`
				scopeEntry
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(in, &input)
			items := input.Entries
			if len(items) == 0 {
				items = []scopeEntry{input.scopeEntry}
			}
			var added []map[string]any
			errs := map[string]string{}
			for i, entry := range items {
				row, err := t.as.AddAgentScope(t.taskID, strings.TrimSpace(entry.Kind), entry.Value, input.Reason, "agent")
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				added = append(added, map[string]any{"kind": row.Kind, "domain": row.Domain, "net": row.Net, "value": row.Value, "company_id": row.CompanyID})
			}
			out := map[string]any{
				"added":                   added,
				"execution_scope_changed": false,
				"note":                    "Recorded in asset-coverage tracking only; operator-pinned authorized execution scope (task_scopes) is unchanged. Newly discovered hosts remain blocked until the operator adds an allow rule.",
			}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		},
	)
}

func (t *ToolSet) listUntestedAssets() actool.CoreTool {
	return readTool(
		"list_untested_assets",
		"Query the assets inside the scope of [this task and directly related tasks] that haven't been covered by fact anchors yet (related scopes are read-only; it informs your own judgment about supplementary testing — it doesn't decide for you).\n"+
			"Optional filter by asset type: root_domain/subdomain/service/app/endpoint/ip.\n"+
			"Pagination: page starts at 1, page_size defaults to 10. Returns {assets:[{id,type,label}], total, page, page_size}. Only available in a task context.",
		obj(map[string]any{
			"type":      str("asset type filter (optional): root_domain/subdomain/service/app/endpoint/ip"),
			"page":      intp("page number, starting at 1 (default 1)"),
			"page_size": intp("entries per page (default 10)"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("list_untested_assets is not enabled: AssetStore is not initialized"), nil
			}
			if t.taskID <= 0 || t.ts == nil {
				return actool.Errorf("list_untested_assets requires a task context"), nil
			}
			var input struct {
				Type     string `json:"type"`
				Page     int    `json:"page"`
				PageSize int    `json:"page_size"`
			}
			_ = json.Unmarshal(in, &input)
			if input.Page <= 0 {
				input.Page = 1
			}
			if input.PageSize <= 0 {
				input.PageSize = 10
			}
			offset := (input.Page - 1) * input.PageSize
			assets, total, err := t.as.ListUntestedAssetsWithSources(t.taskID, strings.TrimSpace(input.Type), input.PageSize, offset)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(map[string]any{"assets": assets, "total": total, "page": input.Page, "page_size": input.PageSize})
		},
	)
}

func (t *ToolSet) listAssets() actool.CoreTool {
	return readTool(
		"list_assets",
		"Query the asset library: search by DSL expression, or fetch directly by id/ids; supports pagination. Only returns assets inside the test scope of [this task and directly related tasks].\n"+
			"DSL: field=value fuzzy (ILIKE) | field==value exact | field!=value exclusion | numeric fields support > >= < <= | a bare word = full-text fuzzy; combine with AND/OR (AND binds tighter), parentheses for grouping. The asset type uses the separate type parameter, not the DSL.\n"+
			"When neither id nor ids is passed, dsl must be non-empty (no unconditional full-table queries).\n"+
			"Available fields: domain (root/sub/service domain), root_domain, ip, url, page_title, icp, service_name, app_name, method (e.g. GET/POST), service_type (http|other), record_type (e.g. A/CNAME), technology (array, =fuzzy ==exact), port/status_code/company_id (integer).\n"+
			"Examples: status_code>=400 AND technology=shiro ; (port==80 OR port==443) AND technology=nginx",
		obj(map[string]any{
			"dsl":    str(`DSL query expression (syntax/fields in the tool description). Must be non-empty when id/ids are not passed.`),
			"type":   str("asset type filter: root_domain|ip|subdomain|app|service|endpoint (a separate field, stackable with dsl; type alone is not enough for a query — dsl is still required)"),
			"id":     intp("fetch directly by a single asset id (optional, mutually exclusive with dsl/type)"),
			"ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "fetch directly by multiple asset ids (optional, mutually exclusive with dsl/type)"},
			"limit":  intp("return cap, default 10 (optional)"),
			"offset": intp("pagination offset, default 0 (optional)"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("list_assets is not enabled: AssetStore is not initialized"), nil
			}
			var input struct {
				DSL    string  `json:"dsl"`
				Type   string  `json:"type"`
				ID     int64   `json:"id"`
				IDs    []int64 `json:"ids"`
				Limit  int     `json:"limit"`
				Offset int     `json:"offset"`
			}
			_ = json.Unmarshal(in, &input)
			if input.Limit <= 0 {
				input.Limit = 10
			}
			var assets []*db.Asset
			var err error
			switch {
			case input.ID > 0:
				assets, err = t.as.GetByIDsInScope(t.taskID, []int64{input.ID})
			case len(input.IDs) > 0:
				assets, err = t.as.GetByIDsInScope(t.taskID, input.IDs)
			case input.DSL != "":
				assets, err = t.as.QueryDSLInScope(input.DSL, input.Type, t.taskID, input.Limit, input.Offset)
			default:
				return actool.Errorf("dsl must not be empty when id/ids are not passed: unconditional queries over all assets are not allowed; please provide query conditions"), nil
			}
			if err != nil {
				return actool.Errorf("DSL error: " + err.Error()), nil
			}
			return jsonResult(map[string]any{"count": len(assets), "assets": assets})
		},
	)
}

func (t *ToolSet) listCompanies() actool.CoreTool {
	return readTool(
		"list_companies",
		"List the [companies] in the asset library with their asset scopes (scope) and attributed asset counts. Used to see which companies exist and "+
			"to get a company_id (used when insert_assets links an app, or when list_assets filters by company_id)."+
			"The optional search fuzzy-filters by company name (case-insensitive); empty returns all.",
		obj(map[string]any{
			"search": str("fuzzy filter by company name (optional, case-insensitive); empty returns all"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.cs == nil {
				return actool.Errorf("list_companies is not enabled: CompanyStore is not initialized"), nil
			}
			var input struct {
				Search string `json:"search"`
			}
			_ = json.Unmarshal(in, &input)
			companies, err := t.cs.ListCompanies()
			if err != nil {
				return actool.Errorf("failed to query companies: " + err.Error()), nil
			}
			q := strings.ToLower(strings.TrimSpace(input.Search))
			type companyOut struct {
				ID         int64    `json:"id"`
				Name       string   `json:"name"`
				AssetCount int      `json:"asset_count"`
				Scope      []string `json:"scope"`
			}
			out := make([]companyOut, 0, len(companies))
			for _, company := range companies {
				if q != "" && !strings.Contains(strings.ToLower(company.Name), q) {
					continue
				}
				scope := make([]string, 0, len(company.Scope))
				for _, row := range company.Scope {
					scope = append(scope, row.Raw)
				}
				out = append(out, companyOut{ID: company.ID, Name: company.Name, AssetCount: company.AssetCount, Scope: scope})
			}
			return jsonResult(map[string]any{"count": len(out), "companies": out})
		},
	)
}

func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// WorkerTools is the execution agent's set.
func (t *ToolSet) WorkerTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.listFindings(),
		t.addFinding(), t.recordFact(),
		t.insertAssets(), t.listAssets(),
		t.saveTaskCredential(), t.listTaskCredentials(),
		t.searchAllWorkerTraces(), t.getWorkerTrace(),
		t.nodeDetail(),
		t.dnsLookup(),
		t.listAgents(), t.spawnAgent(), t.sendAgentMessage(), t.readAgentMessages(), t.ackAgentMessages(), t.awaitAgent(), t.awaitAgents(),
	}
}


// MainAgentTools is the human-interface set.
func (t *ToolSet) MainAgentTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.graphOverview(), t.listFindings(), t.listFacts(), t.nodeDetail(),
		t.expandDigest(),
		t.getWorkerOutput(), t.getWorkerTrace(), t.searchAllWorkerTraces(), t.addHint(), t.addIntent(),
		t.steerWorkTool(),
		t.setGoals(),
		t.setConstraints(),
		t.insertAssets(), t.addCompanyScope(), t.listAssets(),
		t.addFinding(), t.recordFact(),
		t.addTaskScope(),
		t.listUntestedAssets(),
		t.dnsLookup(),
		t.listAgents(), t.spawnAgent(), t.sendAgentMessage(), t.readAgentMessages(), t.ackAgentMessages(), t.awaitAgent(), t.awaitAgents(),
	}
}

// AllDomainTools dedupes the union in main/planner/worker order. The server
// uses it as a registry for agents without their own ToolSet.
func (t *ToolSet) AllDomainTools() []actool.CoreTool {
	seen := map[string]bool{}
	var out []actool.CoreTool
	all := append(append(t.MainAgentTools(), t.PlannerTools()...), t.WorkerTools()...)
	for _, tool := range all {
		if seen[tool.Name()] {
			continue
		}
		seen[tool.Name()] = true
		out = append(out, tool)
	}
	return out
}
