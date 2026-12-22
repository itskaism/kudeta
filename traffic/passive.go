// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	passiveBodyReadLimit   = 64 * 1024 // 64 KiB cap per scanned response body
	passiveDefaultLimit    = 50
	passiveMaxLimit        = 200
	passiveMaxEvidenceLen  = 240
	defaultPassiveScanRows = 2000
	maxPassiveScanRows     = 5000
)

// PassiveScanOptions scopes a zero-packet passive security scan over captured traffic.
type PassiveScanOptions struct {
	Host        string `json:"host,omitempty"`
	TaskID      int64  `json:"task_id,omitempty"`
	MinSeverity string `json:"min_severity,omitempty"` // high | medium | low | info
	Limit       int    `json:"limit,omitempty"`        // default 50, max 200
	MaxRows     int    `json:"max_rows,omitempty"`     // default 2000, hard max 5000
}

// PassiveFinding is one deduplicated passive observation over already-captured traffic.
type PassiveFinding struct {
	RuleID       string `json:"rule_id"`
	Severity     string `json:"severity"`
	Title        string `json:"title"`
	Host         string `json:"host"`
	PathTemplate string `json:"path_template"`
	ExchangeID   string `json:"exchange_id"`
	SampleURL    string `json:"sample_url"`
	Evidence     string `json:"evidence"`
	Count        int    `json:"count"`
}

type secretPattern struct {
	label string
	re    *regexp.Regexp
	isPEM bool
}

var passiveSecretPatterns = []secretPattern{
	{label: "AWS access key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{label: "private key block", re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY-----`), isPEM: true},
	{label: "GitHub token", re: regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_]{36,}\b`)},
	{label: "GitHub fine-grained token", re: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
	{label: "GitLab token", re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`)},
	{label: "Stripe live key", re: regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{24,}\b`)},
	{label: "Slack token", re: regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}\b`)},
	{label: "Google API key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{label: "SendGrid API key", re: regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}\b`)},
	{label: "npm token", re: regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`)},
	{label: "Anthropic API key", re: regexp.MustCompile(`\bsk-ant-api03-[A-Za-z0-9_-]{20,}\b`)},
	{label: "HuggingFace token", re: regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}\b`)},
}

type debugPattern struct {
	label string
	re    *regexp.Regexp
}

var passiveDebugPatterns = []debugPattern{
	{label: "Go goroutine stack trace", re: regexp.MustCompile(`goroutine \d+ \[[^\]]+\]:\r?\n`)},
	{label: "Python traceback", re: regexp.MustCompile(`Traceback \(most recent call last\):\r?\n\s+File "[^"]+", line \d+`)},
	{label: "Java/Spring stack trace", re: regexp.MustCompile(`(?:[\w$]+\.)+[\w$]*(?:Exception|Error|Throwable)(?::[^\r\n]{0,200})?\r?\n\s+at\s+(?:[\w$]+\.){2,}[\w$<>]+\([^)\r\n]+:\d+\)`)},
	{label: "PHP fatal error", re: regexp.MustCompile(`(?:Fatal error|Parse error|Uncaught [A-Za-z0-9_\\]+):\s+[^\r\n]{1,200}\s+in\s+(?:/|[A-Za-z]:\\)[^\s\r\n]+\.php(?:\s+on\s+line\s+\d+|:\d+)`)},
	{label: "Django debug page", re: regexp.MustCompile(`You're seeing this error because you have <code>DEBUG = True</code>`)},
	{label: "Rails debug page", re: regexp.MustCompile(`Action Controller: Exception caught`)},
	{label: "MySQL syntax error", re: regexp.MustCompile(`You have an error in your SQL syntax; check the manual`)},
	{label: "PostgreSQL error", re: regexp.MustCompile(`PG::(?:SyntaxError|UndefinedTable|UndefinedColumn|InvalidTextRepresentation|Error):[^\r\n]{0,160}`)},
	{label: "SQLSTATE error", re: regexp.MustCompile(`SQLSTATE\[[0-9A-Z]{5}\][^\r\n]{0,160}`)},
	{label: "Oracle SQL error", re: regexp.MustCompile(`ORA-\d{5}:\s+[A-Za-z][^\r\n]{0,160}`)},
	{label: "MSSQL error", re: regexp.MustCompile(`(?:Microsoft OLE DB Provider for (?:SQL Server|ODBC Drivers)|Unclosed quotation mark after the character string)[^\r\n]{0,160}`)},
	{label: "SQLite error", re: regexp.MustCompile(`(?:sqlite3\.OperationalError|SQLite3::SQLException):[^\r\n]{0,160}`)},
	{label: "psycopg2 error", re: regexp.MustCompile(`psycopg2\.(?:ProgrammingError|OperationalError|DataError):[^\r\n]{0,160}`)},
}

