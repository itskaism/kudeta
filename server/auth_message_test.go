// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequireAuthStatus(t *testing.T) {
	s := &Server{jwtKey: []byte(strings.Repeat("k", 32))}
	h := s.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for name, bearer := range map[string]string{
		"missing token": "",
		"invalid token": "Bearer not-a-valid-token",
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
			if bearer != "" {
				r.Header.Set("Authorization", bearer)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
		})
	}
}
