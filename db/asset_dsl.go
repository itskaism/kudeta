// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Expr is one leaf clause. An empty Field is a bare-text search.
type Expr struct {
	Field string
	Op    string
	Value string
}

type astKind uint8

const (
	astAnd astKind = iota
	astOr
	astLeaf
)

type astNode struct {
	kind     astKind
	children []*astNode
	expr     *Expr
}

func newAnd(children []*astNode) *astNode { return &astNode{kind: astAnd, children: children} }
func newOr(children []*astNode) *astNode  { return &astNode{kind: astOr, children: children} }
func newLeaf(expr Expr) *astNode          { return &astNode{kind: astLeaf, expr: &expr} }

var stringColumns = map[string]string{
	"domain":       "domain",
	"root_domain":  "root_domain",
	"ip":           "ip",
	"url":          "url",
	"page_title":   "page_title",
	"title":        "page_title",
	"icp":          "icp",
	"service_name": "service_name",
	"app_name":     "app_name",
	"bundle_id":    "bundle_id",
	"category":     "category",
	"app_icp":      "app_icp",
	"method":       "method",
	"service_type": "service_type",
	"record_type":  "record_type",
}

var arrayColumns = map[string]string{
	"technology":   "technologies",
	"technologies": "technologies",
	"tech":         "technologies",
}

var numericColumns = map[string]string{
	"port":        "port",
	"status_code": "status_code",
	"status":      "status_code",
}

var fullTextColumns = []string{
	"domain", "root_domain", "ip", "url", "page_title",
	"icp", "service_name", "app_name", "app_description",
}

func knownField(field string) bool {
	field = strings.ToLower(field)
	if _, ok := stringColumns[field]; ok {
		return true
	}
	if _, ok := arrayColumns[field]; ok {
		return true
	}
	if _, ok := numericColumns[field]; ok {
		return true
	}
	return field == "company_id" || field == "task_id"
}

// ── lexer ───────────────────────────────────────────────────────────────────

const (
	tokenField = "FIELD"
	tokenBare  = "BARE"
	tokenAnd   = "AND"
	tokenOr    = "OR"
	tokenOpen  = "LPAREN"
	tokenClose = "RPAREN"
	tokenEnd   = "EOF"
)

type token struct {
	kind string
	expr *Expr
}

func lex(input string) []token {
	tokens := make([]token, 0, 8)
	for i := 0; i < len(input); {
		for i < len(input) && unicode.IsSpace(rune(input[i])) {
			i++
		}
		if i >= len(input) {
			break
		}
		if input[i] == '(' {
			tokens = append(tokens, token{kind: tokenOpen})
			i++
			continue
		}
		if input[i] == ')' {
			tokens = append(tokens, token{kind: tokenClose})
			i++
			continue
		}
		if expr, end, ok := fieldExprAt(input, i); ok {
			tokens = append(tokens, token{kind: tokenField, expr: &expr})
			i = end
			continue
		}
		word, end := readWord(input, i)
		if word == "" {
			i++
			continue
		}
		switch strings.ToUpper(word) {
		case "AND":
			tokens = append(tokens, token{kind: tokenAnd})
		case "OR":
			tokens = append(tokens, token{kind: tokenOr})
		default:
			expr := Expr{Op: "=", Value: word}
			tokens = append(tokens, token{kind: tokenBare, expr: &expr})
		}
		i = end
	}
	return append(tokens, token{kind: tokenEnd})
}

// ── parser ──────────────────────────────────────────────────────────────────
//
//	or   = and (OR and)*
//	and  = atom (AND atom)*
//	atom = FIELD | BARE | '(' or ')'

type dslParser struct {
	tokens []token
	pos    int
}

func (p *dslParser) peek() token {
	if p.pos >= len(p.tokens) {
		return token{kind: tokenEnd}
	}
	return p.tokens[p.pos]
}

func (p *dslParser) take() token {
	current := p.peek()
	p.pos++
	return current
}

func (p *dslParser) parseOr() (*astNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	children := []*astNode{left}
	for p.peek().kind == tokenOr {
		p.take()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		children = append(children, right)
	}
	if len(children) == 1 {
		return children[0], nil
	}
	return newOr(children), nil
}

