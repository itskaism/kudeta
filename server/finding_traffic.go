// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/evidence"
)

const (
	trafficRouteBase = "/api/exploration/findings/{id}/traffic"
	trafficBodyLimit = 1 << 20
	trafficPageBytes = 8192
)

func (s *Server) evidenceStore() *evidence.Store {
	store := evidence.New(s.m.pg, s.m.traffic, filepath.Join(s.m.dir, "evidence"))
	store.OnRecord = func(_ context.Context, recorded *db.RecordedFinding) {
		s.autoQueueFindingRetest(recorded)
	}
	return store
}

// seedFindingTrafficTools adds the optional evidence arguments to the two
// writing tools and gives the reporter a read-only view. Properties are only
// inserted when absent: descriptions, required lists, bindings and disabled
// flags stay as the user left them. The flag makes the migration one-shot so a
// later unbinding is not resurrected on restart.
func (s *Server) seedFindingTrafficTools() {
	const flag = "finding_traffic_tools_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	for _, key := range []string{"report_finding", "update_finding_report"} {
		var schema any
		if key == "update_finding_report" {
			schema = s.toolUpdateFindingReport().InputSchema()
		} else {
			for _, seed := range agent.BuiltinToolSeeds() {
				if seed.Key == key {
					schema = seed.Schema
					break
				}
			}
		}
		raw, err := json.Marshal(schema)
		if err != nil {
			log.Printf("[evidence] tool schema: %v", err)
			return
		}
		var envelope map[string]json.RawMessage
		if err = json.Unmarshal(raw, &envelope); err != nil {
			return
		}
		var properties map[string]json.RawMessage
		if err = json.Unmarshal(envelope["properties"], &properties); err != nil {
			return
		}
		property := "traffic_refs"
		if key == "update_finding_report" {
			property = "evidence_version"
		}
		if len(properties[property]) == 0 {
			return
		}
		_, err = s.m.pg.Exec(`UPDATE tools SET schema=jsonb_set(schema,ARRAY['properties',$2::text],$3::jsonb,true),updated_at=now()
WHERE key=$1 AND system AND NOT(COALESCE(schema->'properties','{}'::jsonb) ? $2)`, key, property, string(properties[property]))
		if err != nil {
			log.Printf("[evidence] upgrade tool %s: %v", key, err)
			return
		}
	}
	if reporter, _ := s.m.pg.GetAgentByKey("reporter"); reporter != nil {
		if err := s.m.pg.AddAgentToToolBinding("reporter", []string{"get_finding_traffic"}); err != nil {
			return
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
}

func (s *Server) registerFindingTraffic(mux *http.ServeMux) {
	mux.HandleFunc("GET "+trafficRouteBase, s.getFindingTraffic)
	mux.HandleFunc("POST "+trafficRouteBase, s.bindFindingTraffic)
	mux.HandleFunc("PATCH "+trafficRouteBase+"/{binding_id}", s.editFindingTraffic)
	mux.HandleFunc("DELETE "+trafficRouteBase+"/{binding_id}", s.editFindingTraffic)
	mux.HandleFunc("PUT "+trafficRouteBase+"/order", s.editFindingTraffic)
	mux.HandleFunc("GET "+trafficRouteBase+"/{binding_id}", s.getFindingTrafficDetail)
	mux.HandleFunc("GET "+trafficRouteBase+"/{binding_id}/body", s.getFindingTrafficBody)
}

// evidenceError maps the evidence domain's sentinels onto transport statuses;
// anything unclassified is a validation problem.
func evidenceError(w http.ResponseWriter, err error) {
	status := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, db.ErrEvidenceConflict), errors.Is(err, db.ErrTaskArchiveState):
		status = http.StatusConflict
	case errors.Is(err, db.ErrFindingNotFound), errors.Is(err, db.ErrEvidenceNotFound):
		status = http.StatusNotFound
	}
	writeErr(w, status, err.Error())
}

// findingTrafficAccess resolves the finding and applies the optional
// cross-task context. Inherited findings are visible read-only.
func (s *Server) findingTrafficAccess(w http.ResponseWriter, r *http.Request, write bool) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid finding id")
		return 0, false
	}
	finding, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return 0, false
	}
	if finding == nil {
		writeErr(w, 404, "finding not found")
		return 0, false
	}
	if contextID := r.URL.Query().Get("context_task"); contextID != "" {
		task := s.m.ResolveTask(contextID)
		if task == nil {
			writeErr(w, 404, "context task not found")
			return 0, false
		}
		_, inherited, allowed := findingProvenanceInTask(task, finding.TaskID)
		if !allowed {
			writeErr(w, 404, "finding not available in task context")
			return 0, false
		}
		if write && inherited {
			writeErr(w, 403, errFindingTrafficInheritedReadonly)
			return 0, false
		}
	}
	return id, true
}

