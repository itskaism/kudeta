// SPDX-License-Identifier: AGPL-3.0-or-later
// Authenticated reader for chat attachments stored by chatUpload. Serves safe
// raster images inline and forces every other content type to download as
// application/octet-stream under strict anti-XSS response headers.

package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxChatAttachmentServeBytes = 10 << 20

// registerChatAttachmentRoutes mounts the authenticated chat attachment reader.
// Task ownership and admin-only session/staging scoping are enforced by
// authorizeChatUpload in task_authorization.go.
func (s *Server) registerChatAttachmentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/chat/attachment", s.serveChatAttachment)
}

func (s *Server) serveChatAttachment(w http.ResponseWriter, r *http.Request) {
	var area string
	taskScoped := false
	switch r.URL.Query().Get("scope") {
	case "task":
		area, taskScoped = "tasks", true
	case "session":
		area = "sessions"
	case "staging":
		area = "drafts"
	default:
		writeErr(w, http.StatusBadRequest, errChatUploadScopeInvalid)
		return
	}

	id := r.URL.Query().Get("id")
	if !safeChatID.MatchString(id) {
		writeErr(w, http.StatusBadRequest, errChatUploadBadID)
		return
	}

	rawPath := r.URL.Query().Get("path")
	if !strings.HasPrefix(rawPath, "uploads/") || strings.Contains(rawPath, "..") {
		writeErr(w, http.StatusBadRequest, "invalid attachment path")
		return
	}
	base := strings.TrimPrefix(rawPath, "uploads/")
	if base == "" || base == "." || strings.ContainsAny(base, `/\`+"\x00") {
		writeErr(w, http.StatusBadRequest, "invalid attachment path")
		return
	}

	if s.m == nil {
		writeErr(w, http.StatusNotFound, "attachment not found")
		return
	}
	if taskScoped {
		t := s.m.ResolveTask(id)
		if t == nil {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		id = t.ID
		if !safeChatID.MatchString(id) {
			writeErr(w, http.StatusBadRequest, errChatUploadBadID)
			return
		}
		if s.engine != nil && s.engine.IsDeleting(id) {
			writeErr(w, http.StatusConflict, errChatUploadTaskDeleting)
			return
		}
	}

	file, err := openChatAttachmentFile(s.m.dir, area, id, base)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeErr(w, http.StatusNotFound, "attachment not found")
		case errors.Is(err, errArtifactUnsafe):
			writeErr(w, http.StatusForbidden, "symlink or unsafe attachment path rejected")
		case errors.Is(err, errArtifactNotRegular):
			writeErr(w, http.StatusForbidden, "attachment must be a regular file")
		case errors.Is(err, errAttachmentTooLarge):
			writeErr(w, http.StatusRequestEntityTooLarge, errAttachmentTooLarge.Error())
		default:
			writeErr(w, http.StatusInternalServerError, "failed to open attachment")
		}
		return
	}
	defer file.Close()

	var sniff [512]byte
	n, readErr := io.ReadFull(file, sniff[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		writeErr(w, http.StatusInternalServerError, "failed to read attachment")
		return
	}
	head := sniff[:n]
	mimeType := http.DetectContentType(head)

	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")

	switch mimeType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		w.Header().Set("Content-Type", mimeType)
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeDispositionFilename(base)))
	}

	w.WriteHeader(http.StatusOK)
	remaining := int64(maxChatAttachmentServeBytes) - int64(len(head))
	_, _ = io.Copy(w, io.MultiReader(bytes.NewReader(head), io.LimitReader(file, remaining)))
}

var errAttachmentTooLarge = errors.New("attachment exceeds 10 MiB limit")

func openChatAttachmentFile(dataDir, area, id, base string) (*os.File, error) {
	areaDir := filepath.Join(dataDir, area)
	if err := requireRealDir(areaDir); err != nil {
		return nil, err
	}
	ownerDir := filepath.Join(areaDir, id)
	if err := requireRealDir(ownerDir); err != nil {
		return nil, err
	}
	uploadsDir := filepath.Join(ownerDir, "uploads")
	if err := requireRealDir(uploadsDir); err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(uploadsDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	file, err := root.OpenFile(base, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, errArtifactUnsafe
		}
		return nil, errArtifactUnsafe
	}

	st, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		_ = file.Close()
		return nil, errArtifactNotRegular
	}
	if st.Size() > maxChatAttachmentServeBytes {
		_ = file.Close()
		return nil, errAttachmentTooLarge
	}
	return file, nil
}

func safeDispositionFilename(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case r == '"', r == '\\', r == '\r', r == '\n', r < 0x20, r == 0x7f:
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "attachment"
	}
	return out
}
