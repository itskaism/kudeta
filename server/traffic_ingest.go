// SPDX-License-Identifier: AGPL-3.0-or-later
// Ingest of exchanges captured outside the MITM proxy.

package server

import (
	"encoding/json"
	"net/http"

	"github.com/itskaism/kudeta/traffic"
)

// Ingest is for deliberate outward captures (the browser extension today), not
// bulk sync, hence the small batch cap. Bodies are also cut server-side, as a
// backstop behind the capture side's own limits.
const (
	maxIngestBatch    = 50
	maxIngestBodySize = 256 << 10 // 256 KiB per body
)

// ingestTraffic records externally captured exchanges into the global traffic
// store, so browsing done by hand through an authenticated session becomes
// evidence exactly like proxy traffic.
func (s *Server) ingestTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 503, "traffic store is not available")
		return
	}
	var req struct {
		Exchanges []traffic.ExternalExchange `json:"exchanges"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if len(req.Exchanges) == 0 {
		writeErr(w, 400, "empty exchanges")
		return
	}
	if len(req.Exchanges) > maxIngestBatch {
		writeErr(w, 400, "too many exchanges in one batch")
		return
	}

	// One rejected exchange only increments failed; the rest of the batch is
	// still recorded.
	ingested, failed := 0, 0
	for _, e := range req.Exchanges {
		e.RequestBody = truncateBody(e.RequestBody)
		e.ResponseBody = truncateBody(e.ResponseBody)
		if err := tr.RecordExternal(e); err != nil {
			failed++
			continue
		}
		ingested++
	}
	writeJSON(w, 200, map[string]any{"ingested": ingested, "failed": failed})
}

// truncateBody caps a capture body and appends a marker so the cut is visible
// in the stored evidence.
func truncateBody(s string) string {
	if len(s) <= maxIngestBodySize {
		return s
	}
	return s[:maxIngestBodySize] + "\n... [truncated by ingest]"
}
