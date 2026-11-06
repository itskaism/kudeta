// SPDX-License-Identifier: AGPL-3.0-or-later

package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// hashPath places a body under its shard directory. Hashes are lowercase
// SHA-256 hex, so the shard is the first byte in hex.
func hashPath(dir, hash string) (string, error) {
	if len(hash) != 64 || strings.ToLower(hash) != hash {
		return "", errors.New("invalid evidence hash")
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return "", errors.New("invalid evidence hash")
	}
	return filepath.Join(dir, "blobs", hash[:2], hash+".bin"), nil
}

// verifyFile re-reads a stored body and checks it against the address it was
// filed under. A successful verify leaves the file's offset irrelevant because
// callers open their own descriptor afterwards.
func verifyFile(path, hash string, length int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil {
		return err
	}
	if n != length || hex.EncodeToString(sum.Sum(nil)) != hash {
		return fmt.Errorf("evidence body verification failed: %s", hash)
	}
	return nil
}

// writeBody commits one body to the CAS. The final name appears only after the
// bytes are durable; the caller's transaction decides whether the body ends up
// referenced. An existing identical body is re-verified and has its mtime
// bumped so a just-restored file keeps its GC grace.
func (s *Store) writeBody(r io.Reader, expectedLength int64, expectedHash string) (string, error) {
	staging := filepath.Join(s.Dir, ".staging")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(staging, "body-")
	if err != nil {
		return "", err
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name())
	}()

	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), r)
	if err != nil {
		return "", err
	}
	hash := hex.EncodeToString(sum.Sum(nil))
	if n != expectedLength {
		return "", fmt.Errorf("incomplete body: expected %d bytes, read %d bytes", expectedLength, n)
	}
	if expectedHash != "" && expectedHash != hash {
		return "", errors.New("original traffic body hash mismatch")
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}

	final, err := hashPath(s.Dir, hash)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(final); err == nil {
		if err := verifyFile(final, hash, n); err != nil {
			return "", err
		}
		now := time.Now()
		return hash, os.Chtimes(final, now, now)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return "", err
	}
	dir, err := os.Open(filepath.Dir(final))
	if err != nil {
		return "", err
	}
	defer dir.Close()
	return hash, dir.Sync()
}
