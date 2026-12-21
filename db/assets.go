// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
)

// Asset is one row of the shared asset library.
type Asset struct {
	ID         int64   `json:"id"`
	Type       string  `json:"type"`
	CompanyID  *int64  `json:"company_id,omitempty"`
	TaskIDs    []int64 `json:"task_ids"`
	Domain     string  `json:"domain,omitempty"`
	RootDomain string  `json:"root_domain,omitempty"`
	IP         string  `json:"ip,omitempty"`
	CSegment   string  `json:"c_segment,omitempty"`
	Port       *int    `json:"port,omitempty"`
	ICP        string  `json:"icp,omitempty"`
	// ip assets
	BoundDomains []string         `json:"bound_domains,omitempty"`
	OpenPorts    []map[string]any `json:"open_ports,omitempty"`
	// subdomain assets
	RecordType  string   `json:"record_type,omitempty"`
	RecordValue []string `json:"record_value,omitempty"`
	// app assets
	BundleID       string `json:"bundle_id,omitempty"`
	AppName        string `json:"app_name,omitempty"`
	Category       string `json:"category,omitempty"`
	AppDescription string `json:"app_description,omitempty"`
	AppICP         string `json:"app_icp,omitempty"`
	// service assets
	URL           string           `json:"url,omitempty"`
	ServiceType   string           `json:"service_type,omitempty"`
	ServiceName   string           `json:"service_name,omitempty"`
	FaviconMMH3   string           `json:"favicon_mmh3,omitempty"`
	StatusCode    *int             `json:"status_code,omitempty"`
	ContentLength *int64           `json:"content_length,omitempty"`
	PageTitle     string           `json:"page_title,omitempty"`
	Technologies  []string         `json:"technologies,omitempty"`
	Auth          []map[string]any `json:"auth,omitempty"`
	// endpoint assets
	Method string           `json:"method,omitempty"`
	Params []map[string]any `json:"params,omitempty"`
	// bookkeeping
	Extra             map[string]any `json:"extra,omitempty"`
	LastSeen          string         `json:"last_seen"`
	TaskSource        string         `json:"task_source,omitempty"`
	TaskSourceSummary string         `json:"task_source_summary,omitempty"`
	TaskSourceNodeID  *int64         `json:"task_source_node_id,omitempty"`
}

// AuthItem documents the credential object stored in Auth.
type AuthItem struct {
	Type        string `json:"type,omitempty"`
	Username    string `json:"username,omitempty"`
	Password    string `json:"password,omitempty"`
	Token       string `json:"token,omitempty"`
	Description string `json:"description,omitempty"`
}

// ParamItem documents one endpoint parameter object.
type ParamItem struct {
	Location string `json:"location"`
	Name     string `json:"name"`
	Value    string `json:"value,omitempty"`
	Type     string `json:"type,omitempty"`
}

// PortService is one open_ports entry: {"port":22,"service":"ssh"}.
type PortService struct {
	Port    int    `json:"port"`
	Service string `json:"service,omitempty"`
}

// AssetStore works on the assets table. A non-nil tx pins every write to it.
type AssetStore struct {
	db      *DB
	company *CompanyStore
	tx      *sql.Tx
}

// Assets returns the asset store.
func (d *DB) Assets() *AssetStore { return &AssetStore{db: d, company: d.Companies()} }

// Companies returns the company store this asset store attributes against.
func (s *AssetStore) Companies() *CompanyStore { return s.company }

// withCompanyScopeMutation runs one write under the global scope-mutation lock,
// reusing the current transaction when nested.
func (s *AssetStore) withCompanyScopeMutation(fn func(*AssetStore) (int64, error)) (int64, error) {
	if s.tx != nil {
		return fn(s)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := lockCompanyScopeMutation(tx); err != nil {
		return 0, err
	}
	id, err := fn(&AssetStore{db: s.db, company: s.company, tx: tx})
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *AssetStore) resolveCompany(rootDomain, ipStr, icp string) (*int64, error) {
	if s.tx != nil {
		return resolveCompanyWithICP(s.tx, rootDomain, ipStr, icp)
	}
	return s.company.ResolveCompanyWithICP(rootDomain, ipStr, icp)
}

// calcCSegment derives the /24 (IPv4) or /48 (IPv6) network of an address.
func calcCSegment(ipStr string) string {
	if ipStr == "" {
		return ""
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return ""
	}
	if ip.To4() != nil {
		parts := strings.Split(ipStr, ".")
		if len(parts) != 4 {
			return ""
		}
		return parts[0] + "." + parts[1] + "." + parts[2] + ".0/24"
	}
	_, network, err := net.ParseCIDR(ipStr + "/48")
	if err != nil {
		return ""
	}
	return network.String()
}

// normalizeURL lowercases scheme and host and strips a bare root slash.
func normalizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	normalized := u.String()
	if u.Path == "/" && u.RawQuery == "" {
		normalized = strings.TrimSuffix(normalized, "/")
	}
	return normalized
}

// parseURL extracts a lowercase host, defaulted port and service name.
func parseURL(raw string) (domain string, port int, serviceName string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, ""
	}
	scheme := strings.ToLower(u.Scheme)
	domain = strings.ToLower(u.Hostname())
	port = defaultPort(scheme, u.Port())
	switch scheme {
	case "https":
		serviceName = "HTTPS"
	case "http":
		serviceName = "HTTP"
	default:
		serviceName = strings.ToUpper(scheme)
	}
	return
}

