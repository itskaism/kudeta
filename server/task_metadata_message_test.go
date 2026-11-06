// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Validation returns before Manager.UpdateTaskMetadata, so one task in the map
// suffices without a database.
func TestUpdateTaskMetadataResponses(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}}

	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/tasks/t1/metadata", strings.NewReader(body))
		req.SetPathValue("id", "t1")
		rec := httptest.NewRecorder()
		s.updateTaskMetadata(rec, req)
		return rec
	}

	cases := []struct {
		name   string
		body   string
		code   int
		detail string
	}{
		// Valid JSON above the 16 KiB cap; MaxBytesReader reports the overflow mid-read.
		{"request_too_large", `{"name":"` + strings.Repeat("a", maxTaskMetadataRequestSize+1024) + `"}`, http.StatusRequestEntityTooLarge, ""},
		// Omitting both name and pinned leaves nothing to patch.
		{"no_fields", `{}`, http.StatusBadRequest, ""},
		{"name_empty", `{"name":"  "}`, http.StatusBadRequest, ""},
		{"name_too_long", `{"name":"` + strings.Repeat("가", maxTaskNameRunes+1) + `"}`, http.StatusBadRequest, fmt.Sprint(maxTaskNameRunes)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := call(c.body)
			if rec.Code != c.code {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, c.code, rec.Body.String())
			}
			got := decodeErrorField(t, rec.Body.Bytes())
			if c.detail != "" && !strings.Contains(got, c.detail) {
				t.Fatalf("validation limit %q missing from error: %q", c.detail, got)
			}
		})
	}
}
