// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerMgmtListModelsIncludesUpstreamFailureDetails(t *testing.T) {
	const upstreamBody = "boom-body"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, upstreamBody, http.StatusNotFound)
	}))
	defer upstream.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/llm/models",
		strings.NewReader(fmt.Sprintf(`{"provider":"openai","base_url":%q,"api_key":"test-key"}`, upstream.URL)))
	rec := httptest.NewRecorder()
	(&Server{}).pgListModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.Bytes())
	}
	var response struct {
		OK    *bool   `json:"ok"`
		Error *string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v (body %s)", err, rec.Body.Bytes())
	}
	if response.OK == nil || *response.OK || response.Error == nil {
		t.Fatalf("expected a failed model-list response: %s", rec.Body.Bytes())
	}
	if !strings.Contains(*response.Error, fmt.Sprint(http.StatusNotFound)) || !strings.Contains(*response.Error, upstreamBody) {
		t.Fatalf("upstream status or body missing from error: %q", *response.Error)
	}
}

// TestServerMgmtSkillExistsSentinel guards a cross-stack contract: the
// duplicate-skill message must carry the "already exists" marker that
// web/src/app/(main)/system/skills/page.tsx greps to offer overwrite. Drift here
// silently disables the overwrite-confirm flow.
func TestServerMgmtSkillExistsSentinel(t *testing.T) {
	dir := t.TempDir()
	data := buildZip(t, zipFile{name: "my-skill/SKILL.md", body: "---\nname: my-skill\n---\n"})
	rec, _ := uploadZip(t, dir, "my-skill.zip", data)
	if rec.Code != http.StatusCreated {
		t.Fatalf("initial upload status = %d (body %s)", rec.Code, rec.Body.Bytes())
	}
	rec, _ = uploadZip(t, dir, "my-skill.zip", data)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate upload status = %d, want 409 (body %s)", rec.Code, rec.Body.Bytes())
	}
	msg := decodeErrorField(t, rec.Body.Bytes())
	if !strings.Contains(msg, "already exists") {
		t.Fatalf("frontend mirror marker 'already exists' is missing: %q", msg)
	}
	if !strings.Contains(msg, "my-skill") {
		t.Fatalf("the skill name must appear in the message: %q", msg)
	}
}

func TestServerMgmtPGGateUnavailable(t *testing.T) {
	s := &Server{m: &Manager{}} // pg == nil
	rec := httptest.NewRecorder()
	if got := s.pg(rec); got != nil {
		t.Fatal("pg() must return nil without a DB handle")
	}
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	decodeErrorField(t, rec.Body.Bytes())
}

func TestServerMgmtDeleteTaskRejectsInvalidID(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodDelete, "/api/tasks/abc", nil)
	req.SetPathValue("id", "abc")
	rec := httptest.NewRecorder()
	s.pgDeleteTask(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.Bytes())
	}
	decodeErrorField(t, rec.Body.Bytes())
}

func TestServerMgmtListModelsRequiresKey(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/llm/models", strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	s.pgListModels(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var response struct {
		OK    *bool   `json:"ok"`
		Error *string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v (body %s)", err, rec.Body.Bytes())
	}
	if response.OK == nil || *response.OK || response.Error == nil {
		t.Fatalf("expected a failed model-list response: %s", rec.Body.Bytes())
	}
}

func TestServerMgmtValidateTemplateRejectsInvalidInput(t *testing.T) {
	t.Run("syntax", func(t *testing.T) {
		msg := validateTemplate("{{", nil)
		if msg == "" {
			t.Fatal("a broken template must return an error message")
		}
	})

	t.Run("unknownVar", func(t *testing.T) {
		msg := validateTemplate("{{.Bogus}}", nil)
		if !strings.Contains(msg, "Bogus") {
			t.Fatalf("the variable name must appear in the message: %q", msg)
		}
	})
}
