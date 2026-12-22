// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const selectMeta = `SELECT id,ts,host,method,url_template,url,status,content_type,resp_len,path FROM exchanges`

// ExchangeMeta is one index row; bodies stay behind.
type ExchangeMeta struct {
	ID          string `json:"id"`
	TS          int64  `json:"ts"`
	Host        string `json:"host"`
	Method      string `json:"method"`
	URLTemplate string `json:"url_template"`
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	RespLen     int    `json:"resp_len"`
	Path        string `json:"path"`
}

func scanMeta(rows *sql.Rows) (ExchangeMeta, error) {
	var m ExchangeMeta
	err := rows.Scan(&m.ID, &m.TS, &m.Host, &m.Method, &m.URLTemplate, &m.URL, &m.Status, &m.ContentType, &m.RespLen, &m.Path)
	return m, err
}

// Search returns paged metadata for a host, newest first.
func (t *Traffic) Search(host string, page, size int) ([]ExchangeMeta, error) {
	t.Flush()
	if size <= 0 || size > 500 {
		size = 100
	}
	query := selectMeta
	var args []any
	if host != "" {
		query += ` WHERE host=?`
		args = append(args, host)
	}
	query += ` ORDER BY ts DESC LIMIT ? OFFSET ?`
	args = append(args, size, page*size)
	rows, err := t.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMeta(rows)
}