var (
	reSessionSIDToken  = regexp.MustCompile(`(?:^|[._-])sid(?:$|[._-])`)
	reSensitiveEnvLine = regexp.MustCompile(`(?m)^(DB_PASSWORD|DB_PASS|DB_USERNAME|APP_KEY|APP_SECRET|SECRET_KEY|AWS_SECRET_ACCESS_KEY|AWS_ACCESS_KEY_ID|DATABASE_URL|REDIS_PASSWORD|JWT_SECRET|PRIVATE_KEY|SMTP_PASSWORD|STRIPE_SECRET)\s*=\s*\S+`)
	reGenericEnvLine   = regexp.MustCompile(`(?m)^([A-Z][A-Z0-9_]{2,})=[^\r\n]+`)
	reEnvPath          = regexp.MustCompile(`(?i)/(?:\.env(?:\.[a-z0-9_-]+)?)$`)
	reJWT              = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`)
)

type passiveKey struct {
	ruleID       string
	host         string
	pathTemplate string
}

type passiveHit struct {
	ruleID    string
	severity  string
	title     string
	evidence  string
	sampleURL string
}

// PassiveScan analyzes already-captured traffic in traffic.db without sending
// any network packets. Findings are deduplicated by (rule_id, host, path_template).
func (t *Traffic) PassiveScan(ctx context.Context, opts PassiveScanOptions) ([]PassiveFinding, error) {
	if t == nil || t.db == nil {
		return nil, fmt.Errorf("traffic recording store unavailable")
	}
	minRank, err := parseSeverityRank(opts.MinSeverity)
	if err != nil {
		return nil, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = passiveDefaultLimit
	}
	if limit > passiveMaxLimit {
		limit = passiveMaxLimit
	}

	if err := t.FlushContext(ctx); err != nil {
		return nil, err
	}

	var (
		qb   strings.Builder
		args []any
	)
	qb.WriteString(`SELECT e.id, e.host, e.url_template, e.url, e.status, e.content_type, e.path,
COALESCE(b.req_head, ''), COALESCE(b.resp_head, ''), b.resp_body, b.resp_blob
FROM exchanges e
LEFT JOIN exchange_bodies b ON b.id = e.id`)
	if opts.TaskID > 0 {
		qb.WriteString(` JOIN exchange_meta m ON m.exchange_id = e.id`)
	}
	qb.WriteString(` WHERE 1=1`)
	if opts.TaskID > 0 {
		qb.WriteString(` AND m.task_id = ?`)
		args = append(args, opts.TaskID)
	}
	if strings.TrimSpace(opts.Host) != "" {
		hostName, port, err := normalizeSearchHost(opts.Host)
		if err != nil {
			return nil, err
		}
		qb.WriteString(` AND e.host = ?`)
		args = append(args, hostName)
		if port != "" {
			authority := net.JoinHostPort(hostName, port)
			qb.WriteString(` AND (e.url LIKE ? OR e.url LIKE ? OR e.url LIKE ?)`)
			args = append(args, "%://"+authority+"/%", "%://"+authority+"?%", "%://"+authority)
		}
	}
	scanRows := opts.MaxRows
	if scanRows <= 0 {
		scanRows = defaultPassiveScanRows
	}
	if scanRows > maxPassiveScanRows {
		scanRows = maxPassiveScanRows
	}
	qb.WriteString(` ORDER BY e.ts DESC, e.id DESC LIMIT ?`)
	args = append(args, scanRows)

	rows, err := t.db.QueryContext(ctx, qb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	dedup := make(map[passiveKey]*PassiveFinding)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var (
			id, host, urlTemplate, rawURL, contentType, legacyPath string
			status                                                 int
			reqHead, respHead                                      string
			respBody                                               []byte
			respBlob                                               sql.NullString
		)
		if err := rows.Scan(&id, &host, &urlTemplate, &rawURL, &status, &contentType, &legacyPath,
			&reqHead, &respHead, &respBody, &respBlob); err != nil {
			return nil, err
		}

		parsedURL, _ := url.Parse(rawURL)
		if urlTemplate == "" && parsedURL != nil {
			urlTemplate = urlTemplateOf(parsedURL)
		}
		if host == "" && parsedURL != nil {
			host = strings.ToLower(parsedURL.Hostname())
		}

		if respHead == "" && legacyPath != "" {
			reqHead, respHead, respBody = t.readLegacyPassivePreview(legacyPath)
		}

		reqHeaders := parseStoredHeaders(reqHead)
		respHeaders := parseStoredHeaders(respHead)
		bodyText := t.loadPassiveBodyText(contentType, respBody, respBlob)

		hits := evaluatePassiveRules(parsedURL, rawURL, status, contentType, reqHeaders, respHeaders, respHead, bodyText)
		for _, hit := range hits {
			key := passiveKey{ruleID: hit.ruleID, host: host, pathTemplate: urlTemplate}
			sampleURL := hit.sampleURL
			if sampleURL == "" {
				sampleURL = redactURLSecrets(rawURL)
			}
			evidence := clipPassiveEvidence(redactAllSecrets(hit.evidence))

			if existing, ok := dedup[key]; ok {
				existing.Count++
				if severityRank(hit.severity) > severityRank(existing.Severity) {
					existing.Severity = hit.severity
					existing.Title = hit.title
					existing.Evidence = evidence
					existing.ExchangeID = id
					existing.SampleURL = sampleURL
				}
				continue
			}
			dedup[key] = &PassiveFinding{
				RuleID:       hit.ruleID,
				Severity:     hit.severity,
				Title:        hit.title,
				Host:         host,
				PathTemplate: urlTemplate,
				ExchangeID:   id,
				SampleURL:    sampleURL,
				Evidence:     evidence,
				Count:        1,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]PassiveFinding, 0, len(dedup))
	for _, f := range dedup {
		if severityRank(f.Severity) >= minRank {
			out = append(out, *f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if ri, rj := severityRank(out[i].Severity), severityRank(out[j].Severity); ri != rj {
			return ri > rj
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].RuleID != out[j].RuleID {
			return out[i].RuleID < out[j].RuleID
		}
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].PathTemplate < out[j].PathTemplate
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (t *Traffic) loadPassiveBodyText(contentType string, inline []byte, blob sql.NullString) string {
	if isBinaryBody(contentType, inline) || bytes.HasPrefix(inline, []byte("[binary ")) {
		return ""
	}
	raw := inline
	if blob.Valid && blob.String != "" {
		if data, _, err := t.BlobRange(blob.String, 0, passiveBodyReadLimit); err == nil {
			raw = data
		}
	}
	raw = clipBytes(raw, passiveBodyReadLimit)
	if len(raw) == 0 || isBinaryBody(contentType, raw) {
		return ""
	}
	return string(raw)
}

func (t *Traffic) readLegacyPassivePreview(legacy string) (reqHead, respHead string, respBody []byte) {
	if !filepath.IsLocal(legacy) {
		return "", "", nil
	}
	if f, err := os.Open(filepath.Join(t.dir, legacy, "request.http")); err == nil {
		reqHead, _, _ = splitLegacyEvidence(f)
		_ = f.Close()
	}
	if f, err := os.Open(filepath.Join(t.dir, legacy, "response.http")); err == nil {
		var r io.Reader
		respHead, r, err = splitLegacyEvidence(f)
		if err == nil && r != nil {
			respBody, _ = io.ReadAll(io.LimitReader(r, passiveBodyReadLimit))
		}
		_ = f.Close()
	}
	return reqHead, respHead, respBody
}

func evaluatePassiveRules(u *url.URL, rawURL string, status int, contentType string, reqHeaders, respHeaders http.Header, respHead, body string) []passiveHit {
	var hits []passiveHit
	if hit, ok := checkSecretLeak(respHead, body); ok {
		hits = append(hits, hit)
	}
	if hit, ok := checkCORS(u, reqHeaders, respHeaders); ok {
		hits = append(hits, hit)
	}
	if hit, ok := checkStackTraceDebug(u, contentType, body); ok {
		hits = append(hits, hit)
	}
	if hit, ok := checkInsecureSessionCookie(u, respHeaders); ok {
		hits = append(hits, hit)
	}
	if hit, ok := checkSensitiveEnvOrGitExposure(u, status, body); ok {
		hits = append(hits, hit)
	}
	if hit, ok := checkExposedSourceMap(u, status, contentType, respHeaders); ok {
		hits = append(hits, hit)
	}
	if hit, ok := checkJWTInURL(u, rawURL); ok {
		hits = append(hits, hit)
	}
	return hits
}

func checkSecretLeak(respHead, body string) (passiveHit, bool) {
	scan := func(src, where string) (passiveHit, bool) {
		if src == "" {
			return passiveHit{}, false
		}
		for _, pat := range passiveSecretPatterns {
			if match := pat.re.FindString(src); match != "" {
				var redacted string
				if pat.isPEM {
					redacted = match + " [REDACTED]"
				} else {
					redacted = redactSecretValue(match)
				}
				return passiveHit{
					ruleID:   "secret-leak",
					severity: "high",
					title:    "Potential secret or private key exposed in response",
					evidence: fmt.Sprintf("%s detected in %s: %s", pat.label, where, redacted),
				}, true
			}
		}
		return passiveHit{}, false
	}
	if hit, ok := scan(body, "response body"); ok {
		return hit, true
	}
	return scan(respHead, "response headers")
}

func checkCORS(u *url.URL, reqHeaders, respHeaders http.Header) (passiveHit, bool) {
	if !strings.EqualFold(strings.TrimSpace(respHeaders.Get("Access-Control-Allow-Credentials")), "true") {
		return passiveHit{}, false
	}
	acao := strings.TrimSpace(respHeaders.Get("Access-Control-Allow-Origin"))
	if acao == "" {
		return passiveHit{}, false
	}
	if acao == "*" {
		return passiveHit{
			ruleID:   "cors-wildcard-credentials",
			severity: "high",
			title:    "CORS allows wildcard origin with credentials",
			evidence: "Access-Control-Allow-Origin: * combined with Access-Control-Allow-Credentials: true",
		}, true
	}
	reqOrigin := strings.TrimSpace(reqHeaders.Get("Origin"))
	if reqOrigin == "" {
		return passiveHit{}, false
	}
	if strings.EqualFold(acao, reqOrigin) && !sameOrigin(reqOrigin, u) {
		return passiveHit{
			ruleID:   "cors-reflected-credentials",
			severity: "high",
			title:    "CORS reflects cross-origin Origin header with credentials",
			evidence: fmt.Sprintf("Origin %q reflected in Access-Control-Allow-Origin with Access-Control-Allow-Credentials: true", reqOrigin),
		}, true
	}
	return passiveHit{}, false
}

func checkStackTraceDebug(u *url.URL, contentType, body string) (passiveHit, bool) {
	if body == "" {
		return passiveHit{}, false
	}
	mediaType := normalizeMediaType(contentType)
	if mediaType == "text/css" || mediaType == "image/svg+xml" {
		return passiveHit{}, false
	}
	if u != nil {
		lowerPath := strings.ToLower(u.Path)
		if strings.HasSuffix(lowerPath, ".css") || strings.HasSuffix(lowerPath, ".svg") {
			return passiveHit{}, false
		}
	}

	// Compound framework debug checks avoid matching ordinary docs or comments.
	if strings.Contains(body, "Werkzeug Debugger") &&
		(strings.Contains(body, "The debugger caught an exception") || strings.Contains(body, `class="traceback"`)) {
		return passiveHit{
			ruleID:   "stack-trace-debug",
			severity: "medium",
			title:    "Server stack trace or debug dump exposed",
			evidence: "Werkzeug interactive debugger page exposed",
		}, true
	}
	if strings.Contains(body, "Django Version:") &&
		strings.Contains(body, "Exception Type:") &&
		strings.Contains(body, "Exception Location:") {
		return passiveHit{
			ruleID:   "stack-trace-debug",
			severity: "medium",
			title:    "Server stack trace or debug dump exposed",
			evidence: "Django debug exception summary exposed",
		}, true
	}
	if strings.Contains(body, "Rails.root:") && strings.Contains(body, "Application Trace") {
		return passiveHit{
			ruleID:   "stack-trace-debug",
			severity: "medium",
			title:    "Server stack trace or debug dump exposed",
			evidence: "Rails debug stack trace exposed",
		}, true
	}

	for _, pat := range passiveDebugPatterns {
		if match := pat.re.FindString(body); match != "" {
			return passiveHit{
				ruleID:   "stack-trace-debug",
				severity: "medium",
				title:    "Server stack trace or debug dump exposed",
				evidence: fmt.Sprintf("%s: %s", pat.label, singleLine(match)),
			}, true
		}
	}
	return passiveHit{}, false
}

func checkInsecureSessionCookie(u *url.URL, respHeaders http.Header) (passiveHit, bool) {
	cookies := respHeaders.Values("Set-Cookie")
	if len(cookies) == 0 {
		return passiveHit{}, false
	}
	isHTTPS := u != nil && strings.EqualFold(u.Scheme, "https")
	now := time.Now()
	var issues []string
	for _, raw := range cookies {
		parts := strings.Split(raw, ";")
		if len(parts) == 0 {
			continue
		}
		name, val, ok := strings.Cut(parts[0], "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		val = strings.TrimSpace(val)
		if name == "" || val == "" || !isSessionCookieName(name) {
			continue
		}

		var hasHttpOnly, hasSecure, sameSiteNone, hasMaxAge, clearing, expired bool
		for _, attr := range parts[1:] {
			attr = strings.TrimSpace(attr)
			if attr == "" {
				continue
			}
			k, v, hasEq := strings.Cut(attr, "=")
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.TrimSpace(v)
			switch k {
			case "httponly":
				hasHttpOnly = true
			case "secure":
				hasSecure = true
			case "samesite":
				if hasEq && strings.EqualFold(v, "none") {
					sameSiteNone = true
				}
			case "max-age":
				if hasEq {
					if n, err := strconv.Atoi(v); err == nil {
						hasMaxAge = true
						if n <= 0 {
							clearing = true
						}
					}
				}
			case "expires":
				if hasEq {
					if ts, ok := parseCookieExpires(v); ok && ts.Before(now) {
						expired = true
					}
				}
			}
		}
		if clearing || (!hasMaxAge && expired) {
			continue
		}

		var missing []string
		if isHTTPS {
			if !hasHttpOnly {
				missing = append(missing, "HttpOnly")
			}
			if !hasSecure {
				missing = append(missing, "Secure")
			}
		}
		if sameSiteNone && !hasSecure {
			missing = append(missing, "SameSite=None without Secure")
		}
		if len(missing) > 0 {
			issues = append(issues, fmt.Sprintf("Set-Cookie %q (%s)", name, strings.Join(missing, ", ")))
		}
	}
	if len(issues) == 0 {
		return passiveHit{}, false
	}
	return passiveHit{
		ruleID:   "insecure-session-cookie",
		severity: "medium",
		title:    "Session cookie missing security attributes",
		evidence: strings.Join(issues, "; "),
	}, true
}

var cookieExpiresLayouts = []string{
	time.RFC1123,
	time.RFC1123Z,
	"Mon, 2 Jan 2006 15:04:05 MST",
	"Mon, 02-Jan-2006 15:04:05 MST",
	"Mon, 2-Jan-2006 15:04:05 MST",
	"Mon, 02-Jan-2006 15:04:05 -0700",
	time.RFC850,
	time.ANSIC,
}

func parseCookieExpires(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range cookieExpiresLayouts {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func checkSensitiveEnvOrGitExposure(u *url.URL, status int, body string) (passiveHit, bool) {
	if status != http.StatusOK || body == "" || looksLikeHTML(body) {
		return passiveHit{}, false
	}
	if strings.Contains(body, "[core]") &&
		(strings.Contains(body, "repositoryformatversion") || strings.Contains(body, `[remote "`) || strings.Contains(body, "filemode =")) {
		return passiveHit{
			ruleID:   "sensitive-env-or-git-exposure",
			severity: "high",
			title:    "Exposed .git/config or environment file",
			evidence: "HTTP 200 response exposes .git/config repository metadata ([core])",
		}, true
	}

	var envKeys []string
	for _, m := range reSensitiveEnvLine.FindAllStringSubmatch(body, 3) {
		envKeys = append(envKeys, m[1]+"=[REDACTED]")
	}
	if len(envKeys) == 0 && u != nil && reEnvPath.MatchString(u.Path) {
		for _, m := range reGenericEnvLine.FindAllStringSubmatch(body, 3) {
			envKeys = append(envKeys, m[1]+"=[REDACTED]")
		}
	}
	if len(envKeys) > 0 {
		return passiveHit{
			ruleID:   "sensitive-env-or-git-exposure",
			severity: "high",
			title:    "Exposed .git/config or environment file",
			evidence: "HTTP 200 response exposes environment configuration keys: " + strings.Join(envKeys, ", "),
		}, true
	}
	return passiveHit{}, false
}