// trafficSummary keeps binding metadata but drops both message heads.
func trafficSummary(in *db.FindingTraffic) *db.FindingTraffic {
	out := *in
	out.Bindings = append([]db.FindingTrafficBinding{}, in.Bindings...)
	for i := range out.Bindings {
		out.Bindings[i].Snapshot.ReqHead = ""
		out.Bindings[i].Snapshot.RespHead = ""
	}
	return &out
}

func (s *Server) getFindingTraffic(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, false)
	if !ok {
		return
	}
	list, err := s.m.pg.GetFindingTraffic(r.Context(), id)
	if err != nil {
		evidenceError(w, err)
		return
	}
	writeJSON(w, 200, trafficSummary(list))
}

func (s *Server) bindFindingTraffic(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Refs []db.TrafficRef `json:"traffic_refs"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, trafficBodyLimit)).Decode(&req); err != nil {
		writeErr(w, 400, "invalid body")
		return
	}
	if len(req.Refs) == 0 {
		writeErr(w, 400, errFindingTrafficSelectRequired)
		return
	}
	list, err := s.evidenceStore().Bind(r.Context(), id, req.Refs)
	if err != nil {
		evidenceError(w, err)
		return
	}
	writeJSON(w, 200, trafficSummary(list))
}

func (s *Server) editFindingTraffic(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Version *int64   `json:"version"`
		Role    *string  `json:"role"`
		Note    *string  `json:"note"`
		Order   []string `json:"binding_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, trafficBodyLimit)).Decode(&req); err != nil || req.Version == nil {
		writeErr(w, 400, errFindingTrafficVersionRequired)
		return
	}
	reorder := r.Method == http.MethodPut
	var order []int64
	bindingID := int64(0)
	if reorder {
		if req.Order == nil {
			writeErr(w, 400, errFindingTrafficBindingIDsRequired)
			return
		}
		order = make([]int64, 0, len(req.Order))
		for _, raw := range req.Order {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value <= 0 {
				writeErr(w, 400, "invalid binding id")
				return
			}
			order = append(order, value)
		}
	} else {
		var err error
		bindingID, err = strconv.ParseInt(r.PathValue("binding_id"), 10, 64)
		if err != nil || bindingID <= 0 {
			writeErr(w, 400, "invalid binding id")
			return
		}
	}
	if err := s.m.pg.EditFindingTraffic(r.Context(), id, bindingID, *req.Version, req.Role, req.Note, r.Method == http.MethodDelete, order); err != nil {
		evidenceError(w, err)
		return
	}
	s.getFindingTraffic(w, r)
}

type evidencePreview struct {
	Content    string `json:"content"`
	Offset     int64  `json:"offset"`
	Total      int64  `json:"total"`
	NextOffset int64  `json:"next_offset"`
	Truncated  bool   `json:"truncated"`
	Binary     bool   `json:"binary"`
}

// readEvidencePreview pages through one side of a snapshot. The returned page
// ends on a UTF-8 boundary so concatenating pages reproduces text, and binary
// bodies are announced instead of rendered.
func readEvidencePreview(store *evidence.Store, snapshot db.TrafficEvidenceSnapshot, side string, offset, length int64) (out evidencePreview, err error) {
	if offset < 0 || length < 0 {
		return out, errors.New("offset / length must not be negative")
	}
	if length == 0 || length > trafficPageBytes {
		length = trafficPageBytes
	}
	body, total, err := store.OpenBody(snapshot, side)
	if err != nil {
		return out, err
	}
	defer body.Close()
	if offset > total {
		return out, errors.New("offset exceeds the body length")
	}
	if _, err = body.Seek(offset, io.SeekStart); err != nil {
		return out, err
	}
	raw, err := io.ReadAll(io.LimitReader(body, length))
	if err != nil {
		return out, err
	}
	if offset+int64(len(raw)) < total && len(raw) >= utf8.UTFMax {
		start := len(raw) - 1
		for start > 0 && raw[start]&0xc0 == 0x80 {
			start--
		}
		if !utf8.FullRune(raw[start:]) {
			raw = raw[:start]
		}
	}
	out = evidencePreview{
		Offset:     offset,
		Total:      total,
		NextOffset: offset + int64(len(raw)),
		Truncated:  offset+int64(len(raw)) < total,
		Binary:     bytes.IndexByte(raw, 0) >= 0 || (offset == 0 && !utf8.Valid(raw)),
	}
	if out.Binary {
		out.Content = fmt.Sprintf("[binary body, %d bytes; download to view]", total)
	} else {
		out.Content = string(bytes.ToValidUTF8(raw, nil))
	}
	return out, nil
}