func collectMeta(rows *sql.Rows) ([]ExchangeMeta, error) {
	var out []ExchangeMeta
	for rows.Next() {
		m, err := scanMeta(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ftsFilter restricts rows to those whose indexed text matches term. ok is
// false when the term cannot be served — no index, or fewer than three runes.
func (t *Traffic) ftsFilter(term string) (cond string, arg any, ok bool) {
	term = strings.TrimSpace(term)
	if !t.fts || utf8.RuneCountInString(term) < minTrigram {
		return "", nil, false
	}
	return `rowid IN (SELECT rowid FROM ex_fts WHERE ex_fts MATCH ?)`, ftsQuote(term), true
}

// ftsQuote makes the term one FTS5 string literal, so punctuation and query
// operators match literally.
func ftsQuote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// PageQuery carries the optional list filters and ordering. Empty strings skip
// a filter; RespMin/RespMax of -1 skip the size bounds.
type PageQuery struct {
	Host    string // host substring
	Method  string // exact method, case-insensitive
	Query   string // broad box: metadata columns OR captured text
	Body    string // captured request/response text only
	Path    string // url_template substring
	Status  string // exact code or class bucket
	RespMin int64  // minimum resp_len, or -1
	RespMax int64  // maximum resp_len, or -1
	Sort    string // ts | status | resp_len
	Order   string // asc | desc
}

// sortColumns whitelists the ordering columns.
var sortColumns = map[string]string{"ts": "ts", "status": "status", "resp_len": "resp_len"}

// statusFilter turns "404" into an exact match and "4xx" into a range.
func statusFilter(token string) (cond string, args []any, ok bool) {
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "" {
		return "", nil, false
	}
	if len(token) == 3 && token[0] >= '1' && token[0] <= '5' && token[1] == 'x' && token[2] == 'x' {
		base := int(token[0]-'0') * 100
		return "status>=? AND status<?", []any{base, base + 100}, true
	}
	if n, err := strconv.Atoi(token); err == nil {
		return "status=?", []any{n}, true
	}
	return "", nil, false
}

// Page returns one filtered, ordered page plus the total match count.
func (t *Traffic) Page(f PageQuery, page, size int) (rows []ExchangeMeta, total int, err error) {
	t.Flush()
	if size <= 0 || size > 500 {
		size = 100
	}
	if page < 0 {
		page = 0
	}
	where := ""
	var args []any
	add := func(cond string, values ...any) {
		if where == "" {
			where = " WHERE "
		} else {
			where += " AND "
		}
		where += cond
		args = append(args, values...)
	}

	if host := strings.TrimSpace(f.Host); host != "" {
		add("host LIKE ?", "%"+host+"%")
	}
	if method := strings.TrimSpace(f.Method); method != "" {
		add("method=?", strings.ToUpper(method))
	}
	if path := strings.TrimSpace(f.Path); path != "" {
		add("url_template LIKE ?", "%"+path+"%")
	}
	if cond, condArgs, ok := statusFilter(f.Status); ok {
		add(cond, condArgs...)
	}
	if f.RespMin >= 0 {
		add("resp_len>=?", f.RespMin)
	}
	if f.RespMax >= 0 {
		add("resp_len<=?", f.RespMax)
	}
	if term := strings.TrimSpace(f.Query); term != "" {
		like := "%" + term + "%"
		const metadata = "host LIKE ? OR url LIKE ? OR url_template LIKE ? OR method LIKE ? OR content_type LIKE ? OR CAST(status AS TEXT) LIKE ?"
		if cond, arg, ok := t.ftsFilter(term); ok {
			add("(("+metadata+") OR "+cond+")", like, like, like, like, like, like, arg)
		} else {
			add("("+metadata+")", like, like, like, like, like, like)
		}
	}
	// The content box has no metadata fallback: a term too short for trigram is
	// skipped rather than guessed at.
	if body := strings.TrimSpace(f.Body); body != "" {
		if cond, arg, ok := t.ftsFilter(body); ok {
			add(cond, arg)
		}
	}

	if err = t.db.QueryRow(`SELECT COUNT(*) FROM exchanges`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	column := sortColumns[strings.ToLower(strings.TrimSpace(f.Sort))]
	if column == "" {
		column = "ts"
	}
	direction := "DESC"
	if strings.EqualFold(strings.TrimSpace(f.Order), "asc") {
		direction = "ASC"
	}
	// The id embeds capture time and sequence, so it makes ties total and keeps
	// pagination stable.
	query := selectMeta + where + ` ORDER BY ` + column + ` ` + direction + `, id DESC LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), size, page*size)
	result, err := t.db.Query(query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer result.Close()
	rows, err = collectMeta(result)
	return rows, total, err
}

// Get rebuilds both raw sides of an exchange, falling back to the legacy tree
// for rows recorded before bodies moved into SQLite.
func (t *Traffic) Get(id string) (req, resp string, err error) {
	t.Flush()
	var reqHead, respHead string
	var reqBody, respBody []byte
	var reqBlob, respBlob sql.NullString
	var reqLen, respLen int
	err = t.db.QueryRow(`SELECT b.req_head,b.req_body,b.req_blob,b.resp_head,b.resp_body,b.resp_blob,e.req_len,e.resp_len
FROM exchange_bodies b JOIN exchanges e ON e.id=b.id WHERE b.id=?`, id).
		Scan(&reqHead, &reqBody, &reqBlob, &respHead, &respBody, &respBlob, &reqLen, &respLen)
	if err == nil {
		return assembleRaw(reqHead, reqBody, reqBlob, reqLen), assembleRaw(respHead, respBody, respBlob, respLen), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}

	var legacy string
	if err = t.db.QueryRow(`SELECT path FROM exchanges WHERE id=?`, id).Scan(&legacy); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(legacy) == "" {
		return "", "", fmt.Errorf("exchange %s has no body record", id)
	}
	requestBytes, _ := os.ReadFile(filepath.Join(t.dir, legacy, "request.http"))
	responseBytes, _ := os.ReadFile(filepath.Join(t.dir, legacy, "response.http"))
	return string(requestBytes), string(responseBytes), nil
}

// assembleRaw joins a head and body; a spilled side shows its preview and the
// blob pointer so the reader can fetch the rest.
func assembleRaw(head string, body []byte, blob sql.NullString, total int) string {
	var b strings.Builder
	b.WriteString(head)
	b.WriteByte('\n')
	b.Write(body)
	if blob.Valid && blob.String != "" {
		fmt.Fprintf(&b, "\n…[truncated] @blob sha256:%s (len=%d)", blob.String, total)
	}
	return b.String()
}

// HostOf returns the recorded host for one exchange ID, used by task-scoped
// authorization checks without loading full request/response bodies.
func (t *Traffic) HostOf(id string) (string, error) {
	t.Flush()
	var host string
	if err := t.db.QueryRow(`SELECT host FROM exchanges WHERE id=?`, id).Scan(&host); err != nil {
		return "", err
	}
	return host, nil
}

// HostCount is one recorded host and its exchange count.
type HostCount struct {
	Host  string `json:"host"`
	Count int    `json:"count"`
}

// Hosts lists distinct hosts, most recent activity first.
func (t *Traffic) Hosts() ([]HostCount, error) {
	t.Flush()
	rows, err := t.db.Query(`SELECT host, COUNT(*) AS n, MAX(ts) AS last FROM exchanges GROUP BY host ORDER BY last DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostCount
	for rows.Next() {
		var h HostCount
		var last int64
		if err := rows.Scan(&h.Host, &h.Count, &last); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Count returns the number of recorded exchanges.
func (t *Traffic) Count() (int, error) {
	t.Flush()
	var n int
	err := t.db.QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&n)
	return n, err
}

// query is the agent-facing search: host is required, page size defaults to 3
// and caps at 10.
func (t *Traffic) query(host, contains, bodyContains string, page, limit int) ([]ExchangeMeta, error) {
	t.Flush()
	if limit <= 0 {
		limit = 3
	}
	if limit > 10 {
		limit = 10
	}
	if page < 0 {
		page = 0
	}
	q := selectMeta + ` WHERE 1=1`
	var args []any
	if host != "" {
		hostName, port, err := normalizeSearchHost(host)
		if err != nil {
			return nil, err
		}
		q += ` AND host=?`
		args = append(args, hostName)
		if port != "" {
			// Rows store URL.Hostname() without a port, so the URL authority is the
			// compatibility key for a port-scoped search.
			authority := net.JoinHostPort(hostName, port)
			q += ` AND (url LIKE ? OR url LIKE ? OR url LIKE ?)`
			args = append(args, "%://"+authority+"/%", "%://"+authority+"?%", "%://"+authority)
		}
	}
	if contains != "" {
		q += ` AND (url LIKE ? OR url_template LIKE ?)`
		args = append(args, "%"+contains+"%", "%"+contains+"%")
	}
	if body := strings.TrimSpace(bodyContains); body != "" {
		cond, arg, ok := t.ftsFilter(body)
		if !ok {
			if !t.fts {
				return nil, fmt.Errorf("the current instance has no full-text index; body search is unavailable")
			}
			return nil, fmt.Errorf("body search keyword needs at least %d characters (currently %d)", minTrigram, utf8.RuneCountInString(body))
		}
		q += ` AND ` + cond
		args = append(args, arg)
	}
	q += ` ORDER BY ts DESC LIMIT ? OFFSET ?`
	args = append(args, limit, page*limit)
	rows, err := t.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMeta(rows)
}

// normalizeSearchHost canonicalizes the forms agents hand in to the stored host
// key, returning a validated port when one was supplied.
func normalizeSearchHost(raw string) (host, port string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("host is a required parameter")
	}
	if strings.Contains(raw, "://") {
		parsed, parseErr := url.Parse(raw)
		if parseErr != nil || parsed.Host == "" {
			return "", "", fmt.Errorf("cannot parse host: %q", raw)
		}
		host, port = parsed.Hostname(), parsed.Port()
	} else if h, p, splitErr := net.SplitHostPort(raw); splitErr == nil {
		host, port = h, p
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
	} else {
		host = raw
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return "", "", fmt.Errorf("cannot parse host: %q", raw)
	}
	if port != "" {
		n, parseErr := strconv.Atoi(port)
		if parseErr != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("invalid port: %q", port)
		}
		port = strconv.Itoa(n)
	}
	return strings.ToLower(host), port, nil
}
