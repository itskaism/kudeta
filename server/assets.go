// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/itskaism/kudeta/db"
)

const errCompanyRequestTooLarge = "request body is too large"

const maxCompanyMutationBodyBytes = 2 << 20

// companyScopeInputs accepts the structured [{kind,value}] form and the older
// bare-string list in the same array.
type companyScopeInputs []db.ScopeInput

func (items *companyScopeInputs) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed := make([]db.ScopeInput, 0, len(raw))
	for i, entry := range raw {
		var legacy string
		if json.Unmarshal(entry, &legacy) == nil {
			parsed = append(parsed, db.ScopeInput{Value: legacy})
			continue
		}
		var rule db.ScopeInput
		if err := json.Unmarshal(entry, &rule); err != nil {
			return fmt.Errorf("scope[%d] must be a string or {kind,value}", i)
		}
		parsed = append(parsed, rule)
	}
	*items = parsed
	return nil
}

func decodeCompanyMutationRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxCompanyMutationBodyBytes)
	err := json.NewDecoder(r.Body).Decode(value)
	if err == nil {
		return true
	}
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		writeErr(w, http.StatusRequestEntityTooLarge, errCompanyRequestTooLarge)
	} else {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
	}
	return false
}

func (s *Server) assetStore() *db.AssetStore {
	if s.m.pg == nil {
		return nil
	}
	return s.m.pg.Assets()
}

func (s *Server) companyStore() *db.CompanyStore {
	if s.m.pg == nil {
		return nil
	}
	return s.m.pg.Companies()
}

func (s *Server) companyStoreOr503(w http.ResponseWriter) *db.CompanyStore {
	store := s.companyStore()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
	}
	return store
}

func (s *Server) assetStoreOr503(w http.ResponseWriter) *db.AssetStore {
	store := s.assetStore()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
	}
	return store
}

// writeCompanyScopeFailure classifies a failed scope mutation.
func writeCompanyScopeFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrCompanyNotFound) {
		writeErr(w, http.StatusNotFound, "company not found")
		return
	}
	var invalid *db.CompanyScopeValidationError
	if errors.As(err, &invalid) {
		writeErr(w, http.StatusBadRequest, invalid.Error())
		return
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
}

// GET /api/companies

func (s *Server) listCompanies(w http.ResponseWriter, r *http.Request) {
	store := s.companyStoreOr503(w)
	if store == nil {
		return
	}
	companies, err := store.ListCompanies()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, companies)
}

// POST /api/companies

func (s *Server) createCompany(w http.ResponseWriter, r *http.Request) {
	store := s.companyStoreOr503(w)
	if store == nil {
		return
	}
	var request struct {
		Name  string             `json:"name"`
		Logo  string             `json:"logo"`
		Scope companyScopeInputs `json:"scope"`
	}
	if !decodeCompanyMutationRequest(w, r, &request) {
		return
	}
	request.Name = strings.TrimSpace(request.Name)
	if request.Name == "" {
		writeErr(w, http.StatusBadRequest, "name required")
		return
	}
	if err := db.ValidateCompanyScopeInputBounds(request.Scope); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	id, added, skipped, invalid, scopeErrors, err :=
		store.CreateCompanyWithScope(request.Name, request.Logo, request.Scope, "api")
	if err != nil {
		switch {
		case errors.Is(err, db.ErrCompanyNameConflict):
			writeErr(w, http.StatusConflict, errCompanyNameConflict)
		default:
			var validation *db.CompanyScopeValidationError
			if errors.As(err, &validation) {
				writeErr(w, http.StatusBadRequest, validation.Error())
			} else {
				writeErr(w, http.StatusInternalServerError, err.Error())
			}
		}
		return
	}

	response := map[string]any{
		"id":            id,
		"created":       true,
		"scope_added":   added,
		"scope_skipped": skipped,
		"scope_invalid": invalid,
	}
	if len(scopeErrors) > 0 {
		response["scope_errors"] = scopeErrors
	}
	writeJSON(w, http.StatusCreated, response)
}

// GET /api/companies/{id}

func (s *Server) getCompany(w http.ResponseWriter, r *http.Request) {
	store := s.companyStoreOr503(w)
	if store == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	company, err := store.GetCompany(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if company == nil {
		writeErr(w, http.StatusNotFound, "company not found")
		return
	}
	scope, err := store.GetScope(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"company": company, "scope": scope})
}

// POST /api/companies/{id}/scope

