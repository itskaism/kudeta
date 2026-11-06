// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// TaskScope is one authorized test-scope row. Scope rows are the coverage
// denominator and the per-task authorization edge; source records who added it.
type TaskScope struct {
	ID          int64  `json:"id"`
	TaskID      int64  `json:"task_id"`
	Kind        string `json:"kind"` // company|root_domain|subdomain|ip|cidr|icp|keyword
	CompanyID   *int64 `json:"company_id,omitempty"`
	CompanyName string `json:"company_name,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Net         string `json:"net,omitempty"`
	Value       string `json:"value,omitempty"`
	Source      string `json:"source"`
	Reason      string `json:"reason,omitempty"`
}

// stripHostPort drops a port from host:port. Bare hosts and IPs, including IPv6
// where colons are ambiguous, are returned trimmed but otherwise unchanged.
func stripHostPort(value string) string {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	return value
}

// ipToHostCIDR turns a bare IP into a single-host network, empty when invalid.
func ipToHostCIDR(ip string) string {
	ip = strings.TrimSpace(ip)
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ""
	}
	if parsed.To4() != nil {
		return ip + "/32"
	}
	return ip + "/128"
}

// upsertTaskScopeResult inserts one row idempotently and reports insertion.
func (s *AssetStore) upsertTaskScopeResult(scope TaskScope) (bool, error) {
	if scope.TaskID <= 0 || scope.Kind == "" {
		return false, nil
	}
	var company, domain, network, value any
	if scope.Domain != "" {
		domain = scope.Domain
	}
	if scope.Net != "" {
		network = scope.Net
	}
	if scope.CompanyID != nil && *scope.CompanyID > 0 {
		company = *scope.CompanyID
	}
	if scope.Value != "" {
		value = scope.Value
	}
	source := scope.Source
	if source == "" {
		source = "auto"
	}
	const query = `
INSERT INTO task_scope(task_id, kind, company_id, domain, net, value, source, reason)
VALUES ($1,$2,$3,$4,$5::cidr,$6,$7,NULLIF($8,''))
ON CONFLICT DO NOTHING`
	var result sql.Result
	var err error
	if s.tx != nil {
		result, err = s.tx.Exec(query, scope.TaskID, scope.Kind, company, domain, network, value, source, scope.Reason)
	} else {
		result, err = s.db.Exec(query, scope.TaskID, scope.Kind, company, domain, network, value, source, scope.Reason)
	}
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	return inserted > 0, err
}

func (s *AssetStore) upsertTaskScope(scope TaskScope) error {
	_, err := s.upsertTaskScopeResult(scope)
	return err
}

// AddAutoScope records the conservative scope implied by one explicitly
// inserted asset. Scope granularity follows the asset type.
func (s *AssetStore) AddAutoScope(taskID int64, assetType, domain, rawURL, ip string) error {
	if taskID <= 0 {
		return nil
	}
	switch assetType {
	case "root_domain":
		if key := DomainKey(domain); key != "" {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "root_domain", Domain: key})
		}
	case "subdomain":
		if key := DomainKey(domain); key != "" {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "subdomain", Domain: key})
		}
	case "service", "endpoint":
		host := domain
		if host == "" && rawURL != "" {
			host, _, _ = parseURL(normalizeURL(rawURL))
		}
		if key := DomainKey(host); key != "" && net.ParseIP(key) == nil {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "subdomain", Domain: key})
		}
		if hostCIDR := ipToHostCIDR(ip); hostCIDR != "" {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "ip", Net: hostCIDR})
		}
	case "ip":
		if hostCIDR := ipToHostCIDR(ip); hostCIDR != "" {
			return s.upsertTaskScope(TaskScope{TaskID: taskID, Kind: "ip", Net: hostCIDR})
		}
	}
	return nil
}

// AddAgentScope parses one typed (kind, value) pair and stores it.
func (s *AssetStore) AddAgentScope(taskID int64, kind, value, reason, source string) (TaskScope, error) {
	if source == "" {
		source = "agent"
	}
	scope := TaskScope{TaskID: taskID, Kind: kind, Source: source, Reason: reason}
	if taskID <= 0 {
		return scope, fmt.Errorf("task_id is required")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return scope, fmt.Errorf("value must not be empty")
	}
	switch kind {
	case "company":
		if s.company == nil {
			return scope, fmt.Errorf("company store is not enabled")
		}
		var company *Company
		var err error
		if id, parseErr := strconv.ParseInt(value, 10, 64); parseErr == nil {
			company, err = s.company.GetCompany(id)
		} else {
			company, err = s.company.GetCompanyByName(value)
		}
		if err != nil {
			return scope, err
		}
		if company == nil {
			return scope, fmt.Errorf("company does not exist: %s (confirm with list_companies first, or create the company)", value)
		}
		scope.CompanyID = &company.ID
	case "root_domain":
		key := DomainKey(stripHostPort(value))
		root, _ := RootDomain(key)
		if root == "" {
			root = key
		}
		if root == "" {
			return scope, fmt.Errorf("invalid root domain: %s", value)
		}
		scope.Domain = root
	case "subdomain":
		key := DomainKey(stripHostPort(value))
		if key == "" {
			return scope, fmt.Errorf("invalid subdomain: %s", value)
		}
		scope.Domain = key
	case "ip", "cidr":
		network := value
		if !strings.Contains(network, "/") {
			network = ipToHostCIDR(stripHostPort(network))
			scope.Kind = "ip"
		} else {
			scope.Kind = "cidr"
		}
		if network == "" {
			return scope, fmt.Errorf("invalid ip/cidr: %s", value)
		}
		if _, _, err := net.ParseCIDR(network); err != nil {
			return scope, fmt.Errorf("invalid ip/cidr: %s", value)
		}
		scope.Net = network
	case "icp", "keyword":
		parsed, err := ParseScopeInput(ScopeInput{Kind: kind, Value: value})
		if err != nil {
			return scope, err
		}
		scope.Value = parsed.Value
	default:
		return scope, fmt.Errorf("unsupported kind: %s (company/root_domain/subdomain/ip/cidr/icp/keyword)", kind)
	}
	if err := s.upsertTaskScope(scope); err != nil {
		return scope, err
	}
	return scope, nil
}

// DeleteTaskScope removes one scope row scoped to its task.
func (s *AssetStore) DeleteTaskScope(taskID, scopeID int64) (bool, error) {
	result, err := s.db.Exec(`DELETE FROM task_scope WHERE id=$1 AND task_id=$2`, scopeID, taskID)
	if err != nil {
		return false, err
	}
	removed, err := result.RowsAffected()
	return removed > 0, err
}

// ListTaskScope returns a task's scope rows in insertion order.
func (s *AssetStore) ListTaskScope(taskID int64) ([]TaskScope, error) {
	rows, err := s.db.Query(`
SELECT ts.id, ts.kind, COALESCE(ts.company_id,0), COALESCE(c.name,''),
       COALESCE(ts.domain,''), COALESCE(ts.net::text,''), COALESCE(ts.value,''),
       ts.source, COALESCE(ts.reason,'')
  FROM task_scope ts
  LEFT JOIN companies c ON c.id=ts.company_id
 WHERE ts.task_id=$1 ORDER BY ts.id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskScope{}
	for rows.Next() {
		var scope TaskScope
		var companyID int64
		if err := rows.Scan(&scope.ID, &scope.Kind, &companyID, &scope.CompanyName,
			&scope.Domain, &scope.Net, &scope.Value, &scope.Source, &scope.Reason); err != nil {
			return nil, err
		}
		scope.TaskID = taskID
		if companyID > 0 {
			scope.CompanyID = &companyID
		}
		out = append(out, scope)
	}
	return out, rows.Err()
}