func (s *Server) getFindingTrafficDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, false)
	if !ok {
		return
	}
	bindingID, err := strconv.ParseInt(r.PathValue("binding_id"), 10, 64)
	if err != nil || bindingID <= 0 {
		writeErr(w, 400, "invalid binding id")
		return
	}
	store := s.evidenceStore()
	var detail any
	err = store.WithBinding(r.Context(), id, bindingID, func(binding db.FindingTrafficBinding) error {
		request, err := readEvidencePreview(store, binding.Snapshot, "request", 0, trafficPageBytes)
		if err != nil {
			return err
		}
		response, err := readEvidencePreview(store, binding.Snapshot, "response", 0, trafficPageBytes)
		if err != nil {
			return err
		}
		detail = map[string]any{"binding": binding, "request": request, "response": response}
		return nil
	})
	if err != nil {
		evidenceError(w, err)
		return
	}
	writeJSON(w, 200, detail)
}

func (s *Server) getFindingTrafficBody(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, false)
	if !ok {
		return
	}
	bindingID, err := strconv.ParseInt(r.PathValue("binding_id"), 10, 64)
	if err != nil || bindingID <= 0 {
		writeErr(w, 400, "invalid binding id")
		return
	}
	side := r.URL.Query().Get("side")
	store := s.evidenceStore()
	// Resolve under the evidence lock, stream the blob outside it: both the
	// download and the preview scale with body size and would block writers for
	// the whole client transfer.
	binding, err := store.Binding(r.Context(), id, bindingID)
	if err != nil {
		evidenceError(w, err)
		return
	}
	if r.URL.Query().Get("download") == "1" {
		body, total, err := store.OpenBody(binding.Snapshot, side)
		if err != nil {
			evidenceError(w, err)
			return
		}
		defer body.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"evidence-%d-%s.bin\"", bindingID, side))
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		_, _ = io.Copy(w, body)
		return
	}
	offset, length := int64(0), int64(trafficPageBytes)
	for _, param := range []struct {
		name string
		dst  *int64
	}{{"offset", &offset}, {"length", &length}} {
		if raw := r.URL.Query().Get(param.name); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				evidenceError(w, err)
				return
			}
			*param.dst = value
		}
	}
	preview, err := readEvidencePreview(store, binding.Snapshot, side, offset, length)
	if err != nil {
		evidenceError(w, err)
		return
	}
	writeJSON(w, 200, preview)
}

func (s *Server) toolGetFindingTraffic() actool.CoreTool {
	return roTool("get_finding_traffic", "Read the real traffic evidence already bound to a finding; does not depend on the capture switch. finding_id is the standalone finding record ID returned by report_finding JSON (not the exploration node ID on the first line). First call without binding_id to get the list and its version; an empty list is normal — for non-HTTP findings such as TCP, or when nothing was captured, reports can still be written from text/command evidence and binding is not mandatory. When bindings exist, read the body in segments by binding_id, side (request/response), and offset. When writing the report, pass the version you read as evidence_version to update_finding_report, whose finding_id is still the exploration node ID.",
		objSchema(map[string]any{"finding_id": strParam("standalone finding record ID"), "binding_id": strParam("binding ID from the list; omit to return the list"), "side": strParam("request or response, default response"), "offset": map[string]any{"type": "integer"}, "length": map[string]any{"type": "integer"}}, "finding_id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var args struct {
				FindingID      json.RawMessage `json:"finding_id"`
				BindingID      json.RawMessage `json:"binding_id"`
				Side           string          `json:"side"`
				Offset, Length int64
			}
			if err := json.Unmarshal(in, &args); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id, bindingID := parseProfileID(args.FindingID), parseProfileID(args.BindingID)
			if err := s.agentFindingTrafficAccess(ctx, id, false); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(args.BindingID) == 0 {
				list, err := s.m.pg.GetFindingTraffic(ctx, id)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				return jsonResult(trafficSummary(list))
			}
			if args.Side == "" {
				args.Side = "response"
			}
			store := s.evidenceStore()
			var out any
			err := store.WithBinding(ctx, id, bindingID, func(binding db.FindingTrafficBinding) error {
				preview, err := readEvidencePreview(store, binding.Snapshot, args.Side, args.Offset, args.Length)
				if err != nil {
					return err
				}
				head := binding.Snapshot.ReqHead
				if args.Side == "response" {
					head = binding.Snapshot.RespHead
				}
				out = map[string]any{"binding_id": strconv.FormatInt(bindingID, 10), "head": head, "body": preview}
				return nil
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(out)
		})
}