// marshalJSONBArray encodes a PostgreSQL jsonb[] literal; empty is "{}".
func marshalJSONBArray(items []map[string]any) (string, error) {
	if len(items) == 0 {
		return "{}", nil
	}
	parts := make([]string, len(items))
	for i, item := range items {
		encoded, err := json.Marshal(item)
		if err != nil {
			return "", err
		}
		text := strings.ReplaceAll(string(encoded), `\`, `\\`)
		text = strings.ReplaceAll(text, `"`, `\"`)
		parts[i] = `"` + text + `"`
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}

// marshalStringArray encodes a PostgreSQL text[] literal; empty is "{}".
func marshalStringArray(items []string) string {
	if len(items) == 0 {
		return "{}"
	}
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = `"` + strings.ReplaceAll(item, `"`, `\"`) + `"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func marshalPortServices(ports []PortService) (string, error) {
	items := make([]map[string]any, len(ports))
	for i, port := range ports {
		items[i] = map[string]any{"port": port.Port, "service": port.Service}
	}
	return marshalJSONBArray(items)
}

// nullableInt maps zero to NULL for optional integer columns.
func nullableInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

// UpsertRootDomainReq is the input of UpsertRootDomain.
type UpsertRootDomainReq struct {
	Domain string
	ICP    string
	TaskID int64
}

// UpsertRootDomain inserts or merges a root-domain asset.
func (s *AssetStore) UpsertRootDomain(req UpsertRootDomainReq) (int64, error) {
	domain := DomainKey(req.Domain)
	if domain == "" {
		return 0, fmt.Errorf("domain is required")
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertRootDomain(req)
		})
	}
	companyID, err := s.resolveCompany(domain, "", req.ICP)
	if err != nil {
		return 0, err
	}
	var icpVal any
	if req.ICP != "" {
		icpVal = req.ICP
	}
	var id int64
	err = s.tx.QueryRow(`
INSERT INTO assets(type, domain, root_domain, icp, company_id, company_source, task_ids)
VALUES ('root_domain', $1, $1, $2, $3, 'scope', $4::bigint[])
ON CONFLICT (domain) WHERE type = 'root_domain' DO UPDATE SET
    icp = COALESCE(EXCLUDED.icp, assets.icp),
    company_id = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    extra = assets.extra || EXCLUDED.extra,
    last_seen = now()
RETURNING id`, domain, icpVal, companyID, taskIDsLiteral(req.TaskID)).Scan(&id)
	return id, err
}

// ErrAssetIPInvalid marks a non-address value in an asset's ip field.
var ErrAssetIPInvalid = errors.New("invalid asset ip")

// ValidateAssetIP rejects hostnames in assets.ip: network attribution casts the
// column to inet, so a hostname there would silently never match.
func ValidateAssetIP(value string) error {
	if value == "" || net.ParseIP(value) != nil {
		return nil
	}
	return fmt.Errorf(
		"%w: ip must be an IPv4/IPv6 address, got %q. If this is a hostname, use type=subdomain and fill the domain field instead; "+
			"if you really need to register the address, resolve its A/AAAA records first, then fill ip with the resolved address",
		ErrAssetIPInvalid, value)
}

func taskIDsLiteral(taskID int64) string {
	if taskID > 0 {
		return fmt.Sprintf("{%d}", taskID)
	}
	return "{}"
}

// UpsertIPReq is the input of UpsertIP.
type UpsertIPReq struct {
	IP           string
	BoundDomains []string
	OpenPorts    []PortService
	TaskID       int64
}

// UpsertIP inserts or merges an IP asset.
func (s *AssetStore) UpsertIP(req UpsertIPReq) (int64, error) {
	if req.IP == "" {
		return 0, fmt.Errorf("ip is required")
	}
	if err := ValidateAssetIP(req.IP); err != nil {
		return 0, err
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertIP(req)
		})
	}
	companyID, err := s.resolveCompany("", req.IP, "")
	if err != nil {
		return 0, err
	}
	var segment any
	if segment = calcCSegment(req.IP); segment == "" {
		segment = nil
	}
	openPorts, err := marshalPortServices(req.OpenPorts)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.tx.QueryRow(`
INSERT INTO assets(type, ip, c_segment, bound_domains, open_ports, company_id, company_source, task_ids)
VALUES ('ip', $1, $2::cidr, $3::text[], $4::jsonb[], $5, 'scope', $6::bigint[])
ON CONFLICT (ip) WHERE type = 'ip' DO UPDATE SET
    bound_domains = (SELECT ARRAY(SELECT DISTINCT unnest(assets.bound_domains || EXCLUDED.bound_domains))),
    open_ports = (
        SELECT ARRAY(
            SELECT DISTINCT ON ((elem->>'port')::int) elem
            FROM unnest(assets.open_ports || EXCLUDED.open_ports) AS elem
            ORDER BY (elem->>'port')::int,
                     CASE WHEN elem->>'service' IS NOT NULL AND elem->>'service' <> '' THEN 0 ELSE 1 END
        )
    ),
    c_segment = COALESCE(assets.c_segment, EXCLUDED.c_segment),
    company_id = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    last_seen = now()
RETURNING id`, req.IP, segment, marshalStringArray(req.BoundDomains), openPorts, companyID, taskIDsLiteral(req.TaskID)).Scan(&id)
	return id, err
}

// AppendIPPort merges one open port into an existing IP asset.
func (s *AssetStore) AppendIPPort(ipStr string, port int, serviceName string) error {
	if ipStr == "" || port == 0 {
		return nil
	}
	entry, _ := json.Marshal(map[string]any{"port": port, "service": serviceName})
	_, err := s.db.Exec(`
UPDATE assets SET
    open_ports = (
        SELECT ARRAY(
            SELECT DISTINCT ON ((elem->>'port')::int) elem
            FROM unnest(open_ports || ARRAY[$1::jsonb]) AS elem
            ORDER BY (elem->>'port')::int,
                     CASE WHEN elem->>'service' IS NOT NULL AND elem->>'service' <> '' THEN 0 ELSE 1 END
        )
    ),
    last_seen = now()
WHERE type = 'ip' AND ip = $2`, string(entry), ipStr)
	return err
}

// AppendIPBoundDomain merges one hostname into an existing IP asset.
func (s *AssetStore) AppendIPBoundDomain(ipStr, domain string) error {
	if ipStr == "" || domain == "" {
		return nil
	}
	_, err := s.db.Exec(`
UPDATE assets SET
    bound_domains = (SELECT ARRAY(SELECT DISTINCT unnest(bound_domains || ARRAY[$1::text]))),
    last_seen = now()
WHERE type = 'ip' AND ip = $2`, domain, ipStr)
	return err
}

// UpsertSubdomainReq is the input of UpsertSubdomain.
type UpsertSubdomainReq struct {
	Domain      string
	RecordType  string
	RecordValue []string
	ICP         string
	TaskID      int64
}

// UpsertSubdomain inserts or merges a subdomain and registers its root domain
// and any A/AAAA addresses.
func (s *AssetStore) UpsertSubdomain(req UpsertSubdomainReq) (int64, error) {
	domain := DomainKey(req.Domain)
	if domain == "" {
		return 0, fmt.Errorf("domain is required")
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertSubdomain(req)
		})
	}
	rootDomain, _ := RootDomain(domain)
	if rootDomain == "" {
		rootDomain = domain
	}
	companyID, err := s.resolveCompany(rootDomain, "", req.ICP)
	if err != nil {
		return 0, err
	}
	_, _ = s.UpsertRootDomain(UpsertRootDomainReq{Domain: rootDomain, TaskID: req.TaskID})

	recordType := strings.TrimSpace(req.RecordType)
	var ipStr string
	if strings.EqualFold(recordType, "A") || strings.EqualFold(recordType, "AAAA") {
		recordType = strings.ToUpper(recordType)
		for _, value := range req.RecordValue {
			for _, part := range strings.Split(value, ",") {
				candidate := strings.TrimSpace(part)
				if candidate == "" || net.ParseIP(candidate) == nil {
					continue
				}
				if ipStr == "" {
					ipStr = candidate
				}
				_, _ = s.UpsertIP(UpsertIPReq{IP: candidate, BoundDomains: []string{domain}, TaskID: req.TaskID})
			}
		}
	}
	if companyID == nil && ipStr != "" {
		companyID, _ = s.resolveCompany("", ipStr, "")
	}
	var ipVal, segment, icpVal any
	if ipStr != "" {
		ipVal = ipStr
	}
	if segment = calcCSegment(ipStr); segment == "" {
		segment = nil
	}
	if req.ICP != "" {
		icpVal = req.ICP
	}
	var id int64
	err = s.tx.QueryRow(`
INSERT INTO assets(type, domain, root_domain, record_type, record_value, ip, c_segment, icp, company_id, company_source, task_ids)
VALUES ('subdomain', $1, $2, NULLIF($3, ''), $4::text[], $5, $6::cidr, $7, $8, 'scope', $9::bigint[])
ON CONFLICT (domain) WHERE type = 'subdomain' DO UPDATE SET
    root_domain = COALESCE(NULLIF(assets.root_domain, ''), EXCLUDED.root_domain),
    record_type = CASE
        WHEN COALESCE(EXCLUDED.record_type, '') = '' THEN assets.record_type
        WHEN COALESCE(assets.record_type, '') = '' THEN EXCLUDED.record_type
        WHEN UPPER(assets.record_type) IN ('A', 'AAAA') THEN assets.record_type
        WHEN UPPER(EXCLUDED.record_type) IN ('A', 'AAAA') THEN EXCLUDED.record_type
        ELSE assets.record_type
    END,
    ip = COALESCE(NULLIF(EXCLUDED.ip, ''), assets.ip),
    c_segment = COALESCE(EXCLUDED.c_segment, assets.c_segment),
    icp = COALESCE(EXCLUDED.icp, assets.icp),
    company_id = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    record_value = (SELECT ARRAY(SELECT DISTINCT unnest(COALESCE(assets.record_value, '{}'::text[]) || COALESCE(EXCLUDED.record_value, '{}'::text[])))),
    extra = COALESCE(assets.extra, '{}'::jsonb) || COALESCE(EXCLUDED.extra, '{}'::jsonb),
    last_seen = now()
RETURNING id`, domain, rootDomain, recordType, marshalStringArray(req.RecordValue), ipVal, segment, icpVal, companyID, taskIDsLiteral(req.TaskID)).Scan(&id)
	return id, err
}

// UpsertAppReq is the input of UpsertApp.
type UpsertAppReq struct {
	Name        string
	BundleID    string
	Category    string
	Description string
	ICP         string
	CompanyID   *int64
	TaskID      int64
}

// UpsertApp inserts or merges an app asset. CompanyID is an explicit override;
// without it the exact ICP decides.
func (s *AssetStore) UpsertApp(req UpsertAppReq) (int64, error) {
	if req.Name == "" {
		return 0, fmt.Errorf("app name is required")
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertApp(req)
		})
	}
	var companyID any
	companySource := "scope"
	if req.CompanyID != nil {
		companyID = *req.CompanyID
		companySource = "explicit"
	} else if resolved, err := s.resolveCompany("", "", req.ICP); err != nil {
		return 0, err
	} else if resolved != nil {
		companyID = *resolved
	}
	var bundle, category, description, icp any
	if req.BundleID != "" {
		bundle = req.BundleID
	}
	if req.Category != "" {
		category = req.Category
	}
	if req.Description != "" {
		description = req.Description
	}
	if req.ICP != "" {
		icp = req.ICP
	}
	taskIDs := taskIDsLiteral(req.TaskID)
	var id int64
	var err error
	if req.BundleID != "" {
		err = s.tx.QueryRow(`
INSERT INTO assets(type, bundle_id, app_name, category, app_description, app_icp, company_id, company_source, task_ids)
VALUES ('app', $1, $2, $3, $4, $5, $6, $7, $8::bigint[])
ON CONFLICT (bundle_id) WHERE type = 'app' AND bundle_id IS NOT NULL DO UPDATE SET
    app_name = COALESCE(EXCLUDED.app_name, assets.app_name),
    category = COALESCE(EXCLUDED.category, assets.category),
    app_description = COALESCE(EXCLUDED.app_description, assets.app_description),
    app_icp = COALESCE(EXCLUDED.app_icp, assets.app_icp),
    company_id = CASE
        WHEN EXCLUDED.company_source = 'explicit' THEN EXCLUDED.company_id
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN EXCLUDED.company_source = 'explicit' THEN 'explicit'
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    last_seen = now()
RETURNING id`, bundle, req.Name, category, description, icp, companyID, companySource, taskIDs).Scan(&id)
	} else {
		err = s.tx.QueryRow(`
INSERT INTO assets(type, bundle_id, app_name, category, app_description, app_icp, company_id, company_source, task_ids)
VALUES ('app', NULL, $1, $2, $3, $4, $5, $6, $7::bigint[])
ON CONFLICT (app_name) WHERE type = 'app' AND bundle_id IS NULL DO UPDATE SET
    category = COALESCE(EXCLUDED.category, assets.category),
    app_description = COALESCE(EXCLUDED.app_description, assets.app_description),
    app_icp = COALESCE(EXCLUDED.app_icp, assets.app_icp),
    company_id = CASE
        WHEN EXCLUDED.company_source = 'explicit' THEN EXCLUDED.company_id
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN EXCLUDED.company_source = 'explicit' THEN 'explicit'
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    last_seen = now()
RETURNING id`, req.Name, category, description, icp, companyID, companySource, taskIDs).Scan(&id)
	}
	return id, err
}

// UpsertHTTPServiceReq is the input of UpsertHTTPService.
type UpsertHTTPServiceReq struct {
	URL           string
	Technologies  []string
	StatusCode    *int
	ContentLength *int64
	PageTitle     string
	FaviconMMH3   string
	Auth          []map[string]any
	IP            string
	TaskID        int64
}

// UpsertHTTPService inserts or merges an HTTP service; host, port and root are
// derived from the URL.
func (s *AssetStore) UpsertHTTPService(req UpsertHTTPServiceReq) (int64, error) {
	if req.URL == "" {
		return 0, fmt.Errorf("url is required")
	}
	if err := ValidateAssetIP(req.IP); err != nil {
		return 0, err
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertHTTPService(req)
		})
	}
	normalized := normalizeURL(req.URL)
	domain, port, serviceName := parseURL(normalized)
	rootDomain, _ := RootDomain(domain)
	if rootDomain == "" {
		rootDomain = domain
	}
	companyID, err := s.resolveCompany(rootDomain, req.IP, "")
	if err != nil {
		return 0, err
	}
	auth, err := marshalJSONBArray(req.Auth)
	if err != nil {
		return 0, err
	}
	var domainVal, ipVal, segment, title, favicon any
	if domain != "" {
		domainVal = domain
	}
	if req.IP != "" {
		ipVal = req.IP
	}
	if segment = calcCSegment(req.IP); segment == "" {
		segment = nil
	}
	if req.PageTitle != "" {
		title = req.PageTitle
	}
	if req.FaviconMMH3 != "" {
		favicon = req.FaviconMMH3
	}
	var id int64
	err = s.tx.QueryRow(`
INSERT INTO assets(
    type, url, service_type, service_name, domain, ip, port, root_domain,
    c_segment, favicon_mmh3, technologies, status_code, content_length, page_title,
    auth, company_id, company_source, task_ids
)
VALUES (
    'service', $1, 'http', $2, $3, $4, $5, $6,
    $7::cidr, $8, $9::text[], $10, $11, $12,
    $13::jsonb[], $14, 'scope', $15::bigint[]
)
ON CONFLICT (url) WHERE type = 'service' AND service_type = 'http' DO UPDATE SET
    status_code = COALESCE(EXCLUDED.status_code, assets.status_code),
    content_length = COALESCE(EXCLUDED.content_length, assets.content_length),
    page_title = COALESCE(EXCLUDED.page_title, assets.page_title),
    favicon_mmh3 = COALESCE(EXCLUDED.favicon_mmh3, assets.favicon_mmh3),
    ip = COALESCE(EXCLUDED.ip, assets.ip),
    c_segment = COALESCE(EXCLUDED.c_segment, assets.c_segment),
    technologies = (SELECT ARRAY(SELECT DISTINCT unnest(assets.technologies || EXCLUDED.technologies))),
    auth = (
        SELECT ARRAY(
            SELECT DISTINCT ON (elem::text) elem
            FROM unnest(assets.auth || EXCLUDED.auth) AS elem
        )
    ),
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    company_id = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    last_seen = now()
RETURNING id`,
		normalized, serviceName, domainVal, ipVal, nullableInt(port), rootDomain,
		segment, favicon, marshalStringArray(req.Technologies), req.StatusCode,
		req.ContentLength, title, auth, companyID, taskIDsLiteral(req.TaskID),
	).Scan(&id)
	if err != nil {
		return 0, err
	}
	s.linkHostAssets(domain, rootDomain, req.TaskID)
	if req.IP != "" {
		var boundDomains []string
		if domain != "" {
			boundDomains = []string{domain}
		}
		var openPorts []PortService
		if port > 0 {
			openPorts = []PortService{{Port: port, Service: serviceName}}
		}
		_, _ = s.UpsertIP(UpsertIPReq{IP: req.IP, BoundDomains: boundDomains, OpenPorts: openPorts, TaskID: req.TaskID})
	}
	return id, nil
}

// UpsertOtherServiceReq is the input of UpsertOtherService.
type UpsertOtherServiceReq struct {
	Domain      string
	IP          string
	Port        int
	ServiceName string
	Auth        []map[string]any
	TaskID      int64
}

// UpsertOtherService inserts or merges a non-HTTP service.
func (s *AssetStore) UpsertOtherService(req UpsertOtherServiceReq) (int64, error) {
	if req.Domain == "" && req.IP == "" {
		return 0, fmt.Errorf("domain or ip is required")
	}
	if err := ValidateAssetIP(req.IP); err != nil {
		return 0, err
	}
	if req.Port == 0 {
		return 0, fmt.Errorf("port is required")
	}
	if req.ServiceName == "" {
		return 0, fmt.Errorf("service_name is required")
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertOtherService(req)
		})
	}
	serviceName := strings.ToLower(strings.TrimSpace(req.ServiceName))
	domain := DomainKey(req.Domain)
	var rootDomain string
	if domain != "" {
		rootDomain, _ = RootDomain(domain)
		if rootDomain == "" {
			rootDomain = domain
		}
	}
	companyID, err := s.resolveCompany(rootDomain, req.IP, "")
	if err != nil {
		return 0, err
	}
	auth, err := marshalJSONBArray(req.Auth)
	if err != nil {
		return 0, err
	}
	var domainVal, rootVal, ipVal, segment any
	if domain != "" {
		domainVal = domain
	}
	if rootDomain != "" {
		rootVal = rootDomain
	}
	if req.IP != "" {
		ipVal = req.IP
	}
	if segment = calcCSegment(req.IP); segment == "" {
		segment = nil
	}
	var id int64
	err = s.tx.QueryRow(`
INSERT INTO assets(
    type, service_type, service_name, domain, ip, port, root_domain,
    c_segment, auth, company_id, company_source, task_ids
)
VALUES ('service', 'other', $1, $2, $3, $4, $5, $6::cidr, $7::jsonb[], $8, 'scope', $9::bigint[])
ON CONFLICT (COALESCE(domain,''), COALESCE(ip,''), port, service_name) WHERE type = 'service' AND service_type = 'other' DO UPDATE SET
    domain = COALESCE(EXCLUDED.domain, assets.domain),
    ip = COALESCE(EXCLUDED.ip, assets.ip),
    c_segment = COALESCE(EXCLUDED.c_segment, assets.c_segment),
    auth = (
        SELECT ARRAY(
            SELECT DISTINCT ON (elem::text) elem
            FROM unnest(assets.auth || EXCLUDED.auth) AS elem
        )
    ),
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    company_id = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    last_seen = now()
RETURNING id`,
		serviceName, domainVal, ipVal, req.Port, rootVal, segment, auth, companyID, taskIDsLiteral(req.TaskID),
	).Scan(&id)
	if err != nil {
		return 0, err
	}
	if req.IP != "" {
		var boundDomains []string
		if domain != "" {
			boundDomains = []string{domain}
		}
		_, _ = s.UpsertIP(UpsertIPReq{
			IP:           req.IP,
			BoundDomains: boundDomains,
			OpenPorts:    []PortService{{Port: req.Port, Service: serviceName}},
			TaskID:       req.TaskID,
		})
	}
	s.linkHostAssets(domain, rootDomain, req.TaskID)
	return id, nil
}

// linkHostAssets registers a service or endpoint host as a root domain and, for
// a real hostname below it, as a subdomain. Failures are ignored.
func (s *AssetStore) linkHostAssets(domain, rootDomain string, taskID int64) {
	if rootDomain != "" {
		_, _ = s.UpsertRootDomain(UpsertRootDomainReq{Domain: rootDomain, TaskID: taskID})
	}
	if domain != "" && domain != rootDomain && net.ParseIP(domain) == nil {
		_, _ = s.UpsertSubdomain(UpsertSubdomainReq{Domain: domain, TaskID: taskID})
	}
}

// UpsertEndpointReq is the input of UpsertEndpoint.
type UpsertEndpointReq struct {
	URL    string
	Method string
	Params []map[string]any
	IP     string
	TaskID int64
}

// UpsertEndpoint inserts or merges an endpoint; host, port and root come from
// the URL.
func (s *AssetStore) UpsertEndpoint(req UpsertEndpointReq) (int64, error) {
	if req.URL == "" {
		return 0, fmt.Errorf("url is required")
	}
	if req.Method == "" {
		return 0, fmt.Errorf("method is required")
	}
	if err := ValidateAssetIP(req.IP); err != nil {
		return 0, err
	}
	if s.tx == nil {
		return s.withCompanyScopeMutation(func(scoped *AssetStore) (int64, error) {
			return scoped.UpsertEndpoint(req)
		})
	}
	normalized := normalizeURL(req.URL)
	method := strings.ToUpper(req.Method)
	domain, port, _ := parseURL(normalized)
	rootDomain, _ := RootDomain(domain)
	if rootDomain == "" {
		rootDomain = domain
	}
	companyID, err := s.resolveCompany(rootDomain, req.IP, "")
	if err != nil {
		return 0, err
	}
	params, err := marshalJSONBArray(req.Params)
	if err != nil {
		return 0, err
	}
	var domainVal, rootVal, ipVal, segment any
	if domain != "" {
		domainVal = domain
	}
	if rootDomain != "" {
		rootVal = rootDomain
	}
	if req.IP != "" {
		ipVal = req.IP
	}
	if segment = calcCSegment(req.IP); segment == "" {
		segment = nil
	}
	var id int64
	err = s.tx.QueryRow(`
INSERT INTO assets(
    type, url, method, domain, ip, port, root_domain,
    params, company_id, company_source, task_ids, c_segment
)
VALUES ('endpoint', $1, $2, $3, $4, $5, $6, $7::jsonb[], $8, 'scope', $9::bigint[], $10::cidr)
ON CONFLICT (url, method) WHERE type = 'endpoint' DO UPDATE SET
    params = (
        SELECT ARRAY(
            SELECT DISTINCT ON ((elem->>'location'), (elem->>'name')) elem
            FROM unnest(assets.params || EXCLUDED.params) AS elem
            ORDER BY (elem->>'location'), (elem->>'name'), elem::text DESC
        )
    ),
    ip = COALESCE(EXCLUDED.ip, assets.ip),
    c_segment = COALESCE(EXCLUDED.c_segment, assets.c_segment),
    task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(assets.task_ids || EXCLUDED.task_ids))),
    company_id = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN assets.company_id
        ELSE COALESCE(EXCLUDED.company_id, assets.company_id)
    END,
    company_source = CASE
        WHEN assets.company_source = 'explicit' AND assets.company_id IS NOT NULL THEN 'explicit'
        WHEN EXCLUDED.company_id IS NOT NULL THEN 'scope'
        ELSE assets.company_source
    END,
    last_seen = now()
RETURNING id`,
		normalized, method, domainVal, ipVal, nullableInt(port), rootVal,
		params, companyID, taskIDsLiteral(req.TaskID), segment,
	).Scan(&id)
	if err != nil {
		return 0, err
	}
	s.linkHostAssets(domain, rootDomain, req.TaskID)
	if req.IP != "" {
		_, _ = s.UpsertIP(UpsertIPReq{IP: req.IP, TaskID: req.TaskID})
	}
	return id, nil
}

const assetSelectCols = `SELECT id, type, company_id, array_to_json(task_ids)::text,
       COALESCE(domain,''), COALESCE(root_domain,''), COALESCE(ip,''),
       COALESCE(c_segment::text,''), port,
       COALESCE(icp,''), array_to_json(bound_domains)::text, array_to_json(open_ports)::text, COALESCE(record_type,''),
       array_to_json(record_value)::text, COALESCE(bundle_id,''), COALESCE(app_name,''),
       COALESCE(category,''), COALESCE(app_description,''), COALESCE(app_icp,''),
       COALESCE(url,''), COALESCE(service_type,''), COALESCE(service_name,''),
       COALESCE(favicon_mmh3,''), status_code, content_length,
       COALESCE(page_title,''), array_to_json(technologies)::text, array_to_json(auth)::text,
       COALESCE(method,''), array_to_json(params)::text, extra, last_seen::text
FROM assets`

// QueryByType lists assets of one type newest first.
func (s *AssetStore) QueryByType(typ string, limit, offset int) ([]*Asset, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.Query(assetSelectCols+`
WHERE type = $1
ORDER BY last_seen DESC, id DESC
LIMIT $2 OFFSET $3`, typ, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAssets(rows)
}

// CountByType counts assets of one type.
func (s *AssetStore) CountByType(typ string) (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT count(*) FROM assets WHERE type = $1`, typ).Scan(&count)
	return count, err
}