func checkExposedSourceMap(u *url.URL, status int, contentType string, respHeaders http.Header) (passiveHit, bool) {
	if status != http.StatusOK {
		return passiveHit{}, false
	}
	sourceMapHeader := ""
	sourceMapVal := ""
	if v := strings.TrimSpace(respHeaders.Get("SourceMap")); v != "" {
		sourceMapHeader, sourceMapVal = "SourceMap", v
	} else if v := strings.TrimSpace(respHeaders.Get("X-SourceMap")); v != "" {
		sourceMapHeader, sourceMapVal = "X-SourceMap", v
	}
	if sourceMapVal != "" && isHTMLOrJSResponse(u, contentType) {
		return passiveHit{
			ruleID:   "exposed-source-map",
			severity: "low",
			title:    "SourceMap header exposed on HTML/JS response",
			evidence: fmt.Sprintf("HTTP 200 response advertises %s: %s", sourceMapHeader, sourceMapVal),
		}, true
	}
	return passiveHit{}, false
}

func checkJWTInURL(u *url.URL, rawURL string) (passiveHit, bool) {
	if u == nil || u.RawQuery == "" {
		return passiveHit{}, false
	}
	query := u.Query()
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		for _, val := range query[key] {
			if token := findValidJWT(val); token != "" {
				redacted := redactSecretValue(token)
				return passiveHit{
					ruleID:    "jwt-in-url",
					severity:  "medium",
					title:     "JWT or Bearer token leaked in URL query parameter",
					evidence:  fmt.Sprintf("JWT detected in query parameter %q: %s", key, redacted),
					sampleURL: redactURLSecrets(rawURL),
				}, true
			}
		}
	}
	if token := findValidJWT(u.RawQuery); token != "" {
		return passiveHit{
			ruleID:    "jwt-in-url",
			severity:  "medium",
			title:     "JWT or Bearer token leaked in URL query parameter",
			evidence:  fmt.Sprintf("JWT detected in URL query string: %s", redactSecretValue(token)),
			sampleURL: redactURLSecrets(rawURL),
		}, true
	}
	return passiveHit{}, false
}