func (s *Server) addCompanyScope(w http.ResponseWriter, r *http.Request) {
	store := s.companyStoreOr503(w)
	if store == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid company id")
		return
	}
	var request struct {
		Scope  companyScopeInputs `json:"scope"`
		Reason string             `json:"reason"`
		Reset  bool               `json:"reset"`
	}
	if !decodeCompanyMutationRequest(w, r, &request) {
		return
	}
	if err := db.ValidateCompanyScopeInputBounds(request.Scope); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var added, skipped, invalid int
	var scopeErrors []string
	if request.Reset {
		added, invalid, scopeErrors, err = store.UpdateScopeInputsChecked(id, request.Scope, request.Reason)
	} else {
		added, skipped, invalid, scopeErrors, err = store.AddScopeInputsChecked(id, request.Scope, request.Reason)
	}
	if err != nil {
		writeCompanyScopeFailure(w, err)
		return
	}

	response := map[string]any{"added": added, "skipped": skipped, "invalid": invalid}
	if len(scopeErrors) > 0 {
		response["errors"] = scopeErrors
	}
	// The warning describes pre-existing bad assets, not this request, so a
	// failure to build it must not disturb an already committed write.
	if warning, warnErr := store.MalformedIPAssetWarning(); warnErr == nil && warning != "" {
		response["warnings"] = []string{warning}
	}
	writeJSON(w, http.StatusOK, response)
}

// DELETE /api/companies/{id}

func (s *Server) deleteCompany(w http.ResponseWriter, r *http.Request) {
	store := s.companyStoreOr503(w)
	if store == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var request struct {
		DeleteAssets bool `json:"delete_assets"`
	}
	// An empty body means the defaults; anything else must be exactly one JSON
	// value so a truncated or doubled body is not silently accepted.
	decoder := json.NewDecoder(r.Body)
	switch err := decoder.Decode(&request); {
	case err == nil:
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			if err == nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON: multiple values")
			} else {
				writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			}
			return
		}
	case !errors.Is(err, io.EOF):
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	deleted, err := s.m.DeleteCompanyWithAssets(id, request.DeleteAssets)
	if err != nil {
		if errors.Is(err, db.ErrCompanyNotFound) {
			writeErr(w, http.StatusNotFound, "company not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": 1, "assets_deleted": deleted})
}

// POST /api/companies/reattribute

