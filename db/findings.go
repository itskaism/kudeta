// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DBFinding is a finding row. It outlives its task unless the caller asks for
// task-scoped cleanup.
type DBFinding struct {
	TrafficCount          int
	EvidenceVersion       int64
	ReportEvidenceVersion int64
	TrafficBindings       []FindingTrafficBinding // export only
	VerificationState     string
	VerificationReceipt   json.RawMessage
	VerificationRetestID  *int64
	VerifiedAt            *time.Time

	ID              int64
	TaskID          *int64
	NodeID          *int64
	VulnClass       string
	Name            string // readable title; display falls back to VulnClass
	Severity        string
	CVSSVector      string
	CVSSScore       *float64
	CWEID           string
	Summary         string
	Evidence        string
	Worker          string
	AssetIDs        []int64
	Status          string
	Report          string // Markdown; detail reads only
	CreatedAt       time.Time
	TaskDescription string // LEFT JOIN on tasks
}

// Triage states stored in findings.status.
const (
	FindingPending       = "pending"
	FindingInProgress    = "in_progress"
	FindingConfirmed     = "confirmed"
	FindingResolved      = "resolved"
	FindingFixed         = "fixed"
	FindingFalsePositive = "false_positive"
	FindingIgnored       = "ignored"
	FindingDuplicate     = "duplicate"
	FindingRiskAccepted  = "risk_accepted"
)

// ValidFindingStatus reports whether s is a triage state.
func ValidFindingStatus(s string) bool {
	switch s {
	case FindingPending, FindingInProgress, FindingConfirmed, FindingResolved, FindingFixed,
		FindingFalsePositive, FindingIgnored, FindingDuplicate, FindingRiskAccepted:
		return true
	}
	return false
}

// Severity levels stored in findings.severity.
const (
	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityMedium   = "medium"
	SeverityLow      = "low"
)

// ValidSeverity reports whether s is a severity level.
func ValidSeverity(s string) bool {
	switch s {
	case SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow:
		return true
	}
	return false
}

// AddFinding inserts a standalone finding. Non-positive task/node ids become
// NULL; nil asset ids become an empty JSON array. It returns the new id.
func (d *DB) AddFinding(taskID, nodeID int64, vulnclass, name, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	assets := assetIDs
	if assets == nil {
		assets = []int64{}
	}
	raw, _ := json.Marshal(assets)
	var task, node *int64
	if taskID > 0 {
		task = &taskID
	}
	if nodeID > 0 {
		node = &nodeID
	}
	var id int64
	err := d.QueryRow(`INSERT INTO findings
(task_id,node_id,vulnclass,name,severity,summary,evidence,worker,asset_ids,verification_state)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'candidate') RETURNING id`,
		task, node, vulnclass, name, severity, summary, evidence, worker, string(raw)).Scan(&id)
	return id, err
}

// findingSelectCols is the shared projection of every finding list read.
const findingSelectCols = `f.id, f.task_id, f.node_id, f.vulnclass, COALESCE(f.name, ''),
f.severity, COALESCE(f.cvss_vector, ''), f.cvss_score, COALESCE(f.cwe_id, ''),
f.summary, f.evidence, f.worker, f.asset_ids, COALESCE(f.status, 'pending'),
f.created_at, COALESCE(t.description, '') AS task_description, f.evidence_version,
f.report_evidence_version,
(SELECT count(*) FROM finding_traffic_bindings b WHERE b.finding_id=f.id),
COALESCE(f.verification_state,'legacy'), f.verification_receipt, f.verification_retest_id, f.verified_at`

