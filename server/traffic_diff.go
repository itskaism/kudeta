// SPDX-License-Identifier: AGPL-3.0-or-later
// Deterministic authorization differential comparison over two recorded exchanges.

package server

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/itskaism/kudeta/traffic"
)

const maxDiffIdentityBodyBytes = 4 << 20 // 4 MiB per response body

type diffExchangeSnap struct {
	ID          string
	Method      string
	URL         string
	Status      int
	ContentType string
	ReqHead     string
	RespBody    string
}

// diffIdentityTraffic compares two already-recorded traffic exchanges (e.g.
// Actor A vs Actor B, or authenticated vs unauthenticated) deterministically
// without issuing any network requests.
func (s *Server) diffIdentityTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, http.StatusServiceUnavailable, "traffic store is not available")
		return
	}
	var req struct {
		ExchangeIDA string `json:"exchange_id_a"`
		ExchangeIDB string `json:"exchange_id_b"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	idA := strings.TrimSpace(req.ExchangeIDA)
	idB := strings.TrimSpace(req.ExchangeIDB)
	if idA == "" || idB == "" {
		writeErr(w, http.StatusBadRequest, "exchange_id_a and exchange_id_b are required")
		return
	}
	if idA == idB {
		writeErr(w, http.StatusBadRequest, "exchange_id_a and exchange_id_b must be distinct captures")
		return
	}

	loadOne := func(id string) (*diffExchangeSnap, error) {
		var snap *diffExchangeSnap
		err := tr.ReadEvidence(r.Context(), []string{id}, func(ex traffic.EvidenceExchange) error {
			var bodyBytes []byte
			if ex.Response != nil {
				b, rerr := io.ReadAll(io.LimitReader(ex.Response, maxDiffIdentityBodyBytes))
				if rerr != nil {
					return rerr
				}
				bodyBytes = b
			}
			snap = &diffExchangeSnap{
				ID:          ex.ID,
				Method:      ex.Method,
				URL:         ex.URL,
				Status:      ex.Status,
				ContentType: ex.ContentType,
				ReqHead:     ex.ReqHead,
				RespBody:    string(bodyBytes),
			}
			return nil
		})
		return snap, err
	}

	a, err := loadOne(idA)
	if err != nil || a == nil {
		writeErr(w, http.StatusNotFound, "exchange_id_a not found")
		return
	}
	b, err := loadOne(idB)
	if err != nil || b == nil {
		writeErr(w, http.StatusNotFound, "exchange_id_b not found")
		return
	}

	statusSame := a.Status == b.Status
	bodyExact := a.RespBody == b.RespBody
	lenDelta := len(b.RespBody) - len(a.RespBody)
	sim := lineSimilarity(a.RespBody, b.RespBody)

	keysA, okA := topJSONKeys(a.RespBody)
	keysB, okB := topJSONKeys(b.RespBody)
	var sharedKeys, onlyAKeys, onlyBKeys []string
	if okA && okB {
		sharedKeys, onlyAKeys, onlyBKeys = diffStringSets(keysA, keysB)
	}

	authA := summarizeAuthHeaders(a.ReqHead)
	authB := summarizeAuthHeaders(b.ReqHead)

	verdict := "different_status"
	switch {
	case statusSame && bodyExact:
		verdict = "identical_response"
	case statusSame && sim >= 0.85:
		verdict = "high_similarity_review"
	case statusSame:
		verdict = "same_status_body_differs"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"exchange_a": map[string]any{
			"id":           a.ID,
			"method":       a.Method,
			"url":          a.URL,
			"status":       a.Status,
			"resp_len":     len(a.RespBody),
			"content_type": a.ContentType,
			"auth_headers": authA,
		},
		"exchange_b": map[string]any{
			"id":           b.ID,
			"method":       b.Method,
			"url":          b.URL,
			"status":       b.Status,
			"resp_len":     len(b.RespBody),
			"content_type": b.ContentType,
			"auth_headers": authB,
		},
		"status_same":     statusSame,
		"body_exact_same": bodyExact,
		"body_len_delta":  lenDelta,
		"similarity":      math.Round(sim*1000) / 1000,
		"json_keys": map[string]any{
			"compared": okA && okB,
			"shared":   sharedKeys,
			"only_a":   onlyAKeys,
			"only_b":   onlyBKeys,
		},
		"verdict": verdict,
	})
}

func lineSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return 0.0
	}
	setA := tokenSet(a)
	setB := tokenSet(b)
	if len(setA) == 0 && len(setB) == 0 {
		return 1.0
	}
	inter := 0
	for tok := range setA {
		if _, ok := setB[tok]; ok {
			inter++
		}
	}
	union := len(setA) + len(setB) - inter
	if union == 0 {
		return 0.0
	}
	return float64(inter) / float64(union)
}

func tokenSet(s string) map[string]struct{} {
	const maxTokens = 4096
	out := make(map[string]struct{})
	for _, field := range strings.Fields(s) {
		out[field] = struct{}{}
		if len(out) >= maxTokens {
			break
		}
	}
	return out
}

func topJSONKeys(body string) (map[string]struct{}, bool) {
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return nil, false
	}
	out := make(map[string]struct{}, len(obj))
	for k := range obj {
		out[k] = struct{}{}
	}
	return out, true
}

func diffStringSets(a, b map[string]struct{}) (shared, onlyA, onlyB []string) {
	for k := range a {
		if _, ok := b[k]; ok {
			shared = append(shared, k)
		} else {
			onlyA = append(onlyA, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			onlyB = append(onlyB, k)
		}
	}
	sort.Strings(shared)
	sort.Strings(onlyA)
	sort.Strings(onlyB)
	return shared, onlyA, onlyB
}

func summarizeAuthHeaders(rawHead string) []string {
	var present []string
	for _, h := range parseRawHeadersForHAR(rawHead) {
		low := strings.ToLower(h.Name)
		if low == "authorization" || low == "cookie" || strings.Contains(low, "token") || strings.Contains(low, "api-key") {
			present = append(present, h.Name)
		}
	}
	sort.Strings(present)
	return present
}