func (s *Server) reattribute(w http.ResponseWriter, r *http.Request) {
	store := s.companyStoreOr503(w)
	if store == nil {
		return
	}
	if err := store.RecomputeAttribution(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

const (
	defaultAssetPageSize = 50
	maxAssetPageSize     = 200
)

// GET /api/assets

func (s *Server) listAssets(w http.ResponseWriter, r *http.Request) {
	store := s.assetStoreOr503(w)
	if store == nil {
		return
	}
	query := r.URL.Query()
	typ := query.Get("type")
	limit, _ := strconv.Atoi(query.Get("limit"))
	switch {
	case limit <= 0:
		limit = defaultAssetPageSize
	case limit > maxAssetPageSize:
		limit = maxAssetPageSize
	}
	offset, _ := strconv.Atoi(query.Get("offset"))
	if offset < 0 {
		offset = 0
	}

	total := 0
	assets := []*db.Asset{}
	var err error

	if dsl := query.Get("dsl"); dsl != "" {
		if err := db.ValidateDSL(dsl); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		// A task id narrows the search to that task's test assets; zero is the
		// global asset view.
		taskID, _ := strconv.ParseInt(query.Get("task_id"), 10, 64)
		total, err = store.CountDSL(dsl, typ, taskID)
		if err == nil && offset < total {
			assets, err = store.QueryDSL(dsl, typ, taskID, limit, offset)
		}
	} else {
		companyID, _ := strconv.ParseInt(query.Get("company_id"), 10, 64)
		taskID, _ := strconv.ParseInt(query.Get("task_id"), 10, 64)
		switch {
		case companyID > 0:
			total, err = store.CountByCompany(companyID, typ)
			if err == nil && offset < total {
				assets, err = store.QueryByCompany(companyID, typ, limit, offset)
			}
		case taskID > 0:
			total, err = store.CountByTask(taskID, typ)
			if err == nil && offset < total {
				assets, err = store.QueryByTask(taskID, typ, limit, offset)
			}
		default:
			if typ == "" {
				typ = "root_domain"
			}
			total, err = store.CountByType(typ)
			if err == nil && offset < total {
				assets, err = store.QueryByType(typ, limit, offset)
			}
		}
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":  len(assets),
		"total":  total,
		"assets": assets,
	})
}

// GET /api/assets/counts

func (s *Server) assetCounts(w http.ResponseWriter, r *http.Request) {
	store := s.assetStoreOr503(w)
	if store == nil {
		return
	}
	taskID, _ := strconv.ParseInt(r.URL.Query().Get("task_id"), 10, 64)
	var counts map[string]int
	var err error
	if taskID > 0 {
		counts, err = store.CountsByTypeForTask(taskID)
	} else {
		counts, err = store.CountsByType()
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, counts)
}

// DELETE /api/assets

func (s *Server) deleteAssets(w http.ResponseWriter, r *http.Request) {
	store := s.assetStoreOr503(w)
	if store == nil {
		return
	}
	var request struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if len(request.IDs) == 0 {
		writeErr(w, http.StatusBadRequest, "ids required")
		return
	}
	deleted, err := store.DeleteByIDs(request.IDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

// POST /api/assets

func (s *Server) insertAssets(w http.ResponseWriter, r *http.Request) {
	store := s.assetStoreOr503(w)
	if store == nil {
		return
	}
	var request struct {
		TaskID int64 `json:"task_id"`
		Assets []struct {
			Type string `json:"type"`
			// Domain assets.
			Domain      string   `json:"domain"`
			ICP         string   `json:"icp"`
			RecordType  string   `json:"record_type"`
			RecordValue []string `json:"record_value"`
			// IP assets.
			IP           string           `json:"ip"`
			BoundDomains []string         `json:"bound_domains"`
			OpenPorts    []db.PortService `json:"open_ports"`
			// App assets.
			AppName     string `json:"app_name"`
			BundleID    string `json:"bundle_id"`
			Category    string `json:"category"`
			Description string `json:"description"`
			AppICP      string `json:"app_icp"`
			// HTTP services.
			URL           string           `json:"url"`
			Technologies  []string         `json:"technologies"`
			StatusCode    *int             `json:"status_code"`
			ContentLength *int64           `json:"content_length"`
			PageTitle     string           `json:"page_title"`
			FaviconMMH3   string           `json:"favicon_mmh3"`
			Auth          []map[string]any `json:"auth"`
			ServiceIP     string           `json:"service_ip"`
			// Other services.
			Port        int    `json:"port"`
			ServiceName string `json:"service_name"`
			// Endpoints.
			Method string           `json:"method"`
			Params []map[string]any `json:"params"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	type inserted struct {
		Index int    `json:"index"`
		ID    int64  `json:"id"`
		Type  string `json:"type"`
	}
	type failed struct {
		Index int    `json:"index"`
		Error string `json:"error"`
	}
	var results []inserted
	var errs []failed

	for i, item := range request.Assets {
		var id int64
		var err error
		switch item.Type {
		case "root_domain":
			id, err = store.UpsertRootDomain(db.UpsertRootDomainReq{
				Domain: item.Domain, ICP: item.ICP, TaskID: request.TaskID,
			})
		case "ip":
			id, err = store.UpsertIP(db.UpsertIPReq{
				IP: item.IP, BoundDomains: item.BoundDomains, OpenPorts: item.OpenPorts, TaskID: request.TaskID,
			})
		case "subdomain":
			id, err = store.UpsertSubdomain(db.UpsertSubdomainReq{
				Domain: item.Domain, RecordType: item.RecordType, RecordValue: item.RecordValue,
				ICP: item.ICP, TaskID: request.TaskID,
			})
		case "app":
			id, err = store.UpsertApp(db.UpsertAppReq{
				Name: item.AppName, BundleID: item.BundleID, Category: item.Category,
				Description: item.Description, ICP: item.AppICP, TaskID: request.TaskID,
			})
		case "service":
			serviceIP := item.ServiceIP
			if serviceIP == "" {
				serviceIP = item.IP
			}
			if item.URL == "" {
				id, err = store.UpsertOtherService(db.UpsertOtherServiceReq{
					Domain: item.Domain, IP: item.IP, Port: item.Port, ServiceName: item.ServiceName,
					Auth: item.Auth, TaskID: request.TaskID,
				})
			} else {
				id, err = store.UpsertHTTPService(db.UpsertHTTPServiceReq{
					URL: item.URL, Technologies: item.Technologies, StatusCode: item.StatusCode,
					ContentLength: item.ContentLength, PageTitle: item.PageTitle,
					FaviconMMH3: item.FaviconMMH3, Auth: item.Auth, IP: serviceIP, TaskID: request.TaskID,
				})
			}
		case "endpoint":
			serviceIP := item.ServiceIP
			if serviceIP == "" {
				serviceIP = item.IP
			}
			id, err = store.UpsertEndpoint(db.UpsertEndpointReq{
				URL: item.URL, Method: item.Method, Params: item.Params, IP: serviceIP, TaskID: request.TaskID,
			})
		default:
			errs = append(errs, failed{Index: i, Error: "unknown type: " + item.Type})
			continue
		}
		if err != nil {
			errs = append(errs, failed{Index: i, Error: err.Error()})
			continue
		}
		if request.TaskID > 0 {
			_ = store.SetTaskAssetSource(request.TaskID, id, "api", "registered via the asset API", nil)
		}
		results = append(results, inserted{Index: i, ID: id, Type: item.Type})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "errors": errs})
}