// CoverageAsset is one in-scope asset in the untested backlog.
type CoverageAsset struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// CoverageByType is a per-type denominator/tested pair.
type CoverageByType struct {
	Type   string `json:"type"`
	Total  int    `json:"total"`
	Tested int    `json:"tested"`
}

// Coverage is a rough reference figure, not a precise metric.
type Coverage struct {
	Enabled     bool             `json:"enabled"`
	ScopeRows   int              `json:"scope_rows"`
	Denominator int              `json:"denominator"`
	Tested      int              `json:"tested"`
	Pct         *float64         `json:"pct"`
	ByType      []CoverageByType `json:"by_type"`
}

// CoverageEnabled reports the task switch; unknown tasks and errors fail open.
func (s *AssetStore) CoverageEnabled(taskID int64) bool {
	if taskID <= 0 {
		return true
	}
	var enabled bool
	if err := s.db.QueryRow(`SELECT COALESCE(coverage_enabled,true) FROM tasks WHERE id=$1`, taskID).Scan(&enabled); err != nil {
		return true
	}
	return enabled
}

// task_scope→assets match predicate shared by count, by-type and backlog
// queries. $1 is the task id and $2 the exploration id.
const covTargetCTE = `
target AS (
  SELECT DISTINCT a.id, a.type,
         COALESCE(a.url, a.domain, a.ip, a.app_name, a.root_domain, '') AS label
  FROM assets a
  JOIN task_scope ts ON ts.task_id = $1 AND (
       (ts.kind='company'     AND a.company_id = ts.company_id)
    OR (ts.kind='root_domain' AND a.root_domain = ts.domain)
    OR (ts.kind='subdomain'   AND a.domain = ts.domain)
    OR (ts.kind IN ('ip','cidr') AND ts.net >>= try_inet(a.ip))
    OR (ts.kind='icp' AND (
         lower(regexp_replace(COALESCE(a.icp,''), '[[:space:]]+', '', 'g')) = ts.value
         OR lower(regexp_replace(COALESCE(a.app_icp,''), '[[:space:]]+', '', 'g')) = ts.value
       ))
  )
), tested AS (
  SELECT DISTINCT ea.asset_id
  FROM exploration_anchors ea
  JOIN exploration_nodes en ON en.id = ea.node_id
  WHERE en.exploration_id = $2 AND en.kind = 'fact')`