// QueryByCompany lists assets owned by a company, optionally of one type.
func (s *AssetStore) QueryByCompany(companyID int64, typ string, limit, offset int) ([]*Asset, error) {
	query := assetSelectCols + ` WHERE company_id = $1`
	args := []any{companyID}
	if typ != "" {
		args = append(args, typ)
		query += fmt.Sprintf(` AND type = $%d`, len(args))
	}
	query += pageClause(&args, limit, offset)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAssets(rows)
}

// CountByCompany counts a company's assets, optionally of one type.
func (s *AssetStore) CountByCompany(companyID int64, typ string) (int, error) {
	query := `SELECT count(*) FROM assets WHERE company_id = $1`
	args := []any{companyID}
	if typ != "" {
		args = append(args, typ)
		query += fmt.Sprintf(` AND type = $%d`, len(args))
	}
	var count int
	err := s.db.QueryRow(query, args...).Scan(&count)
	return count, err
}

func pageClause(args *[]any, limit, offset int) string {
	query := ` ORDER BY last_seen DESC, id DESC`
	if limit > 0 {
		*args = append(*args, limit)
		query += fmt.Sprintf(` LIMIT $%d`, len(*args))
	}
	if offset > 0 {
		*args = append(*args, offset)
		query += fmt.Sprintf(` OFFSET $%d`, len(*args))
	}
	return query
}

