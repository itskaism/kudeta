// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Upload responses stay Korean, and the validation branches return before any
// manager work so a bare Server is enough to exercise them.

func TestChatUploadErrorConstantsLocalized(t *testing.T) {
	for label, message := range map[string]string{
		"scope_invalid": errChatUploadScopeInvalid,
		"bad_id":        errChatUploadBadID,
		"task_deleting": errChatUploadTaskDeleting,
		"mkdir":         errChatUploadMkdir,
		"parse":         errChatUploadParse,
		"no_file":       errChatUploadNoFile,
		"save_failed":   errChatUploadSaveFailed,
	} {
		assertKoreanError(t, label, message)
	}
}

func TestChatUploadHandlerResponsesLocalized(t *testing.T) {
	multipartWithoutFile := func() (*bytes.Buffer, string) {
		var buffer bytes.Buffer
		writer := multipart.NewWriter(&buffer)
		_ = writer.WriteField("unrelated", "value")
		_ = writer.Close()
		return &buffer, writer.FormDataContentType()
	}
	post := func(s *Server, url string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
		var req *http.Request
		if body == nil {
			req = httptest.NewRequest(http.MethodPost, url, nil)
		} else {
			req = httptest.NewRequest(http.MethodPost, url, body)
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		s.chatUpload(rec, req)
		return rec
	}

	t.Run("scope-invalid", func(t *testing.T) {
		rec := post(&Server{}, "/api/chat/upload?scope=bogus&id=x", nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		if got := decodeErrorField(t, rec.Body.Bytes()); got != errChatUploadScopeInvalid {
			t.Fatalf("error=%q want=%q", got, errChatUploadScopeInvalid)
		}
	})

	t.Run("bad-id", func(t *testing.T) {
		rec := post(&Server{}, "/api/chat/upload?scope=session&id=../evil", nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		if got := decodeErrorField(t, rec.Body.Bytes()); got != errChatUploadBadID {
			t.Fatalf("error=%q want=%q", got, errChatUploadBadID)
		}
	})

	t.Run("no-file", func(t *testing.T) {
		body, contentType := multipartWithoutFile()
		rec := post(&Server{m: &Manager{dir: t.TempDir()}}, "/api/chat/upload?scope=session&id=sess1", body, contentType)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		if got := decodeErrorField(t, rec.Body.Bytes()); got != errChatUploadNoFile {
			t.Fatalf("error=%q want=%q", got, errChatUploadNoFile)
		}
	})

	t.Run("task-deleting", func(t *testing.T) {
		s := &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: &Engine{}}
		s.engine.deleting.Store("t1", true)
		rec := post(s, "/api/chat/upload?scope=task&id=t1", nil, "")
		if rec.Code != http.StatusConflict {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		if got := decodeErrorField(t, rec.Body.Bytes()); got != errChatUploadTaskDeleting {
			t.Fatalf("error=%q want=%q", got, errChatUploadTaskDeleting)
		}
	})
}
