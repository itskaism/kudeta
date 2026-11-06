// SPDX-License-Identifier: AGPL-3.0-or-later
// Non-embedded build: the API only, with no bundled frontend.

//go:build !embedui

package server

import "net/http"

// webuiHandler stands in for the SPA in the default build, which ships no
// frontend. Every UI request gets a 404 explaining the two ways forward: run the
// dev server (`cd web && npm run dev`) while working on the UI, or bake the
// export into the binary:
//
//	cd web && npm run build:static     # writes web/out
//	rsync -a --delete web/out/ server/webui/dist/
//	go build -tags embedui ./cmd/kudeta
func (s *Server) webuiHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Frontend is not embedded in this binary (use next dev for development; build with -tags embedui for release)", http.StatusNotFound)
	})
}
