// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/evidence"
	"github.com/itskaism/kudeta/report"
)

// writeFindingsEvidenceZip streams the md-zip export: one Markdown report per
// finding plus every bound snapshot as manifest, HTTP message and raw bytes.
func writeFindingsEvidenceZip(out io.Writer, findings []*db.DBFinding, stage string, now time.Time) error {
	zw := zip.NewWriter(out)
	if err := writeFindingsZipEntries(zw, findings, stage, now); err != nil {
		zw.Close()
		return err
	}
	return zw.Close()
}

func writeFindingsZipEntries(zw *zip.Writer, findings []*db.DBFinding, stage string, now time.Time) error {
	// A private store (no DB, no recorder) only resolves snapshot paths, so the
	// evidence GC cannot remove a blob mid-export.
	store := evidence.New(nil, nil, stage)
	names := map[string]int{}
	for _, finding := range findings {
		base := report.FindingFilename(finding)
		name := base
		if n := names[base]; n > 0 {
			name = fmt.Sprintf("%s-%d.md", strings.TrimSuffix(base, ".md"), n+1)
		}
		names[base]++
		entry, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err = io.WriteString(entry, report.SingleFindingMarkdown(finding, now)); err != nil {
			return err
		}
		for _, binding := range finding.TrafficBindings {
			prefix := fmt.Sprintf("evidence/%d/%d/", finding.ID, binding.ID)
			entry, err := zw.Create(prefix + "manifest.json")
			if err != nil {
				return err
			}
			if err = json.NewEncoder(entry).Encode(binding); err != nil {
				return err
			}
			for _, side := range []string{"request", "response"} {
				if err := writeEvidenceSide(zw, store, binding, prefix, side); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// writeEvidenceSide emits the human-readable message and the untouched body for
// one side of a binding.
func writeEvidenceSide(zw *zip.Writer, store *evidence.Store, binding db.FindingTrafficBinding, prefix, side string) error {
	body, _, err := store.OpenBody(binding.Snapshot, side)
	if err != nil {
		return err
	}
	defer body.Close()

	head := binding.Snapshot.ReqHead
	if side == "response" {
		head = binding.Snapshot.RespHead
	}
	text, err := zw.Create(prefix + side + ".http")
	if err != nil {
		return err
	}
	if _, err = io.WriteString(text, strings.TrimRight(head, "\r\n")+"\n\n"); err != nil {
		return err
	}
	if _, err = io.Copy(text, body); err != nil {
		return err
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		return err
	}
	raw, err := zw.Create(prefix + side + ".bin")
	if err != nil {
		return err
	}
	_, err = io.Copy(raw, body)
	return err
}

// buildFindingsEvidenceZip writes the archive exclusively and validates every
// entry's CRC before the caller commits to an attachment response.
func buildFindingsEvidenceZip(path string, findings []*db.DBFinding, stage string, now time.Time) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	writeErr := writeFindingsEvidenceZip(file, findings, stage, now)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	archive, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	for _, entry := range archive.File {
		reader, err := entry.Open()
		if err != nil {
			return err
		}
		_, readErr := io.Copy(io.Discard, reader)
		if err := errors.Join(readErr, reader.Close()); err != nil {
			return err
		}
	}
	return nil
}