func findValidJWT(s string) string {
	for _, candidate := range reJWT.FindAllString(s, -1) {
		if isValidJWT(candidate) {
			return candidate
		}
	}
	return ""
}

func isValidJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	for _, seg := range parts[:2] {
		decoded, err := base64.RawURLEncoding.DecodeString(seg)
		if err != nil {
			return false
		}
		trimmed := bytes.TrimSpace(decoded)
		if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' || !json.Valid(trimmed) {
			return false
		}
	}
	return true
}

func isSessionCookieName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	// Double-submit CSRF cookies are intentionally readable by client scripts.
	if strings.Contains(lower, "csrf") || strings.Contains(lower, "xsrf") {
		return false
	}
	for _, kw := range []string{"session", "token", "auth", "jwt", "jsessionid", "phpsessid", "connect.sid"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return reSessionSIDToken.MatchString(lower)
}

func isHTMLOrJSResponse(u *url.URL, contentType string) bool {
	mediaType := normalizeMediaType(contentType)
	switch mediaType {
	case "", "text/html", "application/xhtml+xml", "text/javascript", "application/javascript", "application/x-javascript":
		if mediaType != "" {
			return true
		}
	default:
		return false
	}
	if u == nil {
		return true
	}
	lowerPath := strings.ToLower(u.Path)
	for _, ext := range []string{".html", ".htm", ".js", ".mjs", ".cjs"} {
		if strings.HasSuffix(lowerPath, ext) {
			return true
		}
	}
	return !strings.Contains(filepath.Base(lowerPath), ".")
}