// scanFindings materializes rows selected with findingSelectCols.
func scanFindings(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]*DBFinding, error) {
	var out []*DBFinding
	for rows.Next() {
		f := &DBFinding{}
		var assets string
		var receipt []byte
		if err := rows.Scan(&f.ID, &f.TaskID, &f.NodeID, &f.VulnClass, &f.Name, &f.Severity,
			&f.CVSSVector, &f.CVSSScore, &f.CWEID,
			&f.Summary, &f.Evidence, &f.Worker, &assets, &f.Status, &f.CreatedAt,
			&f.TaskDescription, &f.EvidenceVersion, &f.ReportEvidenceVersion, &f.TrafficCount,
			&f.VerificationState, &receipt, &f.VerificationRetestID, &f.VerifiedAt); err != nil {
			return nil, err
		}
		f.VerificationReceipt = receipt
		_ = json.Unmarshal([]byte(assets), &f.AssetIDs)
		out = append(out, f)
	}
	return out, rows.Err()
}

// ListFindings returns the newest findings, limit defaulting to 500.
func (d *DB) ListFindings(limit int) ([]*DBFinding, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.Query(`SELECT `+findingSelectCols+`
FROM findings f LEFT JOIN tasks t ON f.task_id=t.id
ORDER BY f.created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFindings(rows)
}

// FindingFilter narrows a findings query. Empty fields filter nothing; Sort
// "severity" ranks severity before time, anything else is newest first.
type FindingFilter struct {
	Severity  string
	Status    string
	VulnClass string
	TaskID    string // numeric task id, or FindingUnassignedTask
	Query     string // substring over name/class/summary/evidence/report
	Sort      string
	// AssetScope is an asset-tree node key; the filter covers its subtree.
	AssetScope string

	assetIDs  []int64
	assetNone bool
	assetMiss bool
}

// FindingUnassignedTask selects findings without a live task: created without
// one, or retained after deletion.
const FindingUnassignedTask = "__unassigned__"

// where builds the shared WHERE clause and positional args.
func (f FindingFilter) where() (string, []any) {
	var conds []string
	var args []any
	equal := func(col, val string) {
		if val == "" {
			return
		}
		args = append(args, val)
		conds = append(conds, fmt.Sprintf("f.%s = $%d", col, len(args)))
	}
	equal("severity", f.Severity)
	equal("status", f.Status)
	equal("vulnclass", f.VulnClass)
	if f.TaskID == FindingUnassignedTask {
		conds = append(conds, "(f.task_id IS NULL OR t.id IS NULL)")
	} else if id, err := strconv.ParseInt(f.TaskID, 10, 64); err == nil && id > 0 {
		args = append(args, id)
		conds = append(conds, fmt.Sprintf("f.task_id = $%d", len(args)))
	}
	switch {
	case f.assetMiss:
		conds = append(conds, "FALSE")
	case f.assetNone:
		conds = append(conds, `(
jsonb_array_length(COALESCE(f.asset_ids,'[]'::jsonb)) = 0
OR NOT EXISTS (
	SELECT 1 FROM jsonb_array_elements_text(f.asset_ids) e(v)
	JOIN assets a ON a.id = e.v::bigint
))`)
	case len(f.assetIDs) > 0:
		args = append(args, assetIDContainments(f.assetIDs))
		conds = append(conds, fmt.Sprintf("f.asset_ids @> ANY($%d::jsonb[])", len(args)))
	}
	if query := strings.TrimSpace(f.Query); query != "" {
		pattern := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(query)
		args = append(args, "%"+pattern+"%")
		p := fmt.Sprintf("$%d", len(args))
		conds = append(conds, fmt.Sprintf(`(
COALESCE(f.name,'') ILIKE %s ESCAPE '\' OR
f.vulnclass ILIKE %s ESCAPE '\' OR
f.summary ILIKE %s ESCAPE '\' OR
f.evidence ILIKE %s ESCAPE '\' OR
COALESCE(f.report,'') ILIKE %s ESCAPE '\'
)`, p, p, p, p, p))
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ListFindingsPage returns one matching page plus the exact total. page is
// 1-based; pageSize defaults to 20.
func (d *DB) ListFindingsPage(f FindingFilter, page, pageSize int) ([]*DBFinding, int, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	f, err := d.applyAssetScope(f)
	if err != nil {
		return nil, 0, err
	}
	where, args := f.where()
	var total int
	if err := d.QueryRow(`SELECT COUNT(*) FROM findings f LEFT JOIN tasks t ON f.task_id=t.id`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 || page > (total-1)/pageSize+1 {
		return []*DBFinding{}, total, nil
	}
	order := "f.created_at DESC, f.id DESC"
	if f.Sort == "severity" {
		order = `CASE f.severity WHEN 'critical' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END DESC, f.created_at DESC, f.id DESC`
	}
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := d.Query(fmt.Sprintf(`SELECT %s
FROM findings f LEFT JOIN tasks t ON f.task_id=t.id%s
ORDER BY %s LIMIT $%d OFFSET $%d`, findingSelectCols, where, order, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, err := scanFindings(rows)
	return out, total, err
}

// FindingGroup is one task bucket; TaskID is nil for the unassigned/deleted
// bucket that findings without a live task share.
type FindingGroup struct {
	TaskID          *int64    `json:"task_id"`
	TaskName        string    `json:"task_name"`
	TaskDescription string    `json:"task_description"`
	TaskStatus      string    `json:"task_status"`
	Count           int       `json:"count"`
	Critical        int       `json:"critical"`
	High            int       `json:"high"`
	Medium          int       `json:"medium"`
	Low             int       `json:"low"`
	LastFoundAt     time.Time `json:"last_found_at"`
}

// ListFindingGroups pages task groups under the same filter as
// ListFindingsPage, returning group and finding totals independently.
func (d *DB) ListFindingGroups(f FindingFilter, page, pageSize int) ([]FindingGroup, int, int, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	f, err := d.applyAssetScope(f)
	if err != nil {
		return nil, 0, 0, err
	}
	where, args := f.where()
	grouped := ` FROM findings f LEFT JOIN tasks t ON f.task_id=t.id` + where +
		` GROUP BY t.id, t.name, t.description, t.status, t.paused, t.queued`
	var groups, findings int
	if err := d.QueryRow(`SELECT COUNT(*), COALESCE(SUM(n),0) FROM (SELECT COUNT(*) n`+grouped+`) x`, args...).Scan(&groups, &findings); err != nil {
		return nil, 0, 0, err
	}
	if groups == 0 || page > (groups-1)/pageSize+1 {
		return []FindingGroup{}, groups, findings, nil
	}
	order := "MAX(f.created_at) DESC, t.id DESC NULLS LAST"
	if f.Sort == "severity" {
		order = `MAX(CASE f.severity WHEN 'critical' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END) DESC, MAX(f.created_at) DESC, t.id DESC NULLS LAST`
	}
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := d.Query(fmt.Sprintf(`SELECT t.id, COALESCE(t.name,''), COALESCE(t.description,''), COALESCE(
CASE
	WHEN t.status IN ('done','failed','timeout') THEN t.status
	WHEN t.queued THEN 'queued'
	WHEN t.paused THEN 'paused'
	ELSE t.status
END, ''), COUNT(*),
COUNT(*) FILTER (WHERE f.severity='critical'),
COUNT(*) FILTER (WHERE f.severity='high'),
COUNT(*) FILTER (WHERE f.severity='medium'),
COUNT(*) FILTER (WHERE f.severity='low'),
MAX(f.created_at)%s ORDER BY %s LIMIT $%d OFFSET $%d`,
		grouped, order, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	out := []FindingGroup{}
	for rows.Next() {
		var g FindingGroup
		var taskID sql.NullInt64
		if err := rows.Scan(&taskID, &g.TaskName, &g.TaskDescription, &g.TaskStatus, &g.Count,
			&g.Critical, &g.High, &g.Medium, &g.Low, &g.LastFoundAt); err != nil {
			return nil, 0, 0, err
		}
		if taskID.Valid {
			id := taskID.Int64
			g.TaskID = &id
		}
		out = append(out, g)
	}
	return out, groups, findings, rows.Err()
}

// ErrFindingOriginUnavailable means the live task and finding node a follow-up
// intent derives from are gone.
var ErrFindingOriginUnavailable = errors.New("finding origin is no longer available")

// AddFindingFollowUpIntent atomically creates a human intent from a live
// finding node, copies its anchors, records the derived_from edge and writes
// the audit activity. It returns the committed intent id and activity.
func (s *ExplorationStore) AddFindingFollowUpIntent(findingID, findingNodeID int64, description string, audit Activity) (int64, Activity, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, Activity{}, err
	}
	defer tx.Rollback()

	var nodeID int64
	err = tx.QueryRow(`SELECT n.id FROM findings f
JOIN tasks t ON t.id=f.task_id
JOIN exploration_nodes n ON n.id=f.node_id AND n.exploration_id=t.exploration_id
WHERE f.id=$1 AND f.node_id=$2 AND t.exploration_id=$3 AND n.kind='finding'
FOR SHARE OF f, t, n`, findingID, findingNodeID, s.expID).Scan(&nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, Activity{}, ErrFindingOriginUnavailable
	}
	if err != nil {
		return 0, Activity{}, err
	}

	anchors := []int64{}
	rows, err := tx.Query(`SELECT asset_id FROM exploration_anchors WHERE node_id=$1 ORDER BY asset_id`, nodeID)
	if err != nil {
		return 0, Activity{}, err
	}
	for rows.Next() {
		var assetID int64
		if err := rows.Scan(&assetID); err != nil {
			rows.Close()
			return 0, Activity{}, err
		}
		anchors = append(anchors, assetID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, Activity{}, err
	}
	if err := rows.Close(); err != nil {
		return 0, Activity{}, err
	}

	payload := map[string]any{
		"summary":                description,
		"source_finding_id":      findingID,
		"source_finding_node_id": nodeID,
	}
	if len(anchors) > 0 {
		payload["asset_ids"] = anchors
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, Activity{}, err
	}
	var intentID int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes
(exploration_id,kind,payload,priority,state,origin)
VALUES($1,'intent',$2,10,'open','human') RETURNING id`, s.expID, raw).Scan(&intentID); err != nil {
		return 0, Activity{}, err
	}
	if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id,asset_id)
