// SPDX-License-Identifier: AGPL-3.0-or-later
// HAR 1.2 traffic import and task-scoped export endpoints.

package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/traffic"
)

const (
	maxHARImportBytes   = 32 << 20 // 32 MiB upload cap
	maxHARImportEntries = 2000
	maxHARExportEntries = 1000
	maxHARExportBytes   = 20 << 20 // 20 MiB raw body budget
)

type harDocument struct {
	Log harLog `json:"log"`
}

type harLog struct {
	Version string      `json:"version"`
	Creator harCreator  `json:"creator"`
	Entries []harEntry  `json:"entries"`
}

type harCreator struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type harEntry struct {
	StartedDateTime string      `json:"startedDateTime"`
	Time            float64     `json:"time"`
	Request         harRequest  `json:"request"`
	Response        harResponse `json:"response"`
}

type harRequest struct {
	Method      string       `json:"method"`
	URL         string       `json:"url"`
	HTTPVersion string       `json:"httpVersion"`
	Headers     []harHeader  `json:"headers"`
	PostData    *harPostData `json:"postData,omitempty"`
	BodySize    int          `json:"bodySize"`
}

type harPostData struct {
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
}

type harResponse struct {
	Status      int         `json:"status"`
	StatusText  string      `json:"statusText"`
	HTTPVersion string      `json:"httpVersion"`
	Headers     []harHeader `json:"headers"`
	Content     harContent  `json:"content"`
	BodySize    int         `json:"bodySize"`
}