func (p *dslParser) parseAnd() (*astNode, error) {
	left, err := p.parseAtom()
	if err != nil {
		return nil, err
	}
	children := []*astNode{left}
	for p.peek().kind == tokenAnd {
		p.take()
		right, err := p.parseAtom()
		if err != nil {
			return nil, err
		}
		children = append(children, right)
	}
	if len(children) == 1 {
		return children[0], nil
	}
	return newAnd(children), nil
}

func (p *dslParser) parseAtom() (*astNode, error) {
	current := p.peek()
	switch current.kind {
	case tokenField, tokenBare:
		p.take()
		return newLeaf(*current.expr), nil
	case tokenOpen:
		p.take()
		node, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokenClose {
			return nil, fmt.Errorf("DSL syntax error: missing closing parenthesis ')'")
		}
		p.take()
		return node, nil
	case tokenEnd:
		return nil, fmt.Errorf("DSL syntax error: incomplete expression")
	default:
		return nil, fmt.Errorf("DSL syntax error: unexpected token '%s'", current.kind)
	}
}

// ParseDSL parses a query into an expression tree. Syntax:
//
//	field=value    fuzzy match       field==value   exact match
//	field!=value   fuzzy exclusion   port>8080      numeric comparison
//	bare word      full-text search
//
// AND binds tighter than OR; AND/OR are case-insensitive and parentheses group.
func ParseDSL(query string) (*astNode, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	p := &dslParser{tokens: lex(query)}
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokenEnd {
		return nil, fmt.Errorf("DSL syntax error: unexpected content '%s'", p.peek().kind)
	}
	return node, nil
}

// ── compiler ────────────────────────────────────────────────────────────────

type whereBuilder struct {
	args []any
	base int
}

func (b *whereBuilder) placeholder(value any) string {
	b.args = append(b.args, value)
	return fmt.Sprintf("$%d", b.base+len(b.args))
}

func (b *whereBuilder) compile(node *astNode) (string, error) {
	switch node.kind {
	case astAnd, astOr:
		parts := make([]string, 0, len(node.children))
		for _, child := range node.children {
			clause, err := b.compile(child)
			if err != nil {
				return "", err
			}
			parts = append(parts, "("+clause+")")
		}
		if node.kind == astAnd {
			return strings.Join(parts, " AND "), nil
		}
		return strings.Join(parts, " OR "), nil
	case astLeaf:
		return b.compileLeaf(*node.expr)
	}
	return "", fmt.Errorf("unknown node kind: %d", node.kind)
}

