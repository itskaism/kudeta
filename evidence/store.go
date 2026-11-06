// SPDX-License-Identifier: AGPL-3.0-or-later

// Package evidence keeps finding evidence after the traffic that produced it
// is deleted. Bodies live in a private content-addressed store; metadata and
// bindings live in PostgreSQL and are written in the same lock-scoped
// transaction that copies the bodies.
package evidence

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/traffic"
)

// Store is the evidence root. Dir is the private CAS directory.
type Store struct {
	DB       *db.DB
	Traffic  *traffic.Traffic
	Dir      string
	OnRecord func(context.Context, *db.RecordedFinding)
}

func New(pg *db.DB, tr *traffic.Traffic, dir string) *Store {
	return &Store{DB: pg, Traffic: tr, Dir: dir}
}

// StageFindingsExport pins the evidence state of every finding into the
// in-memory records and, on request, copies their bodies to dest before the
// caller starts writing an HTTP response. The caller removes dest.
func (s *Store) StageFindingsExport(ctx context.Context, findings []*db.DBFinding, dest string, copyBodies bool) error {
	return s.DB.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		var snapshots []db.TrafficEvidenceSnapshot
		for _, f := range findings {
			list, err := db.FindingTrafficTx(tx, f.ID)
			if err != nil {
				return err
			}
			f.TrafficBindings = list.Bindings
			f.TrafficCount = len(list.Bindings)
			f.EvidenceVersion = list.Version
			f.ReportEvidenceVersion = list.ReportVersion
			if err := tx.QueryRow(`SELECT report FROM findings WHERE id=$1`, f.ID).Scan(&f.Report); err != nil {
				return err
			}
			for _, b := range list.Bindings {
				snapshots = append(snapshots, b.Snapshot)
			}
		}
		if copyBodies {
			return s.copySnapshots(snapshots, dest)
		}
		return nil
	})
}

// prepare copies every referenced exchange before any row is written. The
// returned slice keeps the caller's ref order and pairs each copy with the ref
// that asked for it.
func (s *Store) prepare(ctx context.Context, refs []db.TrafficRef) ([]db.PreparedTrafficEvidence, error) {
	refs, err := db.NormalizeTrafficRefs(refs)
	if err != nil {
		return nil, err
	}
	out := make([]db.PreparedTrafficEvidence, 0, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	ids := make([]string, len(refs))
	byID := make(map[string]db.TrafficRef, len(refs))
	for i, ref := range refs {
		ids[i] = ref.TrafficID
		byID[ref.TrafficID] = ref
	}
	err = s.Traffic.ReadEvidence(ctx, ids, func(e traffic.EvidenceExchange) error {
		reqHash, err := s.writeBody(e.Request, e.ReqLen, e.ReqHash)
		if err != nil {
			return err
		}
		respHash, err := s.writeBody(e.Response, e.RespLen, e.RespHash)
		if err != nil {
			return err
		}
		snap := db.TrafficEvidenceSnapshot{
			SourceTrafficID: e.ID,
			CapturedAt:      e.TS,
			URL:             e.URL,
			Method:          e.Method,
			Status:          e.Status,
			ContentType:     e.ContentType,
			ReqHead:         e.ReqHead,
			RespHead:        e.RespHead,
			ReqHash:         reqHash,
			RespHash:        respHash,
			ReqLen:          e.ReqLen,
			RespLen:         e.RespLen,
		}
		snap = snap.Normalize()
		snap.ID = db.TrafficSnapshotID(snap)
		out = append(out, db.PreparedTrafficEvidence{Ref: byID[e.ID], Snapshot: snap})
		return nil
	})
	return out, err
}

// Record creates a finding and its first bindings atomically.
func (s *Store) Record(ctx context.Context, in db.RecordFindingInput, refs []db.TrafficRef) (out *db.RecordedFinding, err error) {
	err = s.DB.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		if err := db.LockTaskEvidenceTx(tx, in.TaskID); err != nil {
			return err
		}
		prepared, err := s.prepare(ctx, refs)
		if err != nil {
			return err
		}
		out, err = db.RecordFindingTx(ctx, tx, in, prepared)
		return err
	})
	if err == nil && s.OnRecord != nil {
		s.OnRecord(ctx, out)
	}
	return out, err
}

// Bind attaches further traffic to an existing finding. Already-bound traffic
// keeps its stored role, note and position.
func (s *Store) Bind(ctx context.Context, findingID int64, refs []db.TrafficRef) (out *db.FindingTraffic, err error) {
	err = s.DB.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		if err := db.LockFindingEvidenceTx(tx, findingID, nil); err != nil {
			return err
		}
		prepared, err := s.prepare(ctx, refs)
		if err != nil {
			return err
		}
		if err = db.AddFindingTrafficTx(tx, findingID, prepared); err != nil {
			return err
		}
		out, err = db.FindingTrafficTx(tx, findingID)
		return err
	})
	return out, err
}

// WithBinding resolves one binding and runs fn while the evidence lock is
// still held.
func (s *Store) WithBinding(ctx context.Context, findingID, bindingID int64, fn func(db.FindingTrafficBinding) error) error {
	return s.DB.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		list, err := db.FindingTrafficTx(tx, findingID)
		if err != nil {
			return err
		}
		for _, b := range list.Bindings {
			if b.ID == bindingID {
				return fn(b)
			}
		}
		return db.ErrEvidenceNotFound
	})
}