SELECT $1, asset_id FROM exploration_anchors WHERE node_id=$2 ON CONFLICT DO NOTHING`, intentID, nodeID); err != nil {
		return 0, Activity{}, err
	}
	if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id)
VALUES($1,$2,$3,$4)`, s.expID, nodeID, RelDerivedFrom, intentID); err != nil {
		return 0, Activity{}, err
	}

	audit.NodeID = &intentID
	if summary := strings.TrimSpace(audit.Summary); summary != "" {
		audit.Summary = fmt.Sprintf("%s #%d", summary, intentID)
	} else {
		audit.Summary = ""
	}
	metadata := audit.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	if err := tx.QueryRow(`
INSERT INTO activity(exploration_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7,NULLIF($8,''),NULLIF($9,''),$10,$11,$12,$13,$14)
RETURNING id, created_at`, s.expID, audit.NodeID, utf8Clean(audit.Worker), utf8Clean(audit.Kind),
		utf8Clean(audit.Tool), utf8Clean(audit.ToolUseID), audit.IsError, utf8Clean(audit.Summary),
		utf8Clean(audit.Detail), metadata, audit.InputTokens, audit.OutputTokens,
		audit.CacheReadTokens, audit.CacheWriteTokens).Scan(&audit.ID, &audit.CreatedAt); err != nil {
		return 0, Activity{}, err
	}
	audit.Metadata = metadata
	if err := tx.Commit(); err != nil {
		return 0, Activity{}, err
	}
	return intentID, audit, nil
}