func looksLikeHTML(body string) bool {
	prefix := strings.ToLower(strings.TrimSpace(string(clipBytes([]byte(body), 256))))
	return strings.HasPrefix(prefix, "<!doctype html") || strings.HasPrefix(prefix, "<html")
}

func normalizeMediaType(contentType string) string {
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = strings.TrimSpace(mediaType[:i])
	}
	return mediaType
}

func parseStoredHeaders(head string) http.Header {
	headers := make(http.Header)
	if head == "" {
		return headers
	}
	first := true
	for line := range strings.SplitSeq(head, "\n") {
		line = strings.TrimRight(line, "\r")
		if first {
			first = false
			continue
		}
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		headers.Add(k, strings.TrimSpace(v))
	}
	return headers
}

func sameOrigin(originHeader string, target *url.URL) bool {
	if target == nil {
		return false
	}
	originHeader = strings.TrimSpace(originHeader)
	if originHeader == "" || strings.EqualFold(originHeader, "null") {
		return false
	}
	ou, err := url.Parse(originHeader)
	if err != nil || ou.Scheme == "" || ou.Host == "" {
		return false
	}
	originScheme := strings.ToLower(ou.Scheme)
	targetScheme := strings.ToLower(target.Scheme)
	if originScheme != targetScheme {
		return false
	}
	originHost := strings.TrimSuffix(strings.ToLower(ou.Hostname()), ".")
	targetHost := strings.TrimSuffix(strings.ToLower(target.Hostname()), ".")
	if originHost != targetHost {
		return false
	}
	return effectivePort(originScheme, ou.Port()) == effectivePort(targetScheme, target.Port())
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	if scheme == "http" {
		return "80"
	}
	return ""
}

