// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The finding asset tree is the "by asset" view of the findings page. It
// mirrors the coverage graph's parent rules but is a whole-database tree of
// assets that carry findings, with aggregate counts per subtree.

// FindingUnassignedAsset is both the unlinked bucket's node key and the list
// filter sentinel matching findings with no live assets.
const FindingUnassignedAsset = "__none__"

// findingAssetTreeMaxNodes caps the returned node count; levels are dropped
// bottom-up after counting, so totals stay in the parents.
const findingAssetTreeMaxNodes = 3000

// FindingAssetNode is one tree node. Keys match the coverage graph.
type FindingAssetNode struct {
	Key       string `json:"key"`
	Parent    string `json:"parent,omitempty"`
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	AssetID   int64  `json:"asset_id,omitempty"`
	CompanyID int64  `json:"company_id,omitempty"`
	// Self counts findings attached here; Total deduplicates the whole subtree.
	Self        int       `json:"self"`
	Total       int       `json:"total"`
	Critical    int       `json:"critical"`
	High        int       `json:"high"`
	Medium      int       `json:"medium"`
	Low         int       `json:"low"`
	LastFoundAt time.Time `json:"last_found_at"`
}

// FindingAssetTree is a sorted tree snapshot.
type FindingAssetTree struct {
	Nodes        []FindingAssetNode `json:"nodes"`
	FindingTotal int                `json:"finding_total"`
	Truncated    bool               `json:"truncated"`
	DroppedKinds []string           `json:"dropped_kinds,omitempty"`
}

// assetRow is the subset of an asset needed to place it in the tree.
type assetRow struct {
	id          int64
	kind        string
	companyID   int64
	domain      string
	rootDomain  string
	ip          string
	url         string
	port        int
	serviceType string
	appName     string
}

func (a *assetRow) coverageNode() CoverageGraphNode {
	return CoverageGraphNode{
		Kind: a.kind, Domain: a.domain, RootDomain: a.rootDomain, IP: a.ip,
		URL: a.url, Port: a.port, ServiceType: a.serviceType, AppName: a.appName,
	}
}

// label uses the coverage label, except that a URL-less service appends its
// port so it stays distinguishable from its host.
func (a *assetRow) label() string {
	if a.kind == "service" && a.url == "" {
		if host, port := a.hostPort(); host != "" && port > 0 {
			return host + ":" + strconv.Itoa(port)
		}
	}
	node := a.coverageNode()
	node.Key = assetKey(a.id)
	return coverageNodeLabel(&node)
}

func (a *assetRow) hostPort() (string, int) {
	node := a.coverageNode()
	return hostPortOf(&node)
}

const findingAssetSelectCols = `a.id, a.type, COALESCE(a.company_id,0),
COALESCE(a.domain,''), COALESCE(a.root_domain,''), COALESCE(a.ip,''),
COALESCE(a.url,''), COALESCE(a.port,0), COALESCE(a.service_type,''),
COALESCE(a.app_name,'')`

func scanAssetRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}) ([]*assetRow, error) {
	defer rows.Close()
	var out []*assetRow
	for rows.Next() {
		a := &assetRow{}
		if err := rows.Scan(&a.id, &a.kind, &a.companyID, &a.domain, &a.rootDomain,
			&a.ip, &a.url, &a.port, &a.serviceType, &a.appName); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// findingAssetHit is what tree counting needs from one finding.
type findingAssetHit struct {
	severity string
	ts       time.Time
	assetIDs []int64
}

// BuildFindingAssetTree builds the tree under the filter at the public cap.
func (d *DB) BuildFindingAssetTree(f FindingFilter) (*FindingAssetTree, error) {
	return d.buildFindingAssetTree(f, findingAssetTreeMaxNodes)
}

// buildFindingAssetTree ignores AssetScope (the tree must not collapse into the
// selection). maxNodes<=0 disables truncation, required while resolving scopes.
func (d *DB) buildFindingAssetTree(f FindingFilter, maxNodes int) (*FindingAssetTree, error) {
	f.AssetScope = ""
	f.assetIDs, f.assetNone, f.assetMiss = nil, false, false
	where, args := f.where()
	rows, err := d.Query(`SELECT COALESCE(f.severity,''), f.created_at, COALESCE(f.asset_ids::text,'[]')
FROM findings f LEFT JOIN tasks t ON f.task_id=t.id`+where, args...)
	if err != nil {
		return nil, err
	}
	hits := []findingAssetHit{}
	assetIDs := map[int64]bool{}
	for rows.Next() {
		var hit findingAssetHit
		var assets string
		if err := rows.Scan(&hit.severity, &hit.ts, &assets); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(assets), &hit.assetIDs)
		for _, id := range hit.assetIDs {
			if id > 0 {
				assetIDs[id] = true
			}
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	tree := &FindingAssetTree{Nodes: []FindingAssetNode{}, FindingTotal: len(hits)}
	byID, err := d.loadFindingAssetRows(assetIDs)
	if err != nil {
		return nil, err
	}
	nodes, parentOf := d.assembleFindingAssetNodes(byID)
	if err := d.attachCompanyNodes(nodes, parentOf); err != nil {
		return nil, err
	}

	// Count each finding once per ancestor chain so a multi-asset finding never
	// inflates a shared parent twice.
	unassigned := &FindingAssetNode{Key: FindingUnassignedAsset, Kind: "none", Label: "Unlinked assets"}
	touched := map[string]bool{}
	for _, hit := range hits {
		clear(touched)
		var direct []*FindingAssetNode
		for _, id := range hit.assetIDs {
			node := nodes[assetKey(id)]
			if node == nil {
				continue
			}
			direct = append(direct, node)
			for key := node.Key; key != ""; key = parentOf[key] {
				touched[key] = true
			}
		}
		if len(direct) == 0 {
			countFinding(unassigned, hit)
			unassigned.Self++
			continue
		}
		for _, node := range direct {
			node.Self++
		}
		for key := range touched {
			countFinding(nodes[key], hit)
		}
	}

	for _, node := range nodes {
		if node.Total > 0 {
			tree.Nodes = append(tree.Nodes, *node)
		}
	}
	if unassigned.Total > 0 {
		tree.Nodes = append(tree.Nodes, *unassigned)
	}
	sortFindingAssetNodes(tree.Nodes)
	truncateFindingAssetTree(tree, maxNodes)
	return tree, nil
}

func countFinding(node *FindingAssetNode, hit findingAssetHit) {
	if node == nil {
		return
	}
	node.Total++
	switch hit.severity {
	case SeverityCritical:
		node.Critical++
	case SeverityHigh:
		node.High++
	case SeverityMedium:
		node.Medium++
	case SeverityLow:
		node.Low++
	}
	if hit.ts.After(node.LastFoundAt) {
		node.LastFoundAt = hit.ts
	}
}

// loadFindingAssetRows loads matched assets and backfills missing ancestors
// level by level. The hierarchy is at most four layers deep.
func (d *DB) loadFindingAssetRows(ids map[int64]bool) (map[int64]*assetRow, error) {
	byID := map[int64]*assetRow{}
	if len(ids) == 0 {
		return byID, nil
	}
	list := make([]int64, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	rows, err := d.Query(`SELECT `+findingAssetSelectCols+` FROM assets a WHERE a.id = ANY($1::bigint[])`, list)
	if err != nil {
		return nil, err
	}
	found, err := scanAssetRows(rows)
	if err != nil {
		return nil, err
	}
	for _, asset := range found {
		byID[asset.id] = asset
	}
	for range 4 {
		missing := missingParents(byID)
		if missing.empty() {
			break
		}
		added, err := d.loadAssetsByHost(missing, byID)
		if err != nil {
			return nil, err
		}
		if added == 0 {
			break
		}
	}
	return byID, nil
}

// missingHosts are the identifiers one backfill round looks up, by target kind.
type missingHosts struct {
	services []string
	domains  []string
	ips      []string
	roots    []string
}

func (m missingHosts) empty() bool {
	return len(m.services) == 0 && len(m.domains) == 0 && len(m.ips) == 0 && len(m.roots) == 0
}

// missingParents finds hosts whose row has not been loaded yet.
func missingParents(byID map[int64]*assetRow) missingHosts {
	haveService := map[string]bool{}
	haveDomain := map[string]bool{}
	haveIP := map[string]bool{}
	haveRoot := map[string]bool{}
	for _, asset := range byID {
		switch asset.kind {
		case "service":
			if host, _ := asset.hostPort(); host != "" {
				haveService[host] = true
			}
		case "subdomain":
			haveDomain[asset.domain] = true
		case "ip":
			haveIP[asset.ip] = true
		case "root_domain":
			haveRoot[asset.domain] = true
		}
	}
	wantService := map[string]bool{}
	wantDomain := map[string]bool{}
	wantIP := map[string]bool{}
	wantRoot := map[string]bool{}
	for _, asset := range byID {
		switch asset.kind {
		case "service", "endpoint":
			host, _ := asset.hostPort()
			if asset.kind == "endpoint" && host != "" && !haveService[host] {
				wantService[host] = true
			}
			if host != "" && !haveDomain[host] && !haveIP[host] && !haveRoot[host] {
				if isIPLiteral(host) {
					wantIP[host] = true
				} else {
					wantDomain[host] = true
				}
			}
			if asset.ip != "" && !haveIP[asset.ip] {
				wantIP[asset.ip] = true
			}
		case "subdomain":
			if asset.rootDomain != "" && !haveRoot[asset.rootDomain] {
				wantRoot[asset.rootDomain] = true
			}
		}
	}
	return missingHosts{
		services: keysOf(wantService),
		domains:  keysOf(wantDomain),
		ips:      keysOf(wantIP),
		roots:    keysOf(wantRoot),
	}
}

func keysOf(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	return out
}

// isIPLiteral reports an IPv6-shaped host or an IPv4 quad of numeric labels.
func isIPLiteral(host string) bool {
	if strings.Contains(host, ":") {
		return true
	}
	if host == "" {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if part == "" {
			return false
		}
		if _, err := strconv.Atoi(part); err != nil {
			return false
		}
	}
	return strings.Count(host, ".") == 3
}

// loadAssetsByHost bulk-loads one backfill layer and reports added rows.
func (d *DB) loadAssetsByHost(missing missingHosts, byID map[int64]*assetRow) (int, error) {
	added := 0
	load := func(query string, args []string) error {
		if len(args) == 0 {
			return nil
		}
		rows, err := d.Query(query, args)
		if err != nil {
			return err
		}
		found, err := scanAssetRows(rows)
		if err != nil {
			return err
		}
		for _, asset := range found {
			if _, ok := byID[asset.id]; ok {
				continue
			}
			byID[asset.id] = asset
			added++
		}
		return nil
	}
	if err := load(`SELECT `+findingAssetSelectCols+` FROM assets a
WHERE a.type='service' AND (a.domain=ANY($1::text[]) OR a.ip=ANY($1::text[]))`, missing.services); err != nil {
		return 0, err
	}
	if err := load(`SELECT `+findingAssetSelectCols+` FROM assets a
WHERE a.type='subdomain' AND a.domain=ANY($1::text[])`, missing.domains); err != nil {
		return 0, err
	}
	if err := load(`SELECT `+findingAssetSelectCols+` FROM assets a
WHERE a.type='ip' AND a.ip=ANY($1::text[])`, missing.ips); err != nil {
		return 0, err
	}
	if err := load(`SELECT `+findingAssetSelectCols+` FROM assets a
WHERE a.type='root_domain' AND a.domain=ANY($1::text[])`, missing.roots); err != nil {
		return 0, err
	}
	return added, nil
}

// assembleFindingAssetNodes creates nodes and links parents. A subdomain whose
// root row is missing gets a synthesized "r:<domain>" parent.
func (d *DB) assembleFindingAssetNodes(byID map[int64]*assetRow) (map[string]*FindingAssetNode, map[string]string) {
	nodes := map[string]*FindingAssetNode{}
	parentOf := map[string]string{}
	rootByDomain := map[string]string{}
	subByDomain := map[string]string{}
	ipByAddr := map[string]string{}
	serviceByHost := map[string]string{}
	serviceByHostPort := map[string]string{}

	for _, asset := range byID {
		key := assetKey(asset.id)
		nodes[key] = &FindingAssetNode{
			Key: key, Kind: asset.kind, Label: asset.label(),
			AssetID: asset.id, CompanyID: asset.companyID,
		}
		switch asset.kind {
		case "root_domain":
			if asset.domain != "" {
				rootByDomain[asset.domain] = key
			}
		case "subdomain":
			if asset.domain != "" {
				subByDomain[asset.domain] = key
			}
		case "ip":
			if asset.ip != "" {
				ipByAddr[asset.ip] = key
			}
		case "service":
			if host, port := asset.hostPort(); host != "" {
				serviceByHost[host] = key
				serviceByHostPort[host+"|"+strconv.Itoa(port)] = key
			}
		}
	}
	for _, asset := range byID {
		if asset.kind != "subdomain" || asset.rootDomain == "" {
			continue
		}
		if _, ok := rootByDomain[asset.rootDomain]; ok {
			continue
		}
		key := "r:" + asset.rootDomain
		nodes[key] = &FindingAssetNode{Key: key, Kind: "root_domain", Label: asset.rootDomain}
		rootByDomain[asset.rootDomain] = key
	}

	first := func(keys ...string) string {
		for _, key := range keys {
			if key == "" {
				continue
			}
			if _, ok := nodes[key]; ok {
				return key
			}
		}
		return ""
	}
	for _, asset := range byID {
		key := assetKey(asset.id)
		var parent string
		switch asset.kind {
		case "subdomain":
			parent = first(rootByDomain[asset.rootDomain])
		case "service":
			host, _ := asset.hostPort()
			parent = first(subByDomain[asset.domain], subByDomain[host],
				ipByAddr[asset.ip], ipByAddr[host], rootByDomain[asset.rootDomain], rootByDomain[host])
		case "endpoint":
			host, port := asset.hostPort()
			parent = first(serviceByHostPort[host+"|"+strconv.Itoa(port)], serviceByHost[host],
				subByDomain[host], subByDomain[asset.domain], ipByAddr[host], ipByAddr[asset.ip],
				rootByDomain[asset.rootDomain], rootByDomain[host])
		}
		if parent != "" && parent != key {
			parentOf[key] = parent
			nodes[key].Parent = parent
		}
	}
	return nodes, parentOf
}

// attachCompanyNodes parents attributed top-level roots/IPs/apps under their
// company. Unattributed assets stay top level.
func (d *DB) attachCompanyNodes(nodes map[string]*FindingAssetNode, parentOf map[string]string) error {
	want := map[int64]bool{}
	for _, node := range nodes {
		if node.Parent != "" || node.CompanyID <= 0 {
			continue
		}
		switch node.Kind {
		case "root_domain", "ip", "app":
			want[node.CompanyID] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	rows, err := d.Query(`SELECT id, COALESCE(name,'') FROM companies WHERE id=ANY($1::bigint[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	names := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, name := range names {
		key := companyKey(id)
		if _, ok := nodes[key]; ok {
			continue
		}
		if name == "" {
			name = "Company #" + strconv.FormatInt(id, 10)
		}
		nodes[key] = &FindingAssetNode{Key: key, Kind: "company", Label: name, CompanyID: id}
	}
	for _, node := range nodes {
		if node.Parent != "" || node.CompanyID <= 0 || node.Kind == "company" {
			continue
		}
		switch node.Kind {
		case "root_domain", "ip", "app":
			key := companyKey(node.CompanyID)
			if _, ok := nodes[key]; !ok {
				continue
			}
			node.Parent = key
			parentOf[node.Key] = key
		}
	}
	return nil
}

// sortFindingAssetNodes orders by count descending, label ascending, with the
// unlinked bucket last.
func sortFindingAssetNodes(nodes []FindingAssetNode) {
	sort.SliceStable(nodes, func(i, j int) bool {
		a, b := nodes[i], nodes[j]
		if (a.Kind == "none") != (b.Kind == "none") {
			return b.Kind == "none"
		}
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.Label < b.Label
	})
}

// truncateFindingAssetTree drops endpoint, then service levels when over the
// cap. Their counts already live in the parents.
func truncateFindingAssetTree(tree *FindingAssetTree, maxNodes int) {
	if maxNodes <= 0 || len(tree.Nodes) <= maxNodes {
		return
	}
	for _, kind := range []string{"endpoint", "service"} {
		kept := tree.Nodes[:0]
		for _, node := range tree.Nodes {
			if node.Kind == kind {
				continue
			}
			kept = append(kept, node)
		}
		tree.Nodes = kept
		tree.Truncated = true
		tree.DroppedKinds = append(tree.DroppedKinds, kind)
		if len(tree.Nodes) <= maxNodes {
			return
		}
	}
}

// applyAssetScope resolves the scope key to the subtree's asset ids.
func (d *DB) applyAssetScope(f FindingFilter) (FindingFilter, error) {
	scope := strings.TrimSpace(f.AssetScope)
	f.assetIDs, f.assetNone, f.assetMiss = nil, false, false
	if scope == "" {
		return f, nil
	}
	if scope == FindingUnassignedAsset {
		f.assetNone = true
		return f, nil
	}
	tree, err := d.buildFindingAssetTree(f, 0)
	if err != nil {
		return f, err
	}
	children := map[string][]FindingAssetNode{}
	byKey := map[string]FindingAssetNode{}
	for _, node := range tree.Nodes {
		byKey[node.Key] = node
		children[node.Parent] = append(children[node.Parent], node)
	}
	if _, ok := byKey[scope]; !ok {
		f.assetMiss = true
		return f, nil
	}
	seen := map[string]bool{scope: true}
	queue := []string{scope}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if id := byKey[key].AssetID; id > 0 {
			f.assetIDs = append(f.assetIDs, id)
		}
		for _, child := range children[key] {
			if seen[child.Key] {
				continue
			}
			seen[child.Key] = true
			queue = append(queue, child.Key)
		}
	}
	if len(f.assetIDs) == 0 {
		f.assetMiss = true
	}
	return f, nil
}

// assetIDContainments turns ids into jsonb containment operands.
func assetIDContainments(ids []int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, "["+strconv.FormatInt(id, 10)+"]")
	}
	return out
}
