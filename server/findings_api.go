// SPDX-License-Identifier: AGPL-3.0-or-later
// Findings listing, stats, export, lineage, and mutation handlers.

package server

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/report"
)

func (s *Server) findings(w http.ResponseWriter, r *http.Request) {
	// Without a task this is the global Findings page, read from the standalone
	// findings table so entries outlive their task. With a task only that task's
	// exploration_nodes are read.
	q := r.URL.Query()
	taskParam := q.Get("task")
	if taskParam == "" {
		// page/limit switch to a server-paginated {items,total,...} shape; without
		// them a bare array keeps dashboard aggregation working. Filters and sort
		// are pushed into SQL either way.
		if q.Get("page") == "" && q.Get("limit") == "" {
			fs, _ := s.m.pg.ListFindings(500)
			assets := s.resolveFindingAssets(fs)
			out := make([]FindingDTO, 0, len(fs))
			for _, f := range fs {
				out = append(out, findingFromDB(f, assets))
			}
			writeJSON(w, 200, out)
			return
		}
		page := findingPaginationParam(q.Get("page"), 1, 0)
		limit := findingPaginationParam(q.Get("limit"), 20, 200)
		fs, total, err := s.m.pg.ListFindingsPage(findingFilterFromQuery(q), page, limit)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		assets := s.resolveFindingAssets(fs)
		out := make([]FindingDTO, 0, len(fs))
		for _, f := range fs {
			out = append(out, findingFromDB(f, assets))
		}
		writeJSON(w, 200, map[string]any{"items": out, "total": total, "page": page, "page_size": limit})
		return
	}
	t := s.m.ResolveTask(taskParam)
	if t == nil {
		writeJSON(w, 200, []any{})
		return
	}
	f, err := t.Store.ListByKind(db.KindFinding, 200)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	tid, _ := strconv.ParseInt(t.ID, 10, 64)
	meta, err := s.m.pg.FindingMetaByNodeID(tid)
	if err != nil {
		log.Printf("[findings] task=%s meta: %v", t.ID, err)
	}
	var aidSet []int64
	for _, m := range meta {
		aidSet = append(aidSet, m.AssetIDs...)
	}
	assets := s.resolveAssetIDs(aidSet)
	out := findingDTOsForTask(t, f, meta, assets)

	// Findings of related tasks are a live read-only view. Provenance metadata
	// lets the UI suppress mutation while keeping ids stable.
	sources, err := t.Store.DirectSourceStores()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, source := range sources {
		nodes, listErr := source.Store.ListByKind(db.KindFinding, 200)
		if listErr != nil {
			writeErr(w, 500, listErr.Error())
			return
		}
		for _, node := range nodes {
			node.SourceTaskID = source.Task.TaskID
			node.Inherited = true
		}
		sourceMeta, metaErr := s.m.pg.FindingMetaByNodeID(source.Task.TaskID)
		if metaErr != nil {
			log.Printf("[findings] source_task=%d meta: %v", source.Task.TaskID, metaErr)
		}
		var sourceAssetIDs []int64
		for _, item := range sourceMeta {
			sourceAssetIDs = append(sourceAssetIDs, item.AssetIDs...)
		}
		out = append(out, findingDTOsForOwner(
			i64s(source.Task.TaskID),
			source.Task.Description,
			nodes,
			sourceMeta,
			s.resolveAssetIDs(sourceAssetIDs),
		)...)
	}
	writeJSON(w, 200, out)
}

// normFilter turns the frontend's "all" sentinel (and empty) into "" so the DB
// layer reads it as no filter.
func normFilter(v string) string {
	if v == "all" {
		return ""
	}
	return v
}

// resolveFindingAssets loads the assets anchored by the given findings, keyed by
// id, for DTO labels.
func (s *Server) resolveFindingAssets(fs []*db.DBFinding) map[int64]*db.Asset {
	var ids []int64
	for _, f := range fs {
		ids = append(ids, f.AssetIDs...)
	}
	return s.resolveAssetIDs(ids)
}

// resolveAssetIDs de-duplicates ids and loads their rows into an id→asset map.
func (s *Server) resolveAssetIDs(ids []int64) map[int64]*db.Asset {
	assets := map[int64]*db.Asset{}
	seen := map[int64]bool{}
	var uniq []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return assets
	}
	list, err := s.m.pg.Assets().GetByIDs(uniq)
	if err != nil {
		log.Printf("[findings] resolve assets: %v", err)
	}
	for _, a := range list {
		assets[a.ID] = a
	}
	return assets
}

// findingStats serves the whole-table aggregates behind the stat cards and the
// vulnerability-class filter of the paged Findings page.
func (s *Server) findingStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.m.pg.FindingStats()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