// ListFindingsForExport returns unpaginated export rows including the report.
// Non-empty ids export exactly those rows; otherwise the filter applies. Rows
// are ordered severity rank descending, then newest.
func (d *DB) ListFindingsForExport(f FindingFilter, ids []int64) ([]*DBFinding, error) {
	const order = `ORDER BY CASE f.severity WHEN 'critical' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END DESC, f.created_at DESC`
	cols := findingSelectCols + `, COALESCE(f.report,'')`
	var query string
	var args []any
	if len(ids) > 0 {
		query = `SELECT ` + cols + ` FROM findings f LEFT JOIN tasks t ON f.task_id=t.id
WHERE f.id = ANY($1::bigint[]) ` + order
		args = []any{ids}
	} else {
		scoped, err := d.applyAssetScope(f)
		if err != nil {
			return nil, err
		}
		where, whereArgs := scoped.where()
		query = `SELECT ` + cols + ` FROM findings f LEFT JOIN tasks t ON f.task_id=t.id` + where + ` ` + order
		args = whereArgs
	}
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DBFinding
	for rows.Next() {
		f := &DBFinding{}
		var assets string
		var receipt []byte
		if err := rows.Scan(&f.ID, &f.TaskID, &f.NodeID, &f.VulnClass, &f.Name, &f.Severity,
			&f.CVSSVector, &f.CVSSScore, &f.CWEID,
			&f.Summary, &f.Evidence, &f.Worker, &assets, &f.Status, &f.CreatedAt,
			&f.TaskDescription, &f.EvidenceVersion, &f.ReportEvidenceVersion, &f.TrafficCount,
			&f.VerificationState, &receipt, &f.VerificationRetestID, &f.VerifiedAt, &f.Report); err != nil {
			return nil, err
		}
		f.VerificationReceipt = receipt
		_ = json.Unmarshal([]byte(assets), &f.AssetIDs)
		out = append(out, f)
	}
	return out, rows.Err()
}