type harContent struct {
	Size     int    `json:"size"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Encoding string `json:"encoding,omitempty"`
}

type harHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// importTrafficHAR ingests a HAR 1.2 archive into the recording traffic store.
// URL userinfo is stripped, non-HTTP(S) schemes are skipped, and bodies are
// capped at maxIngestBodySize before storage and FTS5 indexing.
func (s *Server) importTrafficHAR(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, http.StatusServiceUnavailable, "traffic store is not available")
		return
	}
	var doc harDocument
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHARImportBytes)).Decode(&doc); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid HAR JSON: "+err.Error())
		return
	}
	if len(doc.Log.Entries) == 0 {
		writeErr(w, http.StatusBadRequest, "HAR archive contains no entries")
		return
	}
	if len(doc.Log.Entries) > maxHARImportEntries {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("HAR archive exceeds maximum of %d entries", maxHARImportEntries))
		return
	}

	imported, skipped, failed := 0, 0, 0
	for _, entry := range doc.Log.Entries {
		u, err := url.Parse(strings.TrimSpace(entry.Request.URL))
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			skipped++
			continue
		}
		// Strip embedded credentials from URLs before persisting.
		u.User = nil
		method := strings.ToUpper(strings.TrimSpace(entry.Request.Method))
		if method == "" {
			skipped++
			continue
		}

		reqHeaders := flattenHARHeaders(entry.Request.Headers)
		respHeaders := flattenHARHeaders(entry.Response.Headers)
		if entry.Response.Content.MimeType != "" {
			if _, has := respHeaders["content-type"]; !has {
				respHeaders["content-type"] = entry.Response.Content.MimeType
			}
		}

		reqBody := ""
		if entry.Request.PostData != nil {
			reqBody = truncateBody(entry.Request.PostData.Text)
			if entry.Request.PostData.MimeType != "" {
				if _, has := reqHeaders["content-type"]; !has {
					reqHeaders["content-type"] = entry.Request.PostData.MimeType
				}
			}
		}

		respBody := entry.Response.Content.Text
		if strings.EqualFold(strings.TrimSpace(entry.Response.Content.Encoding), "base64") && respBody != "" {
			if decoded, derr := base64.StdEncoding.DecodeString(respBody); derr == nil {
				respBody = string(decoded)
			}
		}
		respBody = truncateBody(respBody)

		status := entry.Response.Status
		if status <= 0 {
			status = 200
		}

		err = tr.RecordExternal(traffic.ExternalExchange{
			Method:          method,
			URL:             u.String(),
			Status:          status,
			RequestHeaders:  reqHeaders,
			RequestBody:     reqBody,
			ResponseHeaders: respHeaders,
			ResponseBody:    respBody,
		})
		if err != nil {
			failed++
			continue
		}
		imported++
	}

	actor := "admin"
	if id := operatorFrom(r); id != nil && strings.TrimSpace(id.Operator.Username) != "" {
		actor = id.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "traffic.har_imported", "traffic", "", map[string]any{
		"imported": imported,
		"skipped":  skipped,
		"failed":   failed,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"imported": imported,
		"skipped":  skipped,
		"failed":   failed,
	})
}

// exportTrafficHAR exports captured exchanges as a standard HAR 1.2 archive.
// When task_id is specified, export fails closed if the asset store is
// unavailable and returns an empty HAR document when the task has zero hosts.
func (s *Server) exportTrafficHAR(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, http.StatusServiceUnavailable, "traffic store is not available")
		return
	}
	q := r.URL.Query()
	hostFilter := strings.TrimSpace(q.Get("host"))
	redactSecrets := q.Get("redact") == "1" || strings.EqualFold(strings.TrimSpace(q.Get("redact")), "true")
	limit := atoiDefault(q.Get("limit"), 200)
	if limit < 1 {
		limit = 1
	} else if limit > maxHARExportEntries {
		limit = maxHARExportEntries
	}

	var allowedHosts map[string]struct{}
	if rawTask := strings.TrimSpace(q.Get("task_id")); rawTask != "" {
		taskID, err := strconv.ParseInt(rawTask, 10, 64)
		if err != nil || taskID <= 0 {
			writeErr(w, http.StatusBadRequest, "bad task_id")
			return
		}
		if s.m == nil || s.m.assets == nil {
			writeErr(w, http.StatusServiceUnavailable, "asset store is unavailable for task-scoped HAR export")
			return
		}
		hosts, err := s.taskHostsForExport(taskID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to resolve task hosts: "+err.Error())
			return
		}
		if len(hosts) == 0 {
			writeHARDocument(w, nil)
			return
		}
		allowedHosts = hosts
	}

	metas, _, err := tr.Page(traffic.PageQuery{
		Host:    hostFilter,
		Method:  strings.TrimSpace(q.Get("method")),
		Path:    strings.TrimSpace(q.Get("path")),
		Status:  strings.TrimSpace(q.Get("status")),
		RespMin: -1,
		RespMax: -1,
		Sort:    "ts",
		Order:   "desc",
	}, 0, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	entries := make([]harEntry, 0, len(metas))
	var rawBudget int64
	for _, m := range metas {
		if allowedHosts != nil {
			if _, ok := allowedHosts[strings.ToLower(strings.TrimSpace(m.Host))]; !ok {
				continue
			}
		}
		var detail struct {
			ReqHead, RespHead, ReqBody, RespBody string
			ContentType, Method, URL             string
			TS                                   int64
			Status                               int
		}
		var found bool
		derr := tr.ReadEvidence(r.Context(), []string{m.ID}, func(ev traffic.EvidenceExchange) error {
			remaining := maxHARExportBytes - rawBudget
			if remaining <= 0 {
				return nil
			}
			var reqBytes, respBytes []byte
			if ev.Request != nil {
				reqBytes, _ = io.ReadAll(io.LimitReader(ev.Request, remaining+1))
			}
			if ev.Response != nil && remaining+1-int64(len(reqBytes)) > 0 {
				respBytes, _ = io.ReadAll(io.LimitReader(ev.Response, remaining+1-int64(len(reqBytes))))
			}
			detail.ReqHead = ev.ReqHead
			detail.RespHead = ev.RespHead
			detail.ReqBody = string(reqBytes)
			detail.RespBody = string(respBytes)
			detail.ContentType = ev.ContentType
			detail.Method = ev.Method
			detail.URL = ev.URL
			detail.TS = ev.TS
			detail.Status = ev.Status
			found = true
			return nil
		})
		if derr != nil || !found {
			continue
		}
		reqHdrs := parseRawHeadersForHAR(detail.ReqHead)
		respHdrs := parseRawHeadersForHAR(detail.RespHead)
		if redactSecrets {
			reqHdrs = redactHARHeaders(reqHdrs)
			respHdrs = redactHARHeaders(respHdrs)
		}

		reqBody := detail.ReqBody
		respBody := detail.RespBody
		if rawBudget+int64(len(reqBody)+len(respBody)) > maxHARExportBytes {
			break
		}
		rawBudget += int64(len(reqBody) + len(respBody))

		content := harContent{
			Size:     len(respBody),
			MimeType: detail.ContentType,
		}
		if len(respBody) > 0 {
			if utf8.ValidString(respBody) && !strings.ContainsRune(respBody, '\x00') {
				content.Text = respBody
			} else {
				content.Text = base64.StdEncoding.EncodeToString([]byte(respBody))
				content.Encoding = "base64"
			}
		}

		req := harRequest{
			Method:      detail.Method,
			URL:         detail.URL,
			HTTPVersion: "HTTP/1.1",
			Headers:     reqHdrs,
			BodySize:    len(reqBody),
		}
		if reqBody != "" {
			req.PostData = &harPostData{
				MimeType: findHARHeader(reqHdrs, "content-type"),
				Text:     reqBody,
			}
		}

		entries = append(entries, harEntry{
			StartedDateTime: time.Unix(detail.TS, 0).UTC().Format(time.RFC3339),
			Time:            0,
			Request:         req,
			Response: harResponse{
				Status:      detail.Status,
				StatusText:  http.StatusText(detail.Status),
				HTTPVersion: "HTTP/1.1",
				Headers:     respHdrs,
				Content:     content,
				BodySize:    len(respBody),
			},
		})
	}

	actor := "admin"
	if id := operatorFrom(r); id != nil && strings.TrimSpace(id.Operator.Username) != "" {
		actor = id.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "traffic.har_exported", "traffic", strings.TrimSpace(q.Get("task_id")), map[string]any{
		"entries": len(entries),
		"host":    hostFilter,
		"redact":  redactSecrets,
	})
	writeHARDocument(w, entries)
}

func isSensitiveHARHeader(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	switch low {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "x-api-key", "x-auth-token", "x-csrf-token", "x-xsrf-token":
		return true
	}
	return strings.Contains(low, "token") || strings.Contains(low, "secret") || strings.Contains(low, "api-key") || strings.Contains(low, "apikey")
}

func redactHARHeaders(in []harHeader) []harHeader {
	if len(in) == 0 {
		return in
	}
	out := make([]harHeader, len(in))
	for i, h := range in {
		if isSensitiveHARHeader(h.Name) {
			out[i] = harHeader{Name: h.Name, Value: "[REDACTED]"}
		} else {
			out[i] = h
		}
	}
	return out
}

func (s *Server) taskHostsForExport(taskID int64) (map[string]struct{}, error) {
	rawHosts, err := s.m.assets.HostsByTask(taskID)
	if err != nil {
		return nil, err
	}
	hosts := make(map[string]struct{}, len(rawHosts))
	for _, raw := range rawHosts {
		h := strings.ToLower(strings.TrimSpace(raw))
		if h == "" {
			continue
		}
		if strings.Contains(h, "://") {
			if u, uerr := url.Parse(h); uerr == nil && u.Hostname() != "" {
				h = strings.ToLower(u.Hostname())
			}
		}
		hosts[h] = struct{}{}
	}
	return hosts, nil
}

func writeHARDocument(w http.ResponseWriter, entries []harEntry) {
	if entries == nil {
		entries = []harEntry{}
	}
	doc := harDocument{
		Log: harLog{
			Version: "1.2",
			Creator: harCreator{Name: "Kudeta", Version: BuildVersion},
			Entries: entries,
		},
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="kudeta-traffic.har"`)
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(doc)
}

func flattenHARHeaders(headers []harHeader) map[string]string {
	out := make(map[string]string, len(headers))
	for _, h := range headers {
		name := strings.ToLower(strings.TrimSpace(h.Name))
		if name == "" || strings.HasPrefix(name, ":") {
			continue
		}
		if strings.ContainsAny(name, "\r\n\x00") || strings.ContainsAny(h.Value, "\r\n\x00") {
			continue
		}
		if prev, exists := out[name]; exists && prev != "" {
			out[name] = prev + ", " + h.Value
		} else {
			out[name] = h.Value
		}
	}
	return out
}

func parseRawHeadersForHAR(rawHead string) []harHeader {
	lines := strings.Split(strings.ReplaceAll(rawHead, "\r\n", "\n"), "\n")
	out := make([]harHeader, 0, len(lines))
	for i, line := range lines {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue // skip request/status line
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name := strings.TrimSpace(k)
		if name == "" {
			continue
		}
		out = append(out, harHeader{Name: name, Value: strings.TrimSpace(v)})
	}
	return out
}

func findHARHeader(headers []harHeader, key string) string {
	for _, h := range headers {
		if strings.EqualFold(h.Name, key) {
			return h.Value
		}
	}
	return ""
}