func redactSecretValue(raw string) string {
	if len(raw) <= 8 {
		return "[REDACTED]"
	}
	return raw[:4] + "...[REDACTED]"
}

func redactAllSecrets(s string) string {
	if s == "" {
		return ""
	}
	out := s
	for _, pat := range passiveSecretPatterns {
		if pat.isPEM {
			continue
		}
		out = pat.re.ReplaceAllStringFunc(out, redactSecretValue)
	}
	out = reJWT.ReplaceAllStringFunc(out, func(tok string) string {
		if isValidJWT(tok) {
			return redactSecretValue(tok)
		}
		return tok
	})
	return out
}

func redactURLSecrets(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	out := redactAllSecrets(rawURL)
	// Also redact URL-encoded JWTs if present in raw query strings.
	if decoded, err := url.QueryUnescape(out); err == nil && decoded != out {
		if tok := findValidJWT(decoded); tok != "" {
			out = strings.ReplaceAll(out, url.QueryEscape(tok), redactSecretValue(tok))
		}
	}
	return out
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipPassiveEvidence(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= passiveMaxEvidenceLen {
		return s
	}
	return truncateUTF8([]byte(s), passiveMaxEvidenceLen-3) + "..."
}

func parseSeverityRank(sev string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "", "info":
		return 1, nil
	case "low":
		return 2, nil
	case "medium":
		return 3, nil
	case "high":
		return 4, nil
	default:
		return 0, fmt.Errorf("invalid min_severity %q: expected high, medium, low, or info", sev)
	}
}

func severityRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "high":
		return 4
	case "medium":
		return 3
	case "low":
		return 2
	default:
		return 1
	}
}