// QueryByTask lists a task's assets and hydrates their task-source metadata.
func (s *AssetStore) QueryByTask(taskID int64, typ string, limit, offset int) ([]*Asset, error) {
	query := assetSelectCols + ` WHERE task_ids @> ARRAY[$1]::bigint[]`
	args := []any{taskID}
	if typ != "" {
		args = append(args, typ)
		query += fmt.Sprintf(` AND type = $%d`, len(args))
	}
	query += pageClause(&args, limit, offset)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets, err := scanAssets(rows)
	if err != nil {
		return nil, err
	}
	if err := s.hydrateTaskAssetSources(taskID, assets); err != nil {
		return nil, err
	}
	return assets, nil
}

// CountByTask counts a task's assets, optionally of one type.
func (s *AssetStore) CountByTask(taskID int64, typ string) (int, error) {
	query := `SELECT count(*) FROM assets WHERE task_ids @> ARRAY[$1]::bigint[]`
	args := []any{taskID}
	if typ != "" {
		args = append(args, typ)
		query += fmt.Sprintf(` AND type = $%d`, len(args))
	}
	var count int
	err := s.db.QueryRow(query, args...).Scan(&count)
	return count, err
}

// CountsByTypeForTask groups a task's asset counts by type.
func (s *AssetStore) CountsByTypeForTask(taskID int64) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT type, COUNT(*) FROM assets WHERE task_ids @> ARRAY[$1]::bigint[] GROUP BY type`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTypeCounts(rows)
}

// DeleteByTaskID deletes assets owned only by taskID and detaches taskID
// elsewhere. Full task deletion uses its own coordinated transaction.
func (s *AssetStore) DeleteByTaskID(taskID int64) (int64, error) {
	result, err := s.db.Exec(`DELETE FROM assets WHERE task_ids @> ARRAY[$1]::bigint[] AND task_ids = ARRAY[$1]::bigint[]`, taskID)
	if err != nil {
		return 0, err
	}
	deleted, _ := result.RowsAffected()
	if _, err := s.db.Exec(`UPDATE assets SET task_ids = array_remove(task_ids, $1) WHERE task_ids @> ARRAY[$1]::bigint[]`, taskID); err != nil {
		return deleted, err
	}
	return deleted, nil
}

// HostsByTask lists the exact host candidates of a task's assets.
func (s *AssetStore) HostsByTask(taskID int64) ([]string, error) {
	rows, err := s.db.Query(`
