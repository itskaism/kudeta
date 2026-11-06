// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func newTestServer(t *testing.T) (*Manager, *Server) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, &Server{m: m}
}

func TestCompanyScopeInputsDecodeBothForms(t *testing.T) {
	var inputs companyScopeInputs
	body := `["legacy.example",{"kind":"icp","value":"ICP-9"},{"kind":"keyword","value":"Acme"}]`
	if err := json.Unmarshal([]byte(body), &inputs); err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 3 {
		t.Fatalf("count=%d, want 3", len(inputs))
	}
	if inputs[0].Kind != "" || inputs[0].Value != "legacy.example" {
		t.Fatalf("legacy entry changed: %+v", inputs[0])
	}
	if inputs[1].Kind != "icp" || inputs[2].Kind != "keyword" {
		t.Fatalf("structured entries changed: %+v", inputs[1:])
	}

	var bad companyScopeInputs
	if err := json.Unmarshal([]byte(`[42]`), &bad); err == nil ||
		!strings.Contains(err.Error(), "scope[0] must be a string or {kind,value}") {
		t.Fatalf("bad entry error=%v", err)
	}
}

func TestCreateCompanyDuplicateKeepsExistingScope(t *testing.T) {
	m, s := newTestServer(t)
	stamp := time.Now().UnixNano()
	name := fmt.Sprintf("Strict Company %d", stamp)
	existing := fmt.Sprintf("existing-%d.example", stamp)

	id, _, _, _, _, err := m.pg.Companies().CreateCompanyWithScope(
		name, "", []db.ScopeInput{{Kind: "domain", Value: existing}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.Companies().DeleteCompany(id) })

	body, _ := json.Marshal(map[string]any{
		"name":  "  " + name + "  ",
		"scope": []map[string]string{{"kind": "domain", "value": fmt.Sprintf("new-%d.example", stamp)}},
	})
	rec := httptest.NewRecorder()
	s.createCompany(rec, httptest.NewRequest(http.MethodPost, "/api/companies", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	scope, err := m.pg.Companies().GetScope(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope) != 1 || scope[0].Domain != existing {
		t.Fatalf("scope changed: %+v", scope)
	}
}

func TestDeleteCompanySweepsLiveTaskDTO(t *testing.T) {
	m, s := newTestServer(t)
	companyID, _, err := m.pg.Companies().UpsertCompany(
		fmt.Sprintf("Delete Company %d", time.Now().UnixNano()), "")
	if err != nil {
		t.Fatal(err)
	}
	task, err := m.CreateTaskWithOptions("delete company task", "goal", db.TaskCreateOptions{
		CompanyIDs: []int64{companyID},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	req := httptest.NewRequest(http.MethodDelete, "/api/companies/x", bytes.NewBufferString(`{}`))
	req.SetPathValue("id", i64s(companyID))
	rec := httptest.NewRecorder()
	s.deleteCompany(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if dto := taskDTO(task, "created"); len(dto.CompanyIDs) != 0 {
		t.Fatalf("live DTO still names deleted company: %+v", dto.CompanyIDs)
	}
	stored, err := m.pg.GetTask(mustTaskID(t, task.ID))
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || len(stored.CompanyIDs) != 0 {
		t.Fatalf("stored task still names deleted company: %+v", stored)
	}
}

func TestCompanyScopeHTTPClassification(t *testing.T) {
	m, s := newTestServer(t)

	t.Run("missing-company", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/companies/999999999/scope",
			bytes.NewBufferString(`{"scope":[]}`))
		req.SetPathValue("id", "999999999")
		rec := httptest.NewRecorder()
		s.addCompanyScope(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rule-too-long", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{
			"name": fmt.Sprintf("Long Rule %d", time.Now().UnixNano()),
			"scope": []map[string]string{{
				"kind": "keyword", "value": strings.Repeat("k", db.MaxCompanyScopeRawRunes+1),
			}},
		})
		rec := httptest.NewRecorder()
		s.createCompany(rec, httptest.NewRequest(http.MethodPost, "/api/companies", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("many-rules", func(t *testing.T) {
		scope := make([]map[string]string, 300)
		stamp := time.Now().UnixNano()
		for i := range scope {
			scope[i] = map[string]string{"kind": "keyword", "value": fmt.Sprintf("many-%d-%d", stamp, i)}
		}
		body, _ := json.Marshal(map[string]any{"name": fmt.Sprintf("Many Rules %d", stamp), "scope": scope})
		rec := httptest.NewRecorder()
		s.createCompany(rec, httptest.NewRequest(http.MethodPost, "/api/companies", bytes.NewReader(body)))
		var created struct {
			ID    int64 `json:"id"`
			Added int   `json:"scope_added"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &created)
		t.Cleanup(func() {
			if created.ID > 0 {
				_ = m.pg.Companies().DeleteCompany(created.ID)
			}
		})
		if rec.Code != http.StatusCreated || created.Added != len(scope) {
			t.Fatalf("status=%d added=%d body=%s", rec.Code, created.Added, rec.Body.String())
		}
	})

	t.Run("body-too-large", func(t *testing.T) {
		body := `{"name":"` + strings.Repeat("b", maxCompanyMutationBodyBytes+1) + `"}`
		rec := httptest.NewRecorder()
		s.createCompany(rec, httptest.NewRequest(http.MethodPost, "/api/companies", strings.NewReader(body)))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestListAssetsErrorClassification(t *testing.T) {
	m, s := newTestServer(t)

	rec := httptest.NewRecorder()
	s.listAssets(rec, httptest.NewRequest(http.MethodGet, "/api/assets?dsl=(", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid DSL status=%d body=%s", rec.Code, rec.Body.String())
	}

	if err := m.pg.Close(); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.listAssets(rec, httptest.NewRequest(http.MethodGet, "/api/assets?type=root_domain", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("closed DB status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestDeleteCompanyBodyAndMissing(t *testing.T) {
	m, s := newTestServer(t)
	companyID, _, err := m.pg.Companies().UpsertCompany(
		fmt.Sprintf("Delete Body %d", time.Now().UnixNano()), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.Companies().DeleteCompany(companyID) })

	for _, body := range []string{`{"delete_assets":`, `{}{}`} {
		req := httptest.NewRequest(http.MethodDelete, "/api/companies/x", strings.NewReader(body))
		req.SetPathValue("id", i64s(companyID))
		rec := httptest.NewRecorder()
		s.deleteCompany(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%q status=%d response=%s", body, rec.Code, rec.Body.String())
		}
		if company, err := m.pg.Companies().GetCompany(companyID); err != nil || company == nil {
			t.Fatalf("company lost after bad body: company=%v err=%v", company, err)
		}
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/companies/x", nil)
	req.SetPathValue("id", "999999999")
	rec := httptest.NewRecorder()
	s.deleteCompany(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCompanyScopeSystemFailure(t *testing.T) {
	m, s := newTestServer(t)
	if err := m.pg.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/companies/1/scope", bytes.NewBufferString(`{"scope":[]}`))
	req.SetPathValue("id", "1")
	rec := httptest.NewRecorder()
	s.addCompanyScope(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
