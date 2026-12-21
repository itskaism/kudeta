// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var blobHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// blobPath finds a stored blob. Current writes use one bucket level; blobs from
// before that change used two, so both are probed instead of migrated.
func (t *Traffic) blobPath(hash string) (string, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	// Pure hex is validated before any filesystem access, so a crafted hash cannot
	// escape the blob directory.
	if !blobHashRe.MatchString(hash) {
		return "", fmt.Errorf("invalid blob hash")
	}
	for _, candidate := range []string{
		filepath.Join(t.dir, "_blobs", "sha256", hash[:2], hash+".bin"),
		filepath.Join(t.dir, "_blobs", "sha256", hash[:2], hash[2:4], hash+".bin"),
	} {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("blob %s does not exist", hash)
}

// Blob opens a spilled body for streaming; the caller closes it.
func (t *Traffic) Blob(hash string) (*os.File, int64, error) {
	path, err := t.blobPath(hash)
	if err != nil {
		return nil, 0, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	st, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, 0, err
	}
	return file, st.Size(), nil
}

// BlobRange reads at most length bytes at offset and reports the blob size, so
// a large body can be paged without loading it whole.
func (t *Traffic) BlobRange(hash string, offset, length int64) (data []byte, total int64, err error) {
	file, size, err := t.Blob(hash)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	if offset < 0 {
		offset = 0
	}
	if offset >= size {
		return nil, size, nil
	}
	if length <= 0 || offset+length > size {
		length = size - offset
	}
	buf := make([]byte, length)
	n, err := file.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, size, err
	}
	return buf[:n], size, nil
}

// gcBlobs deletes blobs no remaining exchange references and removes emptied
// buckets. Live references are snapshotted under wmu, then the filesystem walk
// and unlinks run lock-free while honoring blobGCGrace so concurrent spill()
// writes are never unlinked before commit. Callers must not hold wmu.
func (t *Traffic) gcBlobs() error {
	t.Flush()
	refs, legacy, err := t.snapshotLiveBlobRefs()
	if err != nil {
		return err
	}
	if legacy > 0 {
		if err := t.legacyBlobRefs(refs); err != nil {
			return err
		}
	}

	cutoff := t.nowTime().Add(-t.blobGCGrace)
	root := filepath.Join(t.dir, "_blobs", "sha256")
	var buckets []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry == nil {
			return nil
		}
		if entry.IsDir() {
			if path != root {
				buckets = append(buckets, path)
			}
			return nil
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".bin") {
			return nil
		}
		if _, live := refs[strings.TrimSuffix(name, ".bin")]; live {
			return nil
		}
		if t.blobGCGrace > 0 {
			info, err := entry.Info()
			if err != nil || info.ModTime().After(cutoff) {
				return nil
			}
		}
		os.Remove(path)
		return nil
	}); err != nil {
		return err
	}
	// Deepest first, so a two-level bucket from the old layout collapses fully.
	// Remove fails harmlessly while a bucket still holds live blobs.
	sort.Slice(buckets, func(i, j int) bool { return len(buckets[i]) > len(buckets[j]) })
	for _, bucket := range buckets {
		os.Remove(bucket)
	}
	return nil
}

func (t *Traffic) snapshotLiveBlobRefs() (map[string]struct{}, int, error) {
	t.wmu.Lock()
	defer t.wmu.Unlock()

	refs := make(map[string]struct{})
	rows, err := t.db.Query(`SELECT DISTINCT hash FROM blob_refs`)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			rows.Close()
			return nil, 0, err
		}
		refs[hash] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var legacy int
	if err := t.db.QueryRow(`SELECT COUNT(*) FROM exchanges WHERE path<>''`).Scan(&legacy); err != nil {
		return nil, 0, err
	}
	return refs, legacy, nil
}

// legacyBlobRefs adds hashes that pre-SQLite .http files still point at, so the
// first collection after an upgrade cannot delete them.
func (t *Traffic) legacyBlobRefs(refs map[string]struct{}) error {
	pointer := regexp.MustCompile(`@blob sha256:([0-9a-f]{64})`)
	return filepath.WalkDir(t.dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry == nil {
			return nil // unreadable entries are skipped
		}
		if entry.IsDir() {
			if path != t.dir && strings.HasPrefix(entry.Name(), "_") {
				return filepath.SkipDir
			}
			return nil
		}
		if name := entry.Name(); name != "request.http" && name != "response.http" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for _, match := range pointer.FindAllSubmatch(raw, -1) {
			refs[string(match[1])] = struct{}{}
		}
		return nil
	})
}