SELECT COALESCE(domain,''), COALESCE(ip,''), COALESCE(url,'')
FROM assets WHERE task_ids @> ARRAY[$1]::bigint[]`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hosts := map[string]struct{}{}
	add := func(host string) {
		host = strings.TrimSpace(strings.ToLower(host))
		if host != "" {
			hosts[host] = struct{}{}
		}
	}
	for rows.Next() {
		var domain, ip, rawURL string
		if err := rows.Scan(&domain, &ip, &rawURL); err != nil {
			return nil, err
		}
		add(domain)
		add(ip)
		if parsed, err := url.Parse(rawURL); err == nil {
			add(parsed.Hostname())
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(hosts))
	for host := range hosts {
		out = append(out, host)
	}
	sort.Strings(out)
	return out, nil
}

// HostsForTaskDeletion lists hosts owned by a task or its exploration that no
// other live task references.
func (s *AssetStore) HostsForTaskDeletion(taskID, explorationID int64) ([]string, error) {
	return hostsForTaskDeletion(s.db, taskID, explorationID)
}

type rowsQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func hostsForTaskDeletion(q rowsQuerier, taskID, explorationID int64) ([]string, error) {
	rows, err := q.Query(`
WITH current_assets AS (
  SELECT id FROM assets WHERE task_ids @> ARRAY[$1]::bigint[]
  UNION
  SELECT ea.asset_id
  FROM exploration_anchors ea
  JOIN exploration_nodes n ON n.id=ea.node_id
  WHERE n.exploration_id=$2
),
other_assets AS (
  SELECT DISTINCT a.id
  FROM assets a
  WHERE EXISTS (
    SELECT 1 FROM tasks t
    WHERE t.id<>$1 AND t.deleted_at IS NULL AND t.id=ANY(a.task_ids)
  ) OR EXISTS (
    SELECT 1
    FROM exploration_anchors ea
    JOIN exploration_nodes n ON n.id=ea.node_id
    JOIN tasks t ON t.exploration_id=n.exploration_id
    WHERE ea.asset_id=a.id AND t.id<>$1 AND t.deleted_at IS NULL
  )
)
SELECT COALESCE(a.domain,''), COALESCE(a.ip,''), COALESCE(a.url,''), true
FROM assets a JOIN current_assets c ON c.id=a.id
UNION ALL
SELECT COALESCE(a.domain,''), COALESCE(a.ip,''), COALESCE(a.url,''), false
FROM assets a JOIN other_assets o ON o.id=a.id`, taskID, explorationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	candidates := map[string]struct{}{}
	protected := map[string]struct{}{}
	add := func(dst map[string]struct{}, raw string) {
		raw = strings.TrimSpace(strings.ToLower(raw))
		if raw != "" {
			dst[raw] = struct{}{}
		}
	}
	for rows.Next() {
		var domain, ip, rawURL string
		var candidate bool
		if err := rows.Scan(&domain, &ip, &rawURL, &candidate); err != nil {
			return nil, err
		}
		dst := protected
		if candidate {
			dst = candidates
		}
		add(dst, domain)
		add(dst, ip)
		if parsed, err := url.Parse(rawURL); err == nil {
			add(dst, parsed.Hostname())
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(candidates))
	for host := range candidates {
		if _, shared := protected[host]; !shared {
			out = append(out, host)
		}
	}
	sort.Strings(out)
	return out, nil
}

// GetByIDs returns the assets with the given ids, newest first.
func (s *AssetStore) GetByIDs(ids []int64) ([]*Asset, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	query := assetSelectCols + " WHERE id IN (" + strings.Join(placeholders, ",") + ") ORDER BY last_seen DESC"
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAssets(rows)
}

// DeleteByCompanyID hard-deletes a company's assets and returns the count.
func (s *AssetStore) DeleteByCompanyID(companyID int64) (int64, error) {
	result, err := s.db.Exec(`DELETE FROM assets WHERE company_id = $1`, companyID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// DeleteByHost hard-deletes every asset of one exact host. A root domain also
// takes its subdomains and their child assets; a subdomain or IP takes only its
// own. Returns deleted counts by type.
func (s *AssetStore) DeleteByHost(host string) (map[string]int64, error) {
	normalized := DomainKey(host)
	if normalized == "" {
		return nil, fmt.Errorf("host is required")
	}
	rows, err := s.db.Query(`
