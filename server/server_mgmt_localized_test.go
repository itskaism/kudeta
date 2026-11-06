// SPDX-License-Identifier: AGPL-3.0-or-later
// Localization and contract guards for the management API responses.

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestServerMgmtConstantsLocalized pins every user-facing error and response
// literal lifted from server_mgmt.go as Korean (Hangul present, no Chinese Han).
// Reverting one to Chinese makes assertKoreanError fail on the Han ideograph.
func TestServerMgmtConstantsLocalized(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		cases := map[string]string{
			"errMgmtPGUnavailable":      errMgmtPGUnavailable,
			"errMgmtTaskIDInvalid":      errMgmtTaskIDInvalid,
			"errMgmtTaskDeleting":       errMgmtTaskDeleting,
			"errMgmtTaskHasAgents":      errMgmtTaskHasAgents,
			"errMgmtAgentKeyFormat":     errMgmtAgentKeyFormat,
			"errMgmtNameEmpty":          errMgmtNameEmpty,
			"errMgmtAgentKeyExists":     errMgmtAgentKeyExists,
			"errMgmtBuiltinNoEditMeta":  errMgmtBuiltinNoEditMeta,
			"errMgmtBuiltinNoDelete":    errMgmtBuiltinNoDelete,
			"errMgmtLLMProfileIDFormat": errMgmtLLMProfileIDFormat,
			"errMgmtLLMProfileInvalid":  errMgmtLLMProfileInvalid,
			"errMgmtNoBuiltinPrompt":    errMgmtNoBuiltinPrompt,
			"errMgmtToolNotFound":       errMgmtToolNotFound,
			"errMgmtNotBuiltinTool":     errMgmtNotBuiltinTool,
			"errMgmtMCPNotFound":        errMgmtMCPNotFound,
			"errMgmtToolDiscoverFail":   errMgmtToolDiscoverFail,
			"errMgmtSkillNameInvalid":   errMgmtSkillNameInvalid,
			"errMgmtSkillNoFile":        errMgmtSkillNoFile,
			"errMgmtSkillNoMDInZip":     errMgmtSkillNoMDInZip,
			"errMgmtSkillReadMDFail":    errMgmtSkillReadMDFail,
			"errMgmtSkillNamePre":       errMgmtSkillNamePre,
			"errMgmtSkillNamePost":      errMgmtSkillNamePost,
			"errMgmtSkillExistsPre":     errMgmtSkillExistsPre,
			"errMgmtSkillExistsPost":    errMgmtSkillExistsPost,
			"errMgmtSkillZipBadPath":    errMgmtSkillZipBadPath,
			"errMgmtSkillZipTooMany":    errMgmtSkillZipTooMany,
			"errMgmtSkillFileTooLarge":  errMgmtSkillFileTooLarge,
			"errMgmtSkillZipTooLarge":   errMgmtSkillZipTooLarge,
			"errMgmtSkillNoMDAfter":     errMgmtSkillNoMDAfter,
			"errMgmtSkillInstallFail":   errMgmtSkillInstallFail,
			"errMgmtLLMActiveDelete":    errMgmtLLMActiveDelete,
			"errMgmtLLMRefChanged":      errMgmtLLMRefChanged,
			"errMgmtLLMRefTimeout":      errMgmtLLMRefTimeout,
			"errMgmtNoAPIKey":           errMgmtNoAPIKey,
			"errMgmtBuildReqFail":       errMgmtBuildReqFail,
			"errMgmtReqFail":            errMgmtReqFail,
			"errMgmtParseRespFail":      errMgmtParseRespFail,
			"errMgmtNoModelList":        errMgmtNoModelList,
			"errMgmtTmplSyntax":         errMgmtTmplSyntax,
			"errMgmtTmplVarPre":         errMgmtTmplVarPre,
			"errMgmtTmplVarPost":        errMgmtTmplVarPost,
		}
		for label, msg := range cases {
			assertKoreanError(t, label, msg)
		}
	})

	t.Run("formatted", func(t *testing.T) {
		// Format strings are checked through real formatting (Korean + verbs kept).
		assertKoreanError(t, "errMgmtAPIReturned", fmt.Sprintf(errMgmtAPIReturned, 404, "detail"))
	})
}

// TestServerMgmtAPIReturnedFormat guards that the model-list probe format keeps
// its status-code and body placeholders; a wrong verb would silently drop them.
func TestServerMgmtAPIReturnedFormat(t *testing.T) {
	msg := fmt.Sprintf(errMgmtAPIReturned, 404, "boom-body")
	assertKoreanError(t, "errMgmtAPIReturned", msg)
	if !strings.Contains(msg, "404") || !strings.Contains(msg, "boom-body") {
		t.Fatalf("형식 문자열이 상태 코드와 본문을 보존해야 합니다: %q", msg)
	}
}