// FindingStats is the whole-table aggregate behind the stat cards and
// vuln-class filter.
type FindingStats struct {
	Total           int                 `json:"total"`
	Pending         int                 `json:"pending"`
	MachineVerified int                 `json:"machine_verified"`
	Critical        int                 `json:"critical"`
	High            int                 `json:"high"`
	Medium          int                 `json:"medium"`
	Low             int                 `json:"low"`
	VulnClasses     []string            `json:"vulnclasses"`
	Tasks           []FindingTaskOption `json:"tasks"`
}

// FindingTaskOption is one task-filter entry; name/description are empty once
// the task is deleted.
type FindingTaskOption struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Count       int    `json:"count"`
}

// FindingStats aggregates live rows, distinct classes, the task dropdown and
// every archived task's stats.
func (d *DB) FindingStats() (*FindingStats, error) {
	st := &FindingStats{VulnClasses: []string{}, Tasks: []FindingTaskOption{}}
	if err := d.QueryRow(`SELECT COUNT(*),
COUNT(*) FILTER (WHERE status='pending'),
COUNT(*) FILTER (WHERE verification_state IN ('reproduced','fixed')),
COUNT(*) FILTER (WHERE severity='critical'),
COUNT(*) FILTER (WHERE severity='high'),
COUNT(*) FILTER (WHERE severity='medium'),
COUNT(*) FILTER (WHERE severity='low')
FROM findings`).Scan(&st.Total, &st.Pending, &st.MachineVerified, &st.Critical, &st.High, &st.Medium, &st.Low); err != nil {
		return nil, err
	}
	rows, err := d.Query(`SELECT DISTINCT vulnclass FROM findings WHERE vulnclass<>'' ORDER BY vulnclass`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var class string
		if err := rows.Scan(&class); err != nil {
			rows.Close()
			return nil, err
		}
		st.VulnClasses = append(st.VulnClasses, class)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	tasks, err := d.Query(`SELECT f.task_id, COALESCE(t.name,''), COALESCE(t.description,''), COUNT(*)
FROM findings f LEFT JOIN tasks t ON f.task_id=t.id
WHERE f.task_id IS NOT NULL
GROUP BY f.task_id, t.name, t.description ORDER BY MAX(f.created_at) DESC`)
	if err != nil {
		return nil, err
	}
	for tasks.Next() {
		var opt FindingTaskOption
		if err := tasks.Scan(&opt.ID, &opt.Name, &opt.Description, &opt.Count); err != nil {
			tasks.Close()
			return nil, err
		}
		st.Tasks = append(st.Tasks, opt)
	}
	if err := tasks.Err(); err != nil {
		tasks.Close()
		return nil, err
	}
	tasks.Close()

	archived, err := d.archivedTaskAggregates()
	if err != nil {
		return nil, err
	}
	classes := make(map[string]bool, len(st.VulnClasses))
	for _, class := range st.VulnClasses {
		classes[class] = true
	}
	for _, aggregate := range archived {
		cold := aggregate.FindingStats
		st.Total += cold.Total
		st.Pending += cold.Pending
		st.MachineVerified += cold.MachineVerified
		st.Critical += cold.Critical
		st.High += cold.High
		st.Medium += cold.Medium
		st.Low += cold.Low
		for _, class := range cold.VulnClasses {
			if class != "" {
				classes[class] = true
			}
		}
	}
	st.VulnClasses = st.VulnClasses[:0]
	for class := range classes {
		st.VulnClasses = append(st.VulnClasses, class)
	}
	sort.Strings(st.VulnClasses)
	return st, nil
}

// GetFinding returns one row including its report, or nil when absent.
func (d *DB) GetFinding(id int64) (*DBFinding, error) {
	f := &DBFinding{}
	var assets string
	var receipt []byte
	err := d.QueryRow(`SELECT `+findingSelectCols+`, COALESCE(f.report,'')
FROM findings f LEFT JOIN tasks t ON f.task_id=t.id WHERE f.id=$1`, id).Scan(
		&f.ID, &f.TaskID, &f.NodeID, &f.VulnClass, &f.Name, &f.Severity,
		&f.CVSSVector, &f.CVSSScore, &f.CWEID, &f.Summary,
		&f.Evidence, &f.Worker, &assets, &f.Status, &f.CreatedAt, &f.TaskDescription,
		&f.EvidenceVersion, &f.ReportEvidenceVersion, &f.TrafficCount,
		&f.VerificationState, &receipt, &f.VerificationRetestID, &f.VerifiedAt, &f.Report)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.VerificationReceipt = receipt
	_ = json.Unmarshal([]byte(assets), &f.AssetIDs)
	return f, nil
}

// DeleteFinding removes the finding and its originating finding node. A missing
// finding is (0, nil).
func (d *DB) DeleteFinding(id int64) (n int64, err error) {
	err = d.WithEvidenceTx(context.Background(), func(tx *sql.Tx) error {
		if err := LockFindingEvidenceTx(tx, id, nil); err != nil {
			if errors.Is(err, ErrFindingNotFound) {
				return nil
			}
			return err
		}
		var nodeID sql.NullInt64
		if err := tx.QueryRow(`DELETE FROM findings WHERE id=$1 RETURNING node_id`, id).Scan(&nodeID); err != nil {
			return err
		}
		if nodeID.Valid {
			if _, err := tx.Exec(`DELETE FROM exploration_nodes WHERE id=$1 AND kind='finding'`, nodeID.Int64); err != nil {
				return err
			}
		}
		n = 1
		return nil
	})
	return
}

// DeleteFindingsByTask removes every finding row of a task.
func (d *DB) DeleteFindingsByTask(taskID int64) (int64, error) {
	res, err := d.Exec(`DELETE FROM findings WHERE task_id=$1`, taskID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetFindingStatus bare-updates triage state without a push event.
func (d *DB) SetFindingStatus(id int64, status string) (int64, error) {
	res, err := d.Exec(`UPDATE findings SET status=$1 WHERE id=$2`, status, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetFindingReportByNodeID writes the report for the finding backed by nodeID
// with legacy (non-CAS) semantics.
func (d *DB) SetFindingReportByNodeID(nodeID int64, report string) (int64, error) {
	return d.SetFindingReportVersionByNodeID(context.Background(), nodeID, report, nil)
}

// setFindingCol updates one trusted column and mirrors it into the node
// payload. Missing rows return (0, nil).
func (d *DB) setFindingCol(id int64, col, jsonKey, val string) (int64, error) {
	var nodeID *int64
	err := d.QueryRow(`UPDATE findings SET `+col+`=$1 WHERE id=$2 RETURNING node_id`, val, id).Scan(&nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if nodeID != nil {
		_, _ = d.Exec(`UPDATE exploration_nodes
SET payload=jsonb_set(payload,'{`+jsonKey+`}',to_jsonb($1::text)) WHERE id=$2`, val, *nodeID)
	}
	return 1, nil
}

// SetFindingSeverity updates severity and mirrors it onto the node.
func (d *DB) SetFindingSeverity(id int64, severity string) (int64, error) {
	return d.setFindingCol(id, "severity", "severity", severity)
}

// SetFindingName updates the title (empty allowed) and mirrors it.
func (d *DB) SetFindingName(id int64, name string) (int64, error) {
	return d.setFindingCol(id, "name", "name", name)
}

// SetFindingVulnClass updates the class and mirrors it.
func (d *DB) SetFindingVulnClass(id int64, vulnclass string) (int64, error) {
	return d.setFindingCol(id, "vulnclass", "vulnclass", vulnclass)
}

// SetFindingScoring persists structured CVSS vector/score and CWE ID on one finding.
func (d *DB) SetFindingScoring(id int64, cvssVector *string, cvssScore *float64, clearScore bool, cweID *string) (int64, error) {
	var (
		sets []string
		args []any
	)
	if cvssVector != nil {
		args = append(args, strings.TrimSpace(*cvssVector))
		sets = append(sets, fmt.Sprintf("cvss_vector = $%d", len(args)))
	}
	if clearScore {
		sets = append(sets, "cvss_score = NULL")
	} else if cvssScore != nil {
		args = append(args, *cvssScore)
		sets = append(sets, fmt.Sprintf("cvss_score = $%d", len(args)))
	}
	if cweID != nil {
		args = append(args, strings.TrimSpace(*cweID))
		sets = append(sets, fmt.Sprintf("cwe_id = $%d", len(args)))
	}
	if len(sets) == 0 {
		return 0, nil
	}
	args = append(args, id)
	res, err := d.Exec("UPDATE findings SET "+strings.Join(sets, ", ")+" WHERE id = $"+strconv.Itoa(len(args)), args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// FindingMeta is the standalone-row data grafted onto per-task finding nodes.
type FindingMeta struct {
	TrafficCount      int
	ID                int64
	Status            string
	VerificationState string
	AssetIDs          []int64
	CVSSVector        string
	CVSSScore         *float64
	CWEID             string
}

// FindingMetaByNodeID delegates to DB for AssetStore holders.
func (a *AssetStore) FindingMetaByNodeID(taskID int64) (map[int64]FindingMeta, error) {
	return a.db.FindingMetaByNodeID(taskID)
}

// FindingMetaByNodeID maps a task's finding node ids to status and assets.
func (d *DB) FindingMetaByNodeID(taskID int64) (map[int64]FindingMeta, error) {
	out := map[int64]FindingMeta{}
	if taskID <= 0 {
		return out, nil
	}
	rows, err := d.Query(`SELECT node_id, id, COALESCE(status,'pending'), COALESCE(verification_state,'legacy'), asset_ids,
(SELECT count(*) FROM finding_traffic_bindings b WHERE b.finding_id=findings.id),
COALESCE(cvss_vector, ''), cvss_score, COALESCE(cwe_id, '')
FROM findings WHERE task_id=$1 AND node_id IS NOT NULL`, taskID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID int64
		var meta FindingMeta
		var assets string
		if err := rows.Scan(&nodeID, &meta.ID, &meta.Status, &meta.VerificationState, &assets, &meta.TrafficCount,
			&meta.CVSSVector, &meta.CVSSScore, &meta.CWEID); err != nil {
			return out, err
		}
		_ = json.Unmarshal([]byte(assets), &meta.AssetIDs)
		out[nodeID] = meta
	}
	return out, rows.Err()
}