DELETE FROM assets
WHERE domain = $1 OR root_domain = $1 OR ip = $1
RETURNING type`, normalized)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var typ string
		if err := rows.Scan(&typ); err != nil {
			return nil, err
		}
		counts[typ]++
	}
	return counts, rows.Err()
}

// DeleteByIDs hard-deletes the given ids and returns the count.
func (s *AssetStore) DeleteByIDs(ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	result, err := s.db.Exec("DELETE FROM assets WHERE id IN ("+strings.Join(placeholders, ",")+")", args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CountsByType returns asset counts per type.
func (s *AssetStore) CountsByType() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT type, COUNT(*) FROM assets GROUP BY type`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTypeCounts(rows)
}

func scanTypeCounts(rows *sql.Rows) (map[string]int, error) {
	counts := map[string]int{}
	for rows.Next() {
		var typ string
		var count int
		if err := rows.Scan(&typ, &count); err != nil {
			return nil, err
		}
		counts[typ] = count
	}
	return counts, rows.Err()
}

// scanAssets reads the wide asset projection.
func scanAssets(rows *sql.Rows) ([]*Asset, error) {
	var out []*Asset
	for rows.Next() {
		asset := &Asset{}
		var taskIDs, boundDomains, openPorts, recordValues, technologies, auth, params, extra []byte
		var companyID, port, statusCode, contentLength sql.NullInt64
		if err := rows.Scan(
			&asset.ID, &asset.Type, &companyID, &taskIDs,
			&asset.Domain, &asset.RootDomain, &asset.IP, &asset.CSegment, &port,
			&asset.ICP, &boundDomains, &openPorts, &asset.RecordType,
			&recordValues, &asset.BundleID, &asset.AppName,
			&asset.Category, &asset.AppDescription, &asset.AppICP,
			&asset.URL, &asset.ServiceType, &asset.ServiceName,
			&asset.FaviconMMH3, &statusCode, &contentLength,
			&asset.PageTitle, &technologies, &auth,
			&asset.Method, &params, &extra, &asset.LastSeen,
		); err != nil {
			return nil, err
		}
		if companyID.Valid {
			id := companyID.Int64
			asset.CompanyID = &id
		}
		if port.Valid {
			value := int(port.Int64)
			asset.Port = &value
		}
		if statusCode.Valid {
			value := int(statusCode.Int64)
			asset.StatusCode = &value
		}
		if contentLength.Valid {
			value := contentLength.Int64
			asset.ContentLength = &value
		}
		if len(taskIDs) > 0 {
			_ = json.Unmarshal(taskIDs, &asset.TaskIDs)
		}
		if len(boundDomains) > 0 {
			_ = json.Unmarshal(boundDomains, &asset.BoundDomains)
		}
		if len(openPorts) > 0 {
			_ = json.Unmarshal(openPorts, &asset.OpenPorts)
		}
		if len(recordValues) > 0 {
			_ = json.Unmarshal(recordValues, &asset.RecordValue)
		}
		if len(technologies) > 0 {
			_ = json.Unmarshal(technologies, &asset.Technologies)
		}
		if len(auth) > 0 {
			_ = json.Unmarshal(auth, &asset.Auth)
		}
		if len(params) > 0 {
			_ = json.Unmarshal(params, &asset.Params)
		}
		if len(extra) > 0 {
			_ = json.Unmarshal(extra, &asset.Extra)
		}
		out = append(out, asset)
	}
	return out, rows.Err()
}
