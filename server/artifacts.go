// SPDX-License-Identifier: AGPL-3.0-or-later
// Paginated reader for spilled untrusted tool output artifacts written to a
// task workspace's .kudeta-artifacts directory.

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode/utf8"
)

const (
	taskArtifactDirName           = ".kudeta-artifacts"
	defaultArtifactSliceLimit     = 16384
	minArtifactSliceLimit         = 1024
	maxArtifactSliceLimit         = 65536
	maxArtifactFileBytes          = 50 << 20
	artifactReadChunkBytes        = 32 << 10
	maxArtifactSHA256CacheEntries = 256
)

type artifactSHA256Key struct {
	path            string
	size            int64
	modTimeUnixNano int64
}

type artifactSHA256Cache struct {
	mu       sync.Mutex
	entries  map[artifactSHA256Key]string
	ring     [maxArtifactSHA256CacheEntries]artifactSHA256Key
	next     int
	full     bool
	computes atomic.Int64
}

func (c *artifactSHA256Cache) get(k artifactSHA256Key) (string, bool) {
	c.mu.Lock()
	v, ok := c.entries[k]
	c.mu.Unlock()
	return v, ok
}

func (c *artifactSHA256Cache) put(k artifactSHA256Key, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[artifactSHA256Key]string, 64)
	}
	if _, exists := c.entries[k]; exists {
		c.entries[k] = v
		return
	}
	if c.full {
		delete(c.entries, c.ring[c.next])
	}
	c.ring[c.next] = k
	c.entries[k] = v
	c.next++
	if c.next >= maxArtifactSHA256CacheEntries {
		c.next = 0
		c.full = true
	}
}

func (c *artifactSHA256Cache) size() int {
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	return n
}

func (c *artifactSHA256Cache) reset() {
	c.mu.Lock()
	c.entries = nil
	c.ring = [maxArtifactSHA256CacheEntries]artifactSHA256Key{}
	c.next = 0
	c.full = false
	c.mu.Unlock()
	c.computes.Store(0)
}

var artifactHashCache artifactSHA256Cache

var (
	validArtifactName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}\.log$`)
	validIntentSubdir = regexp.MustCompile(`^i[0-9]+$`)

	errArtifactUnsafe     = errors.New("unsafe artifact path")
	errArtifactNotRegular = errors.New("artifact is not a regular file")
	errArtifactTooLarge   = errors.New("artifact exceeds 50 MiB limit")
)

type spilledArtifactSlice struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"next_offset"`
	HasMore    bool   `json:"has_more"`
	Content    string `json:"content"`
}

// registerArtifactRoutes mounts the task-scoped spilled artifact reader. Task
// ownership is enforced by the global authorization middleware on
// /api/tasks/{id}/.
func (s *Server) registerArtifactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/{id}/artifacts/{name}", s.readTaskArtifact)
}

func (s *Server) readTaskArtifact(w http.ResponseWriter, r *http.Request) {
	if s.m == nil {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if s.engine != nil && s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, errTaskBeingDeleted)
		return
	}
	if !safeChatID.MatchString(t.ID) {
		writeErr(w, http.StatusBadRequest, errChatUploadBadID)
		return
	}

	name := r.PathValue("name")
	if !validArtifactName.MatchString(name) {
		writeErr(w, http.StatusBadRequest, "invalid artifact name")
		return
	}

	var offset int64
	if rawOffset := strings.TrimSpace(r.URL.Query().Get("offset")); rawOffset != "" {
		parsed, err := strconv.ParseInt(rawOffset, 10, 64)
		if err != nil || parsed < 0 {
			writeErr(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = parsed
	}

	limit := defaultArtifactSliceLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			writeErr(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	if limit < minArtifactSliceLimit {
		limit = minArtifactSliceLimit
	}
	if limit > maxArtifactSliceLimit {
		limit = maxArtifactSliceLimit
	}

	f, fullPath, err := openTaskArtifact(s.m.dir, t.ID, name)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeErr(w, http.StatusNotFound, "artifact not found")
		case errors.Is(err, errArtifactUnsafe):
			writeErr(w, http.StatusForbidden, "symlink or unsafe artifact path rejected")
		case errors.Is(err, errArtifactNotRegular):
			writeErr(w, http.StatusForbidden, "artifact must be a regular file")
		case errors.Is(err, errArtifactTooLarge):
			writeErr(w, http.StatusRequestEntityTooLarge, errArtifactTooLarge.Error())
		default:
			writeErr(w, http.StatusInternalServerError, "failed to open artifact")
		}
		return
	}
	defer f.Close()

	slice, err := readArtifactSliceWithPath(f, fullPath, name, offset, limit)
	if err != nil {
		if errors.Is(err, errArtifactTooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, errArtifactTooLarge.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "failed to read artifact")
		return
	}

	writeJSON(w, http.StatusOK, slice)
}

// openTaskArtifact locates and opens a regular artifact file under
// <dataDir>/tasks/<taskID>/.kudeta-artifacts/<name> (main agent / planner) or
// <dataDir>/tasks/<taskID>/i<intentID>/.kudeta-artifacts/<name> (workers),
// refusing any symlink or non-regular file along the path.
func openTaskArtifact(dataDir, taskID, name string) (*os.File, string, error) {
	tasksDir := filepath.Join(dataDir, "tasks")
	if err := requireRealDir(tasksDir); err != nil {
		return nil, "", err
	}
	taskDir := filepath.Join(tasksDir, taskID)
	if err := requireRealDir(taskDir); err != nil {
		return nil, "", err
	}

	root, err := os.OpenRoot(taskDir)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()

	f, err := openArtifactInRoot(root, "", name)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return f, filepath.Join(taskDir, taskArtifactDirName, name), err
	}

	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return nil, "", os.ErrNotExist
	}
	var intentDirs []string
	for _, entry := range entries {
		if !validIntentSubdir.MatchString(entry.Name()) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		intentDirs = append(intentDirs, entry.Name())
	}
	sort.Strings(intentDirs)

	for _, sub := range intentDirs {
		f, err := openArtifactInRoot(root, sub, name)
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			return f, filepath.Join(taskDir, sub, taskArtifactDirName, name), err
		}
	}
	return nil, "", os.ErrNotExist
}

func requireRealDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errArtifactUnsafe
	}
	return nil
}

func openArtifactInRoot(root *os.Root, subDir, name string) (*os.File, error) {
	if subDir != "" {
		subInfo, err := root.Lstat(subDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, os.ErrNotExist
			}
			return nil, errArtifactUnsafe
		}
		if subInfo.Mode()&os.ModeSymlink != 0 || !subInfo.IsDir() {
			return nil, errArtifactUnsafe
		}
	}

	artDir := taskArtifactDirName
	if subDir != "" {
		artDir = filepath.Join(subDir, taskArtifactDirName)
	}
	dirInfo, err := root.Lstat(artDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, errArtifactUnsafe
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, errArtifactUnsafe
	}

	relFile := filepath.Join(artDir, name)
	f, err := root.OpenFile(relFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, errArtifactUnsafe
		}
		return nil, errArtifactUnsafe
	}

	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, errArtifactNotRegular
	}
	if st.Size() > maxArtifactFileBytes {
		_ = f.Close()
		return nil, errArtifactTooLarge
	}
	return f, nil
}

func readArtifactSlice(f *os.File, name string, offset int64, limit int) (spilledArtifactSlice, error) {
	return readArtifactSliceWithPath(f, f.Name(), name, offset, limit)
}

func readArtifactSliceWithPath(f *os.File, cachePath, name string, offset int64, limit int) (spilledArtifactSlice, error) {
	st, err := f.Stat()
	if err != nil {
		return spilledArtifactSlice{}, err
	}
	if !st.Mode().IsRegular() {
		return spilledArtifactSlice{}, errArtifactNotRegular
	}
	size := st.Size()
	if size > maxArtifactFileBytes {
		return spilledArtifactSlice{}, errArtifactTooLarge
	}

	cacheKey := artifactSHA256Key{
		path:            cachePath,
		size:            size,
		modTimeUnixNano: st.ModTime().UnixNano(),
	}

	var (
		digest    string
		totalRead int64
		sliceBuf  []byte
	)

	if cached, ok := artifactHashCache.get(cacheKey); ok {
		digest = cached
		totalRead = size
		if offset < size && limit > 0 {
			readLen := min(int64(limit), size-offset)
			sr := io.NewSectionReader(f, offset, readLen)
			buf := make([]byte, readLen)
			n, readErr := io.ReadFull(sr, buf)
			if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
				return spilledArtifactSlice{}, readErr
			}
			sliceBuf = buf[:n]
		}
	} else {
		artifactHashCache.computes.Add(1)
		hasher := sha256.New()
		sr := io.NewSectionReader(f, 0, maxArtifactFileBytes+1)
		buf := make([]byte, artifactReadChunkBytes)

		endTarget := offset + int64(limit)
		if offset < size && limit > 0 {
			sliceBuf = make([]byte, 0, min(int64(limit), size-offset))
		}

		for {
			n, readErr := sr.Read(buf)
			if n > 0 {
				chunkStart := totalRead
				chunkEnd := totalRead + int64(n)
				if chunkEnd > maxArtifactFileBytes {
					return spilledArtifactSlice{}, errArtifactTooLarge
				}
				_, _ = hasher.Write(buf[:n])
				if chunkEnd > offset && chunkStart < endTarget {
					lo := max(offset, chunkStart) - chunkStart
					hi := min(endTarget, chunkEnd) - chunkStart
					sliceBuf = append(sliceBuf, buf[lo:hi]...)
				}
				totalRead = chunkEnd
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return spilledArtifactSlice{}, readErr
			}
		}
		digest = hex.EncodeToString(hasher.Sum(nil))
		if totalRead == size {
			artifactHashCache.put(cacheKey, digest)
		}
	}

	var nextOffset int64
	var hasMore bool
	if offset >= totalRead {
		sliceBuf = sliceBuf[:0]
		nextOffset = totalRead
		hasMore = false
	} else {
		if offset+int64(len(sliceBuf)) < totalRead {
			sliceBuf = trimIncompleteTrailingUTF8(sliceBuf)
		}
		nextOffset = offset + int64(len(sliceBuf))
		hasMore = nextOffset < totalRead
	}

	content := string(sliceBuf)
	if !utf8.ValidString(content) {
		content = strings.ToValidUTF8(content, "\uFFFD")
	}

	return spilledArtifactSlice{
		Name:       name,
		Path:       taskArtifactDirName + "/" + name,
		SizeBytes:  totalRead,
		SHA256:     digest,
		Offset:     offset,
		NextOffset: nextOffset,
		HasMore:    hasMore,
		Content:    content,
	}, nil
}

// trimIncompleteTrailingUTF8 removes an incomplete trailing multi-byte UTF-8
// sequence at the end of a non-EOF slice so pagination resumes on a clean rune
// boundary without dropping or corrupting characters.
func trimIncompleteTrailingUTF8(b []byte) []byte {
	n := len(b)
	if n == 0 {
		return b
	}
	scanStart := n - utf8.UTFMax
	if scanStart < 0 {
		scanStart = 0
	}
	for i := n - 1; i >= scanStart; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:]) {
				return b
			}
			return b[:i]
		}
	}
	return b
}