// Binding is the copy-out form of WithBinding. Its lock is released before it
// returns, so a caller streaming afterwards should use OpenBody separately:
// blobs are immutable and outlive their references by the GC grace period.
func (s *Store) Binding(ctx context.Context, findingID, bindingID int64) (db.FindingTrafficBinding, error) {
	var out db.FindingTrafficBinding
	err := s.WithBinding(ctx, findingID, bindingID, func(b db.FindingTrafficBinding) error {
		out = b
		return nil
	})
	return out, err
}

// OpenBody verifies and opens one side of a snapshot. It may run outside the
// evidence lock.
func (s *Store) OpenBody(snapshot db.TrafficEvidenceSnapshot, side string) (*os.File, int64, error) {
	var hash string
	var length int64
	switch side {
	case "request":
		hash, length = snapshot.ReqHash, snapshot.ReqLen
	case "response":
		hash, length = snapshot.RespHash, snapshot.RespLen
	default:
		return nil, 0, errors.New("side must be request or response")
	}
	path, err := hashPath(s.Dir, hash)
	if err != nil {
		return nil, 0, err
	}
	if err := verifyFile(path, hash, length); err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	return f, length, err
}

// CopySnapshots makes durable copies of the given bodies under dest.
func (s *Store) CopySnapshots(ctx context.Context, snapshots []db.TrafficEvidenceSnapshot, dest string) error {
	return s.DB.WithEvidenceTx(ctx, func(*sql.Tx) error {
		return s.copySnapshots(snapshots, dest)
	})
}

func (s *Store) copySnapshots(snapshots []db.TrafficEvidenceSnapshot, dest string) error {
	for _, snap := range snapshots {
		for _, side := range []string{"request", "response"} {
			if err := s.copySnapshot(snap, side, dest); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) copySnapshot(snap db.TrafficEvidenceSnapshot, side, dest string) error {
	src, length, err := s.OpenBody(snap, side)
	if err != nil {
		return err
	}
	defer src.Close()

	hash := snap.ReqHash
	if side == "response" {
		hash = snap.RespHash
	}
	target, err := hashPath(dest, hash)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return verifyFile(target, hash, length)
	}
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, src)
	syncErr := out.Sync()
	closeErr := out.Close()
	return errors.Join(copyErr, syncErr, closeErr)
}

func (s *Store) InstallSnapshots(ctx context.Context, snapshots []db.TrafficEvidenceSnapshot, source string) error {
	return s.WithInstalledSnapshots(ctx, snapshots, source, func() error { return nil })
}

// WithInstalledSnapshots copies a package's bodies into the live store and
// holds the evidence lock across restore, so GC cannot reap them before their
// metadata is committed. restore must not take another evidence lock.
func (s *Store) WithInstalledSnapshots(ctx context.Context, snapshots []db.TrafficEvidenceSnapshot, source string, restore func() error) error {
	return s.DB.WithEvidenceTx(ctx, func(*sql.Tx) error {
		for _, snap := range snapshots {
			if snap.ID != db.TrafficSnapshotID(snap) {
				return errors.New("archived evidence snapshot metadata hash mismatch")
			}
			for _, body := range [2]struct {
				hash   string
				length int64
			}{{snap.ReqHash, snap.ReqLen}, {snap.RespHash, snap.RespLen}} {
				if err := s.installBody(source, body.hash, body.length); err != nil {
					return err
				}
			}
		}
		return restore()
	})
}

func (s *Store) installBody(source, hash string, length int64) error {
	path, err := hashPath(source, hash)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = s.writeBody(f, length, hash)
	return err
}

// Collect stamps newly unreferenced snapshots, deletes rows past the grace
// period and removes files no remaining snapshot names. now drives both the
// row and file clocks.
func (s *Store) Collect(ctx context.Context, now time.Time) error {
	return s.DB.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE traffic_evidence_snapshots s SET unreferenced_at=$1
WHERE unreferenced_at IS NULL AND NOT EXISTS(SELECT 1 FROM finding_traffic_bindings b WHERE b.snapshot_id=s.id)`, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM traffic_evidence_snapshots s WHERE unreferenced_at<$1
AND NOT EXISTS(SELECT 1 FROM finding_traffic_bindings b WHERE b.snapshot_id=s.id)`, now.Add(-24*time.Hour)); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT req_hash FROM traffic_evidence_snapshots UNION SELECT resp_hash FROM traffic_evidence_snapshots`)
		if err != nil {
			return err
		}
		referenced := make(map[string]bool)
		for rows.Next() {
			var hash string
			if err := rows.Scan(&hash); err != nil {
				rows.Close()
				return err
			}
			referenced[hash] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, root := range []string{filepath.Join(s.Dir, "blobs"), filepath.Join(s.Dir, ".staging")} {
			err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
				if os.IsNotExist(walkErr) {
					return nil
				}
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				if referenced[strings.TrimSuffix(entry.Name(), ".bin")] {
					return nil
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if now.Sub(info.ModTime()) < 24*time.Hour {
					return nil
				}
				return os.Remove(path)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// RunGC runs Collect once an hour until ctx ends.
func (s *Store) RunGC(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := s.Collect(ctx, now); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[evidence] cleanup failed: %v", err)
			}
		}
	}
}
