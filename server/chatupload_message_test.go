// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestChatUploadHandlerResponses(t *testing.T) {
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
		decodeErrorField(t, rec.Body.Bytes())
	})

	t.Run("bad-id", func(t *testing.T) {
		rec := post(&Server{}, "/api/chat/upload?scope=session&id=../evil", nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		decodeErrorField(t, rec.Body.Bytes())
	})

	t.Run("no-file", func(t *testing.T) {
		body, contentType := multipartWithoutFile()
		rec := post(&Server{m: &Manager{dir: t.TempDir()}}, "/api/chat/upload?scope=session&id=sess1", body, contentType)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		decodeErrorField(t, rec.Body.Bytes())
	})

	t.Run("task-deleting", func(t *testing.T) {
		s := &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: &Engine{}}
		s.engine.deleting.Store("t1", true)
		rec := post(s, "/api/chat/upload?scope=task&id=t1", nil, "")
		if rec.Code != http.StatusConflict {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		decodeErrorField(t, rec.Body.Bytes())
	})
}