// getFinding returns one finding by standalone-table id (DTO finding_id) with
// its anchored assets resolved.
func (s *Server) getFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	assets := s.resolveAssetIDs(f.AssetIDs)
	dto := findingFromDB(f, assets)
	if contextTaskID := strings.TrimSpace(r.URL.Query().Get("context_task")); contextTaskID != "" {
		contextTask := s.m.ResolveTask(contextTaskID)
		if contextTask == nil {
			writeErr(w, 404, "context task not found")
			return
		}
		sourceTaskID, inherited, allowed := findingProvenanceInTask(contextTask, f.TaskID)
		if !allowed {
			writeErr(w, 404, "finding not available in task context")
			return
		}
		dto.SourceTaskID = sourceTaskID
		dto.Inherited = inherited
	}
	writeJSON(w, 200, dto)
}

// findingsExport streams the Findings page selection.
//
//	scope  = filtered (keep page filters) | all | selected (checked ids)
//	format = md-single | md-zip | csv | json | sarif | html
//	ids    = comma-separated ids, required for scope=selected
//	the filter params severity/status/vulnclass/task_id/q/sort apply to scope=filtered
func (s *Server) findingsExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	scope := q.Get("scope")
	format := q.Get("format")

	var ids []int64
	var filter db.FindingFilter
	switch scope {
	case "selected":
		for _, part := range strings.Split(q.Get("ids"), ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id <= 0 {
				writeErr(w, 400, "bad finding id: "+part)
				return
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			writeErr(w, 400, "no findings selected")
			return
		}
	case "all":
		// An empty filter adds no conditions.
	case "filtered", "":
		filter = findingFilterFromQuery(q)
	default:
		writeErr(w, 400, "bad scope: "+scope)
		return
	}

	fs, err := s.m.pg.ListFindingsForExport(filter, ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	stage, err := os.MkdirTemp("", "kudeta-finding-export-")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(stage)
	if err = s.evidenceStore().StageFindingsExport(r.Context(), fs, stage, format == "md-zip"); err != nil {
		evidenceError(w, err)
		return
	}
	now := time.Now()
	stamp := now.Format("20060102-150405")
	setDownload := func(contentType, filename string) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}

	switch format {
	case "md-single":
		setDownload("text/markdown; charset=utf-8", "findings-"+stamp+".md")
		_, _ = w.Write([]byte(report.FindingsMarkdown(fs, now)))
	case "md-zip":
		path := filepath.Join(stage, "findings.zip")
		if err := buildFindingsEvidenceZip(path, fs, stage, now); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		file, err := os.Open(path)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		defer file.Close()
		setDownload("application/zip", "findings-"+stamp+".zip")
		http.ServeContent(w, r, "findings.zip", now, file)
	case "csv":
		setDownload("text/csv; charset=utf-8", "findings-"+stamp+".csv")
		_, _ = w.Write(report.FindingsCSV(fs))
	case "json":
		assets := s.resolveFindingAssets(fs)
		out := make([]FindingDTO, 0, len(fs))
		for _, f := range fs {
			for i := range f.TrafficBindings {
				f.TrafficBindings[i].Snapshot.ReqHead = ""
				f.TrafficBindings[i].Snapshot.RespHead = ""
			}
			out = append(out, findingFromDB(f, assets))
		}
		setDownload("application/json; charset=utf-8", "findings-"+stamp+".json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
	case "sarif":
		assets := s.resolveFindingAssets(fs)
		payload, err := report.FindingsSARIFWithAssets(fs, assets, now)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		setDownload("application/sarif+json; charset=utf-8", "findings-"+stamp+".sarif.json")
		_, _ = w.Write(payload)
	case "html":
		assets := s.resolveFindingAssets(fs)
		setDownload("text/html; charset=utf-8", "findings-"+stamp+".html")
		_, _ = w.Write(report.FindingsHTMLWithAssets(fs, assets, now))
	default:
		writeErr(w, 400, "bad format: "+format)
	}
}

func findingProvenanceInTask(contextTask *Task, findingTaskID *int64) (sourceTaskID string, inherited, allowed bool) {
	if contextTask == nil || findingTaskID == nil {
		return "", false, false
	}
	contextID, err := strconv.ParseInt(contextTask.ID, 10, 64)
	if err != nil {
		return "", false, false
	}
	if *findingTaskID == contextID {
		return "", false, true
	}
	for _, sourceID := range contextTask.lifecycleSnapshot().SourceTaskIDs {
		if sourceID == *findingTaskID {
			return i64s(sourceID), true, true
		}
	}
	return "", false, false
}

// findingLineage returns the sub-DAG from the task root to this finding — its
// node, its ancestors and the edges among them — so the detail page can show the
// route taken. Empty {nodes,edges} when the originating task is gone.
func (s *Server) findingLineage(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	empty := map[string]any{"nodes": []any{}, "edges": []any{}}
	if f.NodeID == nil || f.TaskID == nil {
		writeJSON(w, 200, empty)
		return
	}
	t := s.m.ResolveTask(i64s(*f.TaskID))
	if t == nil {
		writeJSON(w, 200, empty)
		return
	}
	nodes, edges, err := t.Store.FindingLineage(*f.NodeID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": taskNodeDTOs(nodes), "edges": edgeDTOs(edges)})
}

var reFindingCWEID = regexp.MustCompile(`(?i)^CWE-(\d{1,6})$`)

// nullableFloat distinguishes an omitted JSON field from explicit null or a number.
type nullableFloat struct {
	set   bool
	null  bool
	value float64
}

func (n *nullableFloat) UnmarshalJSON(data []byte) error {
	n.set = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "null" {
		n.null = true
		return nil
	}
	var v float64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	n.value = v
	return nil
}

func validateCVSSVector(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > 256 || strings.ContainsAny(v, " \t\r\n\x00") {
		return "", fmt.Errorf("bad cvss_vector: %s", v)
	}
	if !strings.HasPrefix(v, "CVSS:4.0/") && !strings.HasPrefix(v, "CVSS:3.") {
		return "", fmt.Errorf("bad cvss_vector: expected CVSS:4.0/ or CVSS:3. prefix")
	}
	return v, nil
}

func validateCVSSScore(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 10 {
		return fmt.Errorf("bad cvss_score: must be a finite number in [0, 10]")
	}
	return nil
}

func normalizeCWEID(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	m := reFindingCWEID.FindStringSubmatch(v)
	if m == nil {
		return "", fmt.Errorf("bad cwe_id: expected CWE-<digits>")
	}
	return "CWE-" + m[1], nil
}

// patchFinding updates any subset of {status, severity, name, vulnclass,
// cvss_vector, cvss_score, cwe_id} by standalone id. A severity change is
// mirrored to the source node so the task view stays consistent. The updated
// DTO is returned.
func (s *Server) patchFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	var body struct {
		Status     *string       `json:"status"`
		Severity   *string       `json:"severity"`
		Name       *string       `json:"name"`
		VulnClass  *string       `json:"vulnclass"`
		CVSSVector *string       `json:"cvss_vector"`
		CVSSScore  nullableFloat `json:"cvss_score"`
		CWEID      *string       `json:"cwe_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if body.Status == nil && body.Severity == nil && body.Name == nil && body.VulnClass == nil &&
		body.CVSSVector == nil && !body.CVSSScore.set && body.CWEID == nil {
		writeErr(w, 400, "nothing to update: provide status/severity/name/vulnclass/cvss_vector/cvss_score/cwe_id")
		return
	}

	if body.Status != nil && !db.ValidFindingStatus(*body.Status) {
		writeErr(w, 400, "bad status: "+*body.Status)
		return
	}
	if body.Severity != nil && !db.ValidSeverity(*body.Severity) {
		writeErr(w, 400, "bad severity: "+*body.Severity)
		return
	}
	var (
		cvssVector *string
		cvssScore  *float64
		clearScore bool
		cweID      *string
	)
	if body.CVSSVector != nil {
		v, err := validateCVSSVector(*body.CVSSVector)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cvssVector = &v
	}
	if body.CVSSScore.set {
		if body.CVSSScore.null {
			clearScore = true
		} else {
			if err := validateCVSSScore(body.CVSSScore.value); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
			score := body.CVSSScore.value
			cvssScore = &score
		}
	}
	if body.CWEID != nil {
		v, err := normalizeCWEID(*body.CWEID)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cweID = &v
	}

	if s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	if body.Status != nil {
		// The notifying variant commits the status and the push event together,
		// leaving no window where the status changed but the event was lost. Event
		// registration failure does not block the update and is only logged.
		from, found, notified, err := s.m.pg.SetFindingStatusWithNotify(r.Context(), id, *body.Status)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !found {
			writeErr(w, 404, "finding not found")
			return
		}
		if !notified && from != *body.Status {
			log.Printf("[notify] status-change event not registered finding=%d %s->%s (status was updated)", id, from, *body.Status)
		}
	}
	if body.Severity != nil {
		n, err := s.m.pg.SetFindingSeverity(id, *body.Severity)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.Name != nil {
		n, err := s.m.pg.SetFindingName(id, strings.TrimSpace(*body.Name))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.VulnClass != nil {
		n, err := s.m.pg.SetFindingVulnClass(id, strings.TrimSpace(*body.VulnClass))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if cvssVector != nil || clearScore || cvssScore != nil || cweID != nil {
		n, err := s.m.pg.SetFindingScoring(id, cvssVector, cvssScore, clearScore, cweID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	writeJSON(w, 200, findingFromDB(f, s.resolveAssetIDs(f.AssetIDs)))
}

// deleteFinding removes the findings row together with its source node, by
// standalone id.
func (s *Server) deleteFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	n, err := s.m.pg.DeleteFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n == 0 {
		writeErr(w, 404, "finding not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true, "id": id})
}