// TestServerMgmtSkillExistsSentinel guards a cross-stack contract: the
// duplicate-skill message must carry the "이미 존재" marker that
// web/src/app/(main)/system/skills/page.tsx greps to offer overwrite. Drift here
// silently disables the overwrite-confirm flow.
func TestServerMgmtSkillExistsSentinel(t *testing.T) {
	msg := errMgmtSkillExistsPre + "my-skill" + errMgmtSkillExistsPost
	assertKoreanError(t, "skillExists", msg)
	if !strings.Contains(msg, "이미 존재") {
		t.Fatalf("프론트 미러 마커 '이미 존재' 가 없습니다: %q", msg)
	}
	if !strings.Contains(msg, "my-skill") {
		t.Fatalf("스킬 이름이 메시지에 포함돼야 합니다: %q", msg)
	}
}

// TestServerMgmtPGGate503Localized drives the shared database gate that every
// management handler passes through: without a PostgreSQL handle, pg() answers
// 503 and returns nil, and that body must be Korean.
func TestServerMgmtPGGate503Localized(t *testing.T) {
	s := &Server{m: &Manager{}} // pg == nil
	rec := httptest.NewRecorder()
	if got := s.pg(rec); got != nil {
		t.Fatal("pg() 는 DB 핸들이 없으면 nil 을 반환해야 합니다")
	}
	if rec.Code != 503 {
		t.Fatalf("상태 코드 503 을 기대했으나 %d", rec.Code)
	}
	assertKoreanError(t, "pg.503", decodeErrorField(t, rec.Body.Bytes()))
}

// TestServerMgmtDeleteTaskBadIDLocalized reaches pgDeleteTask's first guard
// (non-numeric id → 400) with no database or engine.
func TestServerMgmtDeleteTaskBadIDLocalized(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodDelete, "/api/tasks/abc", nil)
	req.SetPathValue("id", "abc")
	rec := httptest.NewRecorder()
	s.pgDeleteTask(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("상태 코드 400 을 기대했으나 %d (본문 %s)", rec.Code, rec.Body.Bytes())
	}
	got := decodeErrorField(t, rec.Body.Bytes())
	assertKoreanError(t, "deleteTask.badID", got)
	if got != errMgmtTaskIDInvalid {
		t.Fatalf("errMgmtTaskIDInvalid 와 일치해야 합니다: %q", got)
	}
}

// TestServerMgmtListModelsNoKeyLocalized drives pgListModels with neither an api
// key nor a profile id, so it answers {"ok":false,"error":...} before the DB.
func TestServerMgmtListModelsNoKeyLocalized(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/llm/models", strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	s.pgListModels(rec, req)
	if rec.Code != 200 {
		t.Fatalf("상태 코드 200 을 기대했으나 %d", rec.Code)
	}
	got := decodeErrorField(t, rec.Body.Bytes())
	assertKoreanError(t, "listModels.noKey", got)
	if got != errMgmtNoAPIKey {
		t.Fatalf("errMgmtNoAPIKey 와 일치해야 합니다: %q", got)
	}
}

// TestServerMgmtValidateTemplateLocalized exercises the prompt-editor validator
// (pure, no DB): both the parse error and the disallowed-variable branch must
// answer in Korean.
func TestServerMgmtValidateTemplateLocalized(t *testing.T) {
	t.Run("syntax", func(t *testing.T) {
		msg := validateTemplate("{{", nil)
		if msg == "" {
			t.Fatal("깨진 템플릿은 오류 문구를 반환해야 합니다")
		}
		assertKoreanError(t, "validateTemplate.syntax", msg)
	})

	t.Run("unknownVar", func(t *testing.T) {
		msg := validateTemplate("{{.Bogus}}", nil)
		if msg == "" {
			t.Fatal("허용 목록에 없는 변수는 오류 문구를 반환해야 합니다")
		}
		assertKoreanError(t, "validateTemplate.var", msg)
		if !strings.Contains(msg, "Bogus") {
			t.Fatalf("변수 이름이 메시지에 포함돼야 합니다: %q", msg)
		}
	})
}

// TestServerMgmtGlobalPromptVarsLocalized pins the catalog help text rendered in
// the prompt editor's variable palette as Korean.
func TestServerMgmtGlobalPromptVarsLocalized(t *testing.T) {
	if len(globalPromptVars) == 0 {
		t.Fatal("globalPromptVars 가 비어 있습니다")
	}
	for _, v := range globalPromptVars {
		assertKoreanError(t, "globalPromptVar."+v.Name, v.Description)
	}
}
