// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/itskaism/kudeta/db"
)

// maxChatUpload bounds one multipart upload request.
const maxChatUpload = 128 << 20

// safeChatID keeps the {id} segment traversal-free: task ids are numeric and
// session/draft ids are restricted to a filename-safe alphabet.
var safeChatID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// chatAttachment is the client- and agent-facing view of one stored file. Path
// is relative to the chat working directory (the agent's CWD), Name/Size feed
// the attachment card, and Abs is used by pre-task staging.
type chatAttachment struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	Abs  string `json:"abs,omitempty"`
}

// chatUpload stores uploads beside the target chat's working directory:
//
//	task    → <workDir>/tasks/<id>/uploads/
//	session → <workDir>/sessions/<id>/uploads/
//	staging → <workDir>/drafts/<id>/uploads/
//
// Files are not sent to the model; the agent reads them through its tools.
func (s *Server) chatUpload(w http.ResponseWriter, r *http.Request) {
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
	if taskScoped {
		t := s.m.ResolveTask(id)
		if t == nil {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		id = t.ID
		if !s.engine.beginTaskOperation(id) {
			writeErr(w, http.StatusConflict, errChatUploadTaskDeleting)
			return
		}
		defer s.engine.decInflight(id)
	}
	dir := filepath.Join(s.m.dir, area, id, "uploads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, errChatUploadMkdir+err.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxChatUpload)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, errChatUploadParse+err.Error())
		return
	}
	headers := r.MultipartForm.File["file"]
	if len(headers) == 0 {
		writeErr(w, http.StatusBadRequest, errChatUploadNoFile)
		return
	}
	attachments := make([]chatAttachment, 0, len(headers))
	for _, header := range headers {
		name := filepath.Base(header.Filename)
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			continue
		}
		dest := uniqueUploadPath(dir, name)
		if err := saveUpload(header, dest); err != nil {
			writeErr(w, http.StatusInternalServerError, errChatUploadSaveFailed+err.Error())
			return
		}
		base := filepath.Base(dest)
		attachments = append(attachments, chatAttachment{
			Name: base, Path: "uploads/" + base, Size: header.Size, Abs: dest,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"attachments": attachments})
}

// uniqueUploadPath suffixes -1, -2, … before the extension so an upload never
// overwrites an earlier file with the same name.
func uniqueUploadPath(dir, name string) string {
	direct := filepath.Join(dir, name)
	if _, err := os.Stat(direct); os.IsNotExist(err) {
		return direct
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 1; ; n++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, n, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func isImageAttachmentPath(p string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(p))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

// composeAgentMessage adds the workspace-relative attachment manifest so agents
// can inspect uploaded images via inspect_image and text/log files via Read.
func composeAgentMessage(message string, attachments []chatAttachment, baseDir string) string {
	if len(attachments) == 0 {
		return message
	}
	var body strings.Builder
	body.WriteString(message)
	body.WriteString("\n\n[User-uploaded attachments] (workspace-relative paths; call inspect_image for PNG/JPEG/WebP/GIF images and Read for text/log files):")
	for _, attachment := range attachments {
		displayPath := strings.TrimSpace(attachment.Path)
		if displayPath == "" && strings.TrimSpace(attachment.Name) != "" {
			displayPath = "uploads/" + filepath.Base(attachment.Name)
		}
		if baseDir != "" && filepath.IsAbs(displayPath) {
			if rel, err := filepath.Rel(baseDir, displayPath); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				displayPath = rel
			}
		}
		displayPath = filepath.ToSlash(filepath.Clean(displayPath))
		hint := ""
		if isImageAttachmentPath(displayPath) {
			hint = " [image: use inspect_image]"
		}
		fmt.Fprintf(&body, "\n- %s (%s)%s", displayPath, humanBytes(attachment.Size), hint)
	}
	return body.String()
}

// userActivityWithAttachments stores attachment cards as structured detail;
// text remains the summary so history previews stay readable.
func userActivityWithAttachments(worker, text string, attachments []chatAttachment) db.Activity {
	activity := db.Activity{Worker: worker, Kind: "user", Summary: text}
	if len(attachments) > 0 {
		blob, _ := json.Marshal(map[string]any{"text": text, "attachments": attachments})
		activity.Detail = string(blob)
	}
	return activity
}

func humanBytes(size int64) string {
	switch {
	case size >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(size)/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(size)/(1<<10))
	default:
		return fmt.Sprintf("%d B", size)
	}
}