// TaskCoverage computes rough per-type coverage for one task.
func (s *AssetStore) TaskCoverage(taskID, expID int64) (*Coverage, error) {
	coverage := &Coverage{ByType: []CoverageByType{}}
	_ = s.db.QueryRow(`SELECT count(*) FROM task_scope WHERE task_id=$1`, taskID).Scan(&coverage.ScopeRows)
	rows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT t.type, count(*) AS total,
       count(*) FILTER (WHERE t.id IN (SELECT asset_id FROM tested)) AS tested
  FROM target t GROUP BY t.type ORDER BY t.type`, taskID, expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var byType CoverageByType
		if err := rows.Scan(&byType.Type, &byType.Total, &byType.Tested); err != nil {
			return nil, err
		}
		coverage.ByType = append(coverage.ByType, byType)
		coverage.Denominator += byType.Total
		coverage.Tested += byType.Tested
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if coverage.Denominator > 0 {
		pct := float64(coverage.Tested) / float64(coverage.Denominator)
		coverage.Pct = &pct
	}
	return coverage, nil
}

// CoverageGraphNode is one coverage-graph node. Asset nodes are a:<id>, company
// nodes c:<id> and root placeholders r:<domain>; connectors are out of scope.
type CoverageGraphNode struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Tested      bool   `json:"tested"`
	InScope     bool   `json:"in_scope"`
	AssetID     int64  `json:"asset_id,omitempty"`
	CompanyID   int64  `json:"company_id,omitempty"`
	Domain      string `json:"domain,omitempty"`
	RootDomain  string `json:"root_domain,omitempty"`
	IP          string `json:"ip,omitempty"`
	URL         string `json:"url,omitempty"`
	Port        int    `json:"port,omitempty"`
	ServiceType string `json:"service_type,omitempty"`
	AppName     string `json:"app_name,omitempty"`
	PageTitle   string `json:"page_title,omitempty"`
	StatusCode  int    `json:"status_code,omitempty"`
}

// CoverageGraphEdge is a child→parent containment link.
type CoverageGraphEdge struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

// CoverageGraphData is the whole graph for one task.
type CoverageGraphData struct {
	Nodes []CoverageGraphNode `json:"nodes"`
	Edges []CoverageGraphEdge `json:"edges"`
}

func assetKey(id int64) string   { return "a:" + strconv.FormatInt(id, 10) }
func companyKey(id int64) string { return "c:" + strconv.FormatInt(id, 10) }

// hostPortOf returns the host/parent port a service or endpoint hangs off.
func hostPortOf(node *CoverageGraphNode) (string, int) {
	host, port := node.Domain, node.Port
	if host == "" && node.URL != "" {
		parsedHost, parsedPort, _ := parseURL(normalizeURL(node.URL))
		host = parsedHost
		if port == 0 {
			port = parsedPort
		}
	}
	if host == "" {
		host = node.IP
	}
	return host, port
}

// BuildCoverageGraph assembles the in-scope graph plus connector roots and
// companies. The legacy exp id is unused; the task registry is authoritative.
func (s *AssetStore) BuildCoverageGraph(taskID, _ int64) (*CoverageGraphData, error) {
	graph := &CoverageGraphData{Nodes: []CoverageGraphNode{}, Edges: []CoverageGraphEdge{}}
	if taskID <= 0 {
		return graph, nil
	}
	rows, err := s.db.Query(`WITH `+contextCoverageCTE+`
SELECT a.id, a.type, COALESCE(a.company_id,0),
       COALESCE(a.domain,''), COALESCE(a.root_domain,''), COALESCE(a.ip,''),
       COALESCE(a.url,''), COALESCE(a.port,0), COALESCE(a.service_type,''),
       COALESCE(a.app_name,''), COALESCE(a.page_title,''), COALESCE(a.status_code,0),
       (a.id IN (SELECT asset_id FROM tested)) AS tested
  FROM assets a JOIN target t ON t.id = a.id
 ORDER BY a.id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byKey := map[string]*CoverageGraphNode{}
	rootByDomain := map[string]string{}
	subByDomain := map[string]string{}
	ipByAddress := map[string]string{}
	serviceByHostPort := map[string]string{}
	serviceByHost := map[string]string{}
	companyIDs := map[int64]bool{}
	add := func(node CoverageGraphNode) *CoverageGraphNode {
		if existing, ok := byKey[node.Key]; ok {
			return existing
		}
		graph.Nodes = append(graph.Nodes, node)
		added := &graph.Nodes[len(graph.Nodes)-1]
		byKey[node.Key] = added
		return added
	}

	for rows.Next() {
		var node CoverageGraphNode
		var companyID int64
		if err := rows.Scan(&node.AssetID, &node.Kind, &companyID, &node.Domain,
			&node.RootDomain, &node.IP, &node.URL, &node.Port, &node.ServiceType,
			&node.AppName, &node.PageTitle, &node.StatusCode, &node.Tested); err != nil {
			return nil, err
		}
		node.Key = assetKey(node.AssetID)
		node.CompanyID = companyID
		node.InScope = true
		node.Label = coverageNodeLabel(&node)
		added := add(node)
		switch node.Kind {
		case "root_domain":
			if node.Domain != "" {
				rootByDomain[node.Domain] = added.Key
			}
		case "subdomain":
			if node.Domain != "" {
				subByDomain[node.Domain] = added.Key
			}
		case "ip":
			if node.IP != "" {
				ipByAddress[node.IP] = added.Key
			}
		case "service":
			host, port := hostPortOf(added)
			if host != "" {
				serviceByHost[host] = added.Key
				serviceByHostPort[host+"|"+strconv.Itoa(port)] = added.Key
			}
		}
		if companyID > 0 {
			companyIDs[companyID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	missingRoots := map[string]bool{}
	for _, node := range graph.Nodes {
		if node.Kind == "subdomain" && node.RootDomain != "" {
			if _, ok := rootByDomain[node.RootDomain]; !ok {
				missingRoots[node.RootDomain] = true
			}
		}
	}
	for root := range missingRoots {
		var id, companyID int64
		err := s.db.QueryRow(`SELECT id, COALESCE(company_id,0) FROM assets
 WHERE type='root_domain' AND domain=$1 LIMIT 1`, root).Scan(&id, &companyID)
		var node CoverageGraphNode
		if err == nil && id > 0 {
			node = CoverageGraphNode{Key: assetKey(id), Kind: "root_domain", AssetID: id,
				CompanyID: companyID, Domain: root, Label: root}
			if companyID > 0 {
				companyIDs[companyID] = true
			}
		} else {
			node = CoverageGraphNode{Key: "r:" + root, Kind: "root_domain", Domain: root, Label: root}
		}
		add(node)
		rootByDomain[root] = node.Key
	}

	for id := range companyIDs {
		key := companyKey(id)
		if _, ok := byKey[key]; ok {
			continue
		}
		var name string
		if err := s.db.QueryRow(`SELECT name FROM companies WHERE id=$1`, id).Scan(&name); err != nil {
			continue
		}
		add(CoverageGraphNode{Key: key, Kind: "company", CompanyID: id, Label: name})
	}

	link := func(child, parent string) {
		if parent == "" || parent == child {
			return
		}
		if _, ok := byKey[parent]; !ok {
			return
		}
		graph.Edges = append(graph.Edges, CoverageGraphEdge{Src: child, Dst: parent})
	}
	firstOf := func(keys ...string) string {
		for _, key := range keys {
			if key == "" {
				continue
			}
			if _, ok := byKey[key]; ok {
				return key
			}
		}
		return ""
	}
	for i := range graph.Nodes {
		node := &graph.Nodes[i]
		switch node.Kind {
		case "subdomain":
			link(node.Key, rootByDomain[node.RootDomain])
		case "root_domain", "app", "ip":
			if node.CompanyID > 0 {
				link(node.Key, companyKey(node.CompanyID))
			}
		case "service":
			link(node.Key, firstOf(subByDomain[node.Domain], ipByAddress[node.IP], rootByDomain[node.RootDomain]))
		case "endpoint":
			host, port := hostPortOf(node)
			link(node.Key, firstOf(
				serviceByHostPort[host+"|"+strconv.Itoa(port)], serviceByHost[host],
				subByDomain[host], subByDomain[node.Domain],
				ipByAddress[host], ipByAddress[node.IP],
				rootByDomain[node.RootDomain]))
		}
	}
	return graph, nil
}

// coverageNodeLabel picks a node's human label.
func coverageNodeLabel(node *CoverageGraphNode) string {
	switch node.Kind {
	case "endpoint", "service":
		if node.URL != "" {
			return node.URL
		}
	case "app":
		if node.AppName != "" {
			return node.AppName
		}
	}
	for _, value := range []string{node.URL, node.Domain, node.IP, node.AppName, node.RootDomain} {
		if value != "" {
			return value
		}
	}
	return node.Key
}

// ListUntestedAssets returns the in-scope backlog page and its total.
func (s *AssetStore) ListUntestedAssets(taskID, expID int64, typ string, limit, offset int) ([]CoverageAsset, int, error) {
	if limit <= 0 {
		limit = 10
	}
	offset = max(offset, 0)
	typeFilter := ""
	args := []any{taskID, expID}
	if typ != "" {
		typeFilter = " AND t.type = $3"
		args = append(args, typ)
	}
	var total int
	_ = s.db.QueryRow(`WITH `+covTargetCTE+`
SELECT count(*) FROM target t WHERE t.id NOT IN (SELECT asset_id FROM tested)`+typeFilter,
		args...).Scan(&total)
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(`WITH `+covTargetCTE+`
SELECT t.id, t.type, t.label FROM target t
 WHERE t.id NOT IN (SELECT asset_id FROM tested)`+typeFilter+`
 ORDER BY t.id LIMIT $`+strconv.Itoa(len(args)+1)+` OFFSET $`+strconv.Itoa(len(args)+2),
		pageArgs...)
	if err != nil {
		return nil, total, err
	}
	defer rows.Close()
	out := []CoverageAsset{}
	for rows.Next() {
		var asset CoverageAsset
		if err := rows.Scan(&asset.ID, &asset.Type, &asset.Label); err != nil {
			return nil, total, err
		}
		out = append(out, asset)
	}
	return out, total, rows.Err()
}
