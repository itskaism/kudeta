// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// Workspace file manager. Everything is confined to the shared work dir
// (s.m.dir); every route is mounted behind requireAuth.

const (
	maxWorkspaceRead   = 2 << 20
	maxWorkspaceUpload = 512 << 20
	errWsForbiddenPath = "Access to this path is forbidden"
)

// wsProtectedRootEntries are root-level control-plane secrets and internal
// state that must never be listed, read, modified, or deleted via /api/workspace/*.
var wsProtectedRootEntries = map[string]bool{
	"secret.key":     true,
	"jwt.key":        true,
	".env":           true,
	"kudeta.db":      true,
	"kudeta.db-wal":  true,
	"kudeta.db-shm":  true,
	"traffic.db":     true,
	"traffic.db-wal": true,
	"traffic.db-shm": true,
	"config.json":    true,
	".opsec":         true,
	".run":           true,
	"_blobs":         true,
}

func (s *Server) wsBase() (string, error) {
	base := filepath.Clean(s.m.dir)
	if real, err := filepath.EvalSymlinks(base); err == nil {
		return filepath.Clean(real), nil
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func wsWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func wsIsProtected(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	first := strings.SplitN(rel, string(filepath.Separator), 2)[0]
	return wsProtectedRootEntries[first]
}

// wsResolve maps a user path into the canonical work dir, rejecting traversal
// segments, protected root control-plane entries, escaping symlinks, and
// dangling symlinks.
func (s *Server) wsResolve(rel string) (string, int, string) {
	realBase, err := s.wsBase()
	if err != nil {
		return "", http.StatusInternalServerError, err.Error()
	}
	raw := strings.TrimSpace(rel)
	if strings.ContainsRune(raw, 0) || strings.ContainsRune(raw, '\\') {
		return "", http.StatusBadRequest, errWsIllegalPath
	}
	trimmed := strings.TrimLeft(raw, "/")
	if trimmed == "" || trimmed == "." {
		return realBase, 0, ""
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", http.StatusBadRequest, errWsIllegalPath
		}
	}
	candidate := filepath.Clean(filepath.Join(realBase, trimmed))
	if !wsWithin(realBase, candidate) {
		return "", http.StatusBadRequest, errWsIllegalPath
	}
	if wsIsProtected(realBase, candidate) {
		return "", http.StatusForbidden, errWsForbiddenPath
	}

	// Fast path for existing paths: follow all symlinks and verify containment.
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		resolved = filepath.Clean(resolved)
		if !wsWithin(realBase, resolved) || wsIsProtected(realBase, resolved) {
			return "", http.StatusForbidden, errWsForbiddenPath
		}
		return resolved, 0, ""
	}

	// Walk up to the longest existing ancestor, rejecting any dangling or
	// unresolvable symlink encountered along the way.
	cur := candidate
	var tail []string
	for {
		if cur == realBase {
			resolved := realBase
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			resolved = filepath.Clean(resolved)
			if !wsWithin(realBase, resolved) || wsIsProtected(realBase, resolved) {
				return "", http.StatusForbidden, errWsForbiddenPath
			}
			return resolved, 0, ""
		}
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			resolved = filepath.Clean(resolved)
			if !wsWithin(realBase, resolved) || wsIsProtected(realBase, resolved) {
				return "", http.StatusForbidden, errWsForbiddenPath
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			resolved = filepath.Clean(resolved)
			if !wsWithin(realBase, resolved) || wsIsProtected(realBase, resolved) {
				return "", http.StatusForbidden, errWsForbiddenPath
			}
			return resolved, 0, ""
		}
		fi, lerr := os.Lstat(cur)
		if lerr == nil {
			// cur exists (for example, a dangling symlink or symlink loop) yet
			// EvalSymlinks failed; refuse to operate on or through it.
			_ = fi
			return "", http.StatusForbidden, errWsForbiddenPath
		}
		if !errors.Is(lerr, os.ErrNotExist) {
			return "", http.StatusForbidden, errWsForbiddenPath
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", http.StatusForbidden, errWsForbiddenPath
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func (s *Server) wsRel(abs string) string {
	base, err := s.wsBase()
	if err != nil {
		base = filepath.Clean(s.m.dir)
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

type wsEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

func (s *Server) wsList(w http.ResponseWriter, r *http.Request) {
	abs, code, msg := s.wsResolve(r.URL.Query().Get("path"))
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	fi, err := os.Stat(abs)
	if err != nil {
		writeErr(w, 404, errWsPathNotFound)
		return
	}
	if !fi.IsDir() {
		writeErr(w, 400, errWsNotDir)
		return
	}
	ents, err := os.ReadDir(abs)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	realBase, err := s.wsBase()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]wsEntry, 0, len(ents))
	for _, e := range ents {
		child := filepath.Join(abs, e.Name())
		if wsIsProtected(realBase, child) {
			continue
		}
		isDir := e.IsDir()
		var info os.FileInfo
		if e.Type()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(child)
			if err != nil {
				continue
			}
			resolved = filepath.Clean(resolved)
			if !wsWithin(realBase, resolved) || wsIsProtected(realBase, resolved) {
				continue
			}
			info, err = os.Stat(resolved)
			if err != nil {
				continue
			}
			isDir = info.IsDir()
		} else {
			info, err = e.Info()
			if err != nil {
				continue
			}
		}
		out = append(out, wsEntry{
			Name:  e.Name(),
			Path:  s.wsRel(child),
			Dir:   isDir,
			Size:  info.Size(),
			MTime: info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	writeJSON(w, 200, map[string]any{"path": s.wsRel(abs), "entries": out})
}

// wsRead inlines text for viewing/editing; binary and oversized files report a
// flag without content so the client downloads them instead.
func (s *Server) wsRead(w http.ResponseWriter, r *http.Request) {
	abs, code, msg := s.wsResolve(r.URL.Query().Get("path"))
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	fi, err := os.Stat(abs)
	if err != nil {
		writeErr(w, 404, errWsFileNotFound)
		return
	}
	if fi.IsDir() {
		writeErr(w, 400, errWsIsDir)
		return
	}
	if fi.Size() > maxWorkspaceRead {
		writeJSON(w, 200, map[string]any{"path": s.wsRel(abs), "size": fi.Size(), "too_large": true, "binary": true})
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		writeJSON(w, 200, map[string]any{"path": s.wsRel(abs), "size": fi.Size(), "binary": true})
		return
	}
	writeJSON(w, 200, map[string]any{"path": s.wsRel(abs), "size": fi.Size(), "binary": false, "content": string(data)})
}

func (s *Server) wsWrite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	abs, code, msg := s.wsResolve(req.Path)
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	realBase, err := s.wsBase()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if abs == realBase {
		writeErr(w, 400, errWsIllegalPath)
		return
	}
	if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
		writeErr(w, 400, errWsTargetIsDir)
		return
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := os.WriteFile(abs, []byte(req.Content), 0o644); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": s.wsRel(abs)})
}

func (s *Server) wsMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	abs, code, msg := s.wsResolve(req.Path)
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	realBase, err := s.wsBase()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if abs == realBase {
		writeErr(w, 400, errWsIllegalPath)
		return
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": s.wsRel(abs)})
}

func (s *Server) wsDelete(w http.ResponseWriter, r *http.Request) {
	abs, code, msg := s.wsResolve(r.URL.Query().Get("path"))
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	realBase, err := s.wsBase()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if abs == realBase {
		writeErr(w, 400, errWsCannotDeleteRoot)
		return
	}
	if _, err := os.Stat(abs); err != nil {
		writeErr(w, 404, errWsPathNotFound)
		return
	}
	if err := os.RemoveAll(abs); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) wsDownload(w http.ResponseWriter, r *http.Request) {
	abs, code, msg := s.wsResolve(r.URL.Query().Get("path"))
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	fi, err := os.Stat(abs)
	if err != nil || fi.IsDir() {
		writeErr(w, 404, errWsFileNotFound)
		return
	}
	name := filepath.Base(abs)
	w.Header().Set("Content-Disposition", "attachment; filename=\""+sanitizeFilename(name)+"\"; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeFile(w, r, abs)
}

func (s *Server) wsUpload(w http.ResponseWriter, r *http.Request) {
	dirAbs, code, msg := s.wsResolve(r.URL.Query().Get("path"))
	if code != 0 {
		writeErr(w, code, msg)
		return
	}
	if fi, err := os.Stat(dirAbs); err != nil || !fi.IsDir() {
		writeErr(w, 400, errWsUploadDirMissing)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWorkspaceUpload)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeErr(w, 400, errWsUploadParse+err.Error())
		return
	}
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		writeErr(w, 400, errWsNoUploadFile)
		return
	}
	saved := 0
	for _, hdr := range files {
		name := filepath.Base(hdr.Filename)
		if name == "" || name == "." || name == ".." {
			continue
		}
		destAbs, code, msg := s.wsResolve(filepath.Join(s.wsRel(dirAbs), name))
		if code != 0 {
			writeErr(w, code, msg)
			return
		}
		if err := saveUpload(hdr, destAbs); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		saved++
	}
	writeJSON(w, 200, map[string]any{"uploaded": saved})
}

func saveUpload(hdr *multipart.FileHeader, dest string) error {
	src, err := hdr.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, src)
	return err
}

// sanitizeFilename removes characters unsafe inside a quoted filename token.
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\"", "")
	name = strings.ReplaceAll(name, "\\", "")
	name = strings.ReplaceAll(name, "\n", "")
	name = strings.ReplaceAll(name, "\r", "")
	return name
}