// escapeLike escapes SQL LIKE metacharacters (\, %, _) so user keywords match
// literally when paired with ESCAPE '\'.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func (b *whereBuilder) compileLeaf(expr Expr) (string, error) {
	field := strings.ToLower(expr.Field)
	if field == "" {
		pattern := b.placeholder("%" + escapeLike(expr.Value) + "%")
		parts := make([]string, 0, len(fullTextColumns)+2)
		for _, column := range fullTextColumns {
			parts = append(parts, column+` ILIKE `+pattern+` ESCAPE '\'`)
		}
		parts = append(parts,
			`EXISTS (SELECT 1 FROM unnest(technologies) t(v) WHERE v ILIKE `+pattern+` ESCAPE '\')`,
			`EXISTS (SELECT 1 FROM unnest(bound_domains) t(v) WHERE v ILIKE `+pattern+` ESCAPE '\')`,
		)
		return "(" + strings.Join(parts, " OR ") + ")", nil
	}
	if field == "task_id" {
		id, err := strconv.ParseInt(expr.Value, 10, 64)
		if err != nil {
			return "", fmt.Errorf("task_id requires an integer value: %s", expr.Value)
		}
		return b.placeholder(id) + " = ANY(task_ids)", nil
	}
	if field == "company_id" {
		id, err := strconv.ParseInt(expr.Value, 10, 64)
		if err != nil {
			return "", fmt.Errorf("company_id requires an integer value: %s", expr.Value)
		}
		return "company_id = " + b.placeholder(id), nil
	}
	if column, ok := numericColumns[field]; ok {
		number, err := strconv.Atoi(expr.Value)
		if err != nil {
			return "", fmt.Errorf("field %s requires an integer value: %s", field, expr.Value)
		}
		op := expr.Op
		if op == "==" {
			op = "="
		}
		switch op {
		case "=", "!=", ">", ">=", "<", "<=":
		default:
			return "", fmt.Errorf("field %s does not support operator %s", field, expr.Op)
		}
		return fmt.Sprintf("%s %s %s", column, op, b.placeholder(number)), nil
	}
	if column, ok := arrayColumns[field]; ok {
		switch expr.Op {
		case "==":
			return b.placeholder(expr.Value) + " = ANY(" + column + ")", nil
		case "!=":
			pattern := b.placeholder("%" + escapeLike(expr.Value) + "%")
			return `NOT EXISTS (SELECT 1 FROM unnest(` + column + `) t(v) WHERE v ILIKE ` + pattern + ` ESCAPE '\')`, nil
		case "=":
			pattern := b.placeholder("%" + escapeLike(expr.Value) + "%")
			return `EXISTS (SELECT 1 FROM unnest(` + column + `) t(v) WHERE v ILIKE ` + pattern + ` ESCAPE '\')`, nil
		default:
			return "", fmt.Errorf("array field %s does not support operator %s", field, expr.Op)
		}
	}
	if column, ok := stringColumns[field]; ok {
		switch expr.Op {
		case "=":
			return column + ` ILIKE ` + b.placeholder("%"+escapeLike(expr.Value)+"%") + ` ESCAPE '\'`, nil
		case "==":
			return column + " = " + b.placeholder(expr.Value), nil
		case "!=":
			return column + ` NOT ILIKE ` + b.placeholder("%"+escapeLike(expr.Value)+"%") + ` ESCAPE '\'`, nil
		default:
			return "", fmt.Errorf("string field %s does not support operator %s", field, expr.Op)
		}
	}
	return "", fmt.Errorf("unknown field: %s", field)
}

func buildDSLWhere(node *astNode) (string, []any, error) {
	return buildDSLWhereBase(node, 0)
}

// buildDSLWhereBase compiles with placeholders starting after $base.
func buildDSLWhereBase(node *astNode, base int) (string, []any, error) {
	if node == nil {
		return "1=1", nil, nil
	}
	builder := &whereBuilder{base: base}
	clause, err := builder.compile(node)
	if err != nil {
		return "", nil, err
	}
	return clause, builder.args, nil
}

// ── lexer helpers ───────────────────────────────────────────────────────────

func fieldExprAt(input string, pos int) (Expr, int, bool) {
	i := pos
	if i >= len(input) || !isIdentifierStart(input[i]) {
		return Expr{}, pos, false
	}
	for i < len(input) && isIdentifierRune(input[i]) {
		i++
	}
	field := strings.ToLower(input[pos:i])
	if !knownField(field) || i >= len(input) {
		return Expr{}, pos, false
	}
	var op string
	switch {
	case i+1 < len(input) && strings.IndexByte("=!><", input[i]) >= 0 && input[i+1] == '=':
		op = input[i : i+2]
		i += 2
	case input[i] == '>' || input[i] == '<' || input[i] == '=':
		op = input[i : i+1]
		i++
	default:
		return Expr{}, pos, false
	}
	value, end := readWord(input, i)
	if end == i {
		return Expr{}, pos, false
	}
	return Expr{Field: field, Op: op, Value: value}, end, true
}

// readWord reads a quoted or whitespace/parenthesis-delimited word.
func readWord(input string, pos int) (string, int) {
	if pos >= len(input) {
		return "", pos
	}
	if input[pos] == '"' {
		i := pos + 1
		for i < len(input) && input[i] != '"' {
			i++
		}
		value := input[pos+1 : i]
		if i < len(input) {
			i++
		}
		return value, i
	}
	i := pos
	for i < len(input) && !unicode.IsSpace(rune(input[i])) && input[i] != '(' && input[i] != ')' {
		i++
	}
	return input[pos:i], i
}

