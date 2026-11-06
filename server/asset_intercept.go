// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/itskaism/kudeta/db"
)

// Global asset-intercept rules are persisted here; matching is performed by the
// db layer. A rule matches an asset (domain, IP, URL or CIDR) before a tool can
// touch it.

const (
	errAssetInterceptPatternEmpty      = "Enter a pattern"
	errAssetInterceptInvalidExactIPFmt = "exact_ip must be a valid IP address: %s"
	errAssetInterceptInvalidCIDRFmt    = "cidr must be a valid network range (e.g., 192.168.0.0/16): %s"
	errAssetInterceptInvalidKindFmt    = "Invalid kind value: %s"
)

type assetInterceptRuleReq struct {
	Enabled bool   `json:"enabled"`
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
	Note    string `json:"note"`
}

// freeFormAssetKinds are matched by the enforcement layer, so only their
// non-emptiness is checked here.
var freeFormAssetKinds = map[string]bool{
	"exact_domain": true,
	"exact_url":    true,
	"fuzzy_domain": true,
	"fuzzy_ip":     true,
	"fuzzy_url":    true,
}

// validateAssetInterceptRuleReq normalizes the pattern and rejects empty
// patterns, malformed strict kinds and unknown kinds.
func validateAssetInterceptRuleReq(req *assetInterceptRuleReq) error {
	req.Pattern = strings.TrimSpace(req.Pattern)
	if req.Pattern == "" {
		return errors.New(errAssetInterceptPatternEmpty)
	}
	if freeFormAssetKinds[req.Kind] {
		return nil
	}
	switch req.Kind {
	case "exact_ip":
		if net.ParseIP(req.Pattern) == nil {
			return fmt.Errorf(errAssetInterceptInvalidExactIPFmt, req.Pattern)
		}
	case "cidr":
		if _, _, err := net.ParseCIDR(req.Pattern); err != nil {
			return fmt.Errorf(errAssetInterceptInvalidCIDRFmt, req.Pattern)
		}
	default:
		return fmt.Errorf(errAssetInterceptInvalidKindFmt, req.Kind)
	}
	return nil
}

// GET /api/asset-intercept/rules

func (s *Server) assetInterceptListRules(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	rules, err := pg.ListAssetInterceptRules()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rules == nil {
		rules = []db.AssetInterceptRule{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

// POST /api/asset-intercept/rules

func (s *Server) assetInterceptCreateRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var request assetInterceptRuleReq
	if err := decode(r, &request); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateAssetInterceptRuleReq(&request); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rule, err := pg.CreateAssetInterceptRule(request.Kind, request.Pattern, request.Note, request.Enabled)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

// PUT /api/asset-intercept/rules/{id}

func (s *Server) assetInterceptUpdateRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad rule id")
		return
	}
	var request assetInterceptRuleReq
	if err := decode(r, &request); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateAssetInterceptRuleReq(&request); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rule, err := pg.UpdateAssetInterceptRule(id, request.Kind, request.Pattern, request.Note, request.Enabled)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

// DELETE /api/asset-intercept/rules/{id}

func (s *Server) assetInterceptDeleteRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad rule id")
		return
	}
	if err := pg.DeleteAssetInterceptRule(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// POST /api/asset-intercept/rules/{id}/toggle

func (s *Server) assetInterceptToggleRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad rule id")
		return
	}
	var request struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &request); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := pg.ToggleAssetInterceptRule(id, request.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": request.Enabled})
}