func isIdentifierStart(r byte) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isIdentifierRune(r byte) bool { return isIdentifierStart(r) || (r >= '0' && r <= '9') }

// ── store queries ───────────────────────────────────────────────────────────

// ValidateDSL parses and compiles without touching the database.
func ValidateDSL(query string) error {
	node, err := ParseDSL(query)
	if err != nil {
		return err
	}
	_, _, err = buildDSLWhere(node)
	return err
}

// CountDSL counts assets matching a DSL query with optional type and task scope.
func (s *AssetStore) CountDSL(query, typ string, taskID int64) (int, error) {
	node, err := ParseDSL(query)
	if err != nil {
		return 0, err
	}
	where, args, err := buildDSLWhere(node)
	if err != nil {
		return 0, err
	}
	if typ != "" {
		args = append(args, typ)
		where += fmt.Sprintf(" AND type = $%d", len(args))
	}
	if taskID > 0 {
		args = append(args, taskID)
		where += fmt.Sprintf(" AND $%d = ANY(task_ids)", len(args))
	}
	var count int
	err = s.db.QueryRow("SELECT count(*) FROM assets WHERE "+where, args...).Scan(&count)
	return count, err
}

// QueryDSL pages assets matching a DSL query with optional type and task scope.
func (s *AssetStore) QueryDSL(query, typ string, taskID int64, limit, offset int) ([]*Asset, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	node, err := ParseDSL(query)
	if err != nil {
		return nil, err
	}
	where, args, err := buildDSLWhere(node)
	if err != nil {
		return nil, err
	}
	if typ != "" {
		args = append(args, typ)
		where += fmt.Sprintf(" AND type = $%d", len(args))
	}
	if taskID > 0 {
		args = append(args, taskID)
		where += fmt.Sprintf(" AND $%d = ANY(task_ids)", len(args))
	}
	args = append(args, limit, offset)
	sql := assetSelectCols + " WHERE " + where +
		fmt.Sprintf(" ORDER BY last_seen DESC, id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets, err := scanAssets(rows)
	if err != nil {
		return nil, err
	}
	if taskID > 0 {
		if err := s.hydrateTaskAssetSources(taskID, assets); err != nil {
			return nil, err
		}
	}
	return assets, nil
}

// QueryDSLInScope restricts a DSL query to assets inside a task's declared
// scope; non-task callers fall back to the global query.
func (s *AssetStore) QueryDSLInScope(query, typ string, taskID int64, limit, offset int) ([]*Asset, error) {
	if taskID <= 0 {
		return s.QueryDSL(query, typ, 0, limit, offset)
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	node, err := ParseDSL(query)
	if err != nil {
		return nil, err
	}
	// $1 belongs to scopeTargetCTE; DSL placeholders start at $2.
	where, dslArgs, err := buildDSLWhereBase(node, 1)
	if err != nil {
		return nil, err
	}
	args := append([]any{taskID}, dslArgs...)
	if typ != "" {
		args = append(args, typ)
		where += fmt.Sprintf(" AND type = $%d", len(args))
	}
	where += " AND id IN (SELECT id FROM target)"
	args = append(args, limit, offset)
	sql := "WITH " + scopeTargetCTE + " " + assetSelectCols + " WHERE " + where +
		fmt.Sprintf(" ORDER BY last_seen DESC, id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := s.db.Query(sql, args...)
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

// GetByIDsInScope returns only the requested ids that lie inside a task's
// declared scope; non-task callers fall back to GetByIDs.
func (s *AssetStore) GetByIDsInScope(taskID int64, ids []int64) ([]*Asset, error) {
	if taskID <= 0 {
		return s.GetByIDs(ids)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, taskID)
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+2)
		args = append(args, id)
	}
	sql := "WITH " + scopeTargetCTE + " " + assetSelectCols +
		" WHERE id IN (" + strings.Join(placeholders, ",") + ")" +
		" AND id IN (SELECT id FROM target) ORDER BY last_seen DESC, id DESC"
	rows, err := s.db.Query(sql, args...)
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
