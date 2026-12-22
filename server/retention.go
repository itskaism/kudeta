// SPDX-License-Identifier: AGPL-3.0-or-later
// Target rate-limit settings, retention GC and disk headroom reporting.

package server

import (
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/itskaism/kudeta/guard"
)

const (
	settingTargetRPS      = "target_rps"
	settingTargetBurst    = "target_burst"
	settingRetentionDays  = "retention_days"
	settingRetentionTasks = "retention_tasks"

	defaultRetentionDays = 30
	retentionInterval    = 24 * time.Hour
	lowDiskBytes         = int64(2 << 30) // warn below 2 GiB
)

// targetRateLimit reads the persisted limiter configuration. Missing values
// take the guard defaults; zero disables the limiter.
func (s *Server) targetRateLimit() (rps, burst float64) {
	rps, burst = guard.DefaultTargetRPS, guard.DefaultTargetBurst
	if v, ok, _ := s.m.pg.GetSetting(settingTargetRPS); ok {
		if n, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && n >= 0 {
			rps = n
		}
	}
	if v, ok, _ := s.m.pg.GetSetting(settingTargetBurst); ok {
		if n, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && n >= 0 {
			burst = n
		}
	}
	return rps, burst
}

// applyTargetRateLimit installs the process-wide limiter from settings.
func (s *Server) applyTargetRateLimit() {
	rps, burst := s.targetRateLimit()
	if rps <= 0 || burst <= 0 {
		guard.SetTargetLimiter(nil)
		return
	}
	guard.SetTargetLimiter(guard.NewTargetLimiter(rps, burst))
}

// retentionDays reports the file-retention window, 30 days when unset and zero
// when disabled.
func (s *Server) retentionDays() int {
	v, ok, _ := s.m.pg.GetSetting(settingRetentionDays)
	if !ok {
		return defaultRetentionDays
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return defaultRetentionDays
	}
	return n
}

// retentionTasks reports whether terminal task rows are deleted too. The setting
// defaults to off; both "true" and a non-zero number enable it.
func (s *Server) retentionTasks() bool {
	v, ok, _ := s.m.pg.GetSetting(settingRetentionTasks)
	if !ok {
		return false
	}
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil {
		return n != 0
	}
	return strings.EqualFold(v, "true")
}

// startRetentionWorker runs one sweep at startup and then daily until ctx ends.
func (s *Server) startRetentionWorker() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	ctx := s.ctx
	go func() {
		if err := s.runRetention(time.Now()); err != nil {
			log.Printf("[retention] sweep: %v", err)
		}
		ticker := time.NewTicker(retentionInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.runRetention(time.Now()); err != nil {
					log.Printf("[retention] sweep: %v", err)
				}
			}
		}
	}()
}

// runRetention removes expired terminal workspaces, queues expired cold archive
// packages for deletion and clears abandoned evidence staging files. now drives
// the cutoff so tests can age rows without sleeping.
func (s *Server) runRetention(now time.Time) error {
	s.retentionMu.Lock()
	defer s.retentionMu.Unlock()
	days := s.retentionDays()
	if days <= 0 {
		return nil
	}
	cutoff := now.AddDate(0, 0, -days)

	tasks, err := s.m.pg.TerminalTasksBefore(cutoff)
	if err != nil {
		return err
	}
	live := s.liveRetentionIDs()
	var (
		reclaimed int64
		skip      []int64
		removed   []int64
	)
	for _, task := range tasks {
		if live[task.ID] {
			skip = append(skip, task.ID)
			continue
		}
		id := strconv.FormatInt(task.ID, 10)
		bytes := taskFileBytes(s.m.dir, id, task.ExplorationID)
		if _, err := deleteTaskFiles(s.m.dir, id, task.ExplorationID); err != nil {
			log.Printf("[retention] task %d files: %v", task.ID, err)
			skip = append(skip, task.ID)
			continue
		}
		reclaimed += bytes
		removed = append(removed, task.ID)
	}
	if s.retentionTasks() {
		deleted, err := s.m.pg.DeleteTerminalTasksBefore(cutoff, skip)
		if err != nil {
			log.Printf("[retention] delete task rows: %v", err)
		}
		for _, task := range deleted {
			s.m.forgetTask(strconv.FormatInt(task.ID, 10), task.ID)
		}
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	archiveBytes := s.queueExpiredArchives(cutoff)
	evidenceBytes := pruneEvidenceStaging(filepath.Join(s.m.dir, "evidence", ".staging"), cutoff)

	var trafficDeleted int64
	if tr := s.m.Traffic(); tr != nil {
		n, err := tr.DeleteOlderThan(cutoff)
		if err != nil {
			log.Printf("[retention] prune traffic: %v", err)
		} else {
			trafficDeleted = n
		}
	}
	var llmRecordsDeleted int64
	if n, err := s.m.pg.DeleteLLMRecordsBefore(ctx, cutoff); err != nil {
		log.Printf("[retention] prune llm_records: %v", err)
	} else {
		llmRecordsDeleted = n
	}
	var serverLogsDeleted int64
	if n, err := s.m.pg.DeleteServerLogsBefore(ctx, cutoff); err != nil {
		log.Printf("[retention] prune server_logs: %v", err)
	} else {
		serverLogsDeleted = n
	}

	if reclaimed+archiveBytes+evidenceBytes > 0 || trafficDeleted+llmRecordsDeleted+serverLogsDeleted > 0 {
		log.Printf("[retention] reclaimed %d bytes (tasks=%d archives=%d evidence=%d traffic_rows=%d llm_records=%d server_logs=%d)",
			reclaimed+archiveBytes+evidenceBytes, len(removed), archiveBytes, evidenceBytes,
			trafficDeleted, llmRecordsDeleted, serverLogsDeleted)
	}
	return nil
}

// liveRetentionIDs protects non-terminal handles and tasks currently being
// deleted from a concurrent sweep.
func (s *Server) liveRetentionIDs() map[int64]bool {
	live := make(map[int64]bool)
	for _, task := range s.m.List() {
		if isTerminalStatus(task.lifecycleSnapshot().Status) {
			continue
		}
		if id, err := strconv.ParseInt(task.ID, 10, 64); err == nil {
			live[id] = true
		}
	}
	if s.engine != nil {
		for _, task := range s.m.List() {
			if s.engine.IsDeleting(task.ID) {
				if id, err := strconv.ParseInt(task.ID, 10, 64); err == nil {
					live[id] = true
				}
			}
		}
	}
	return live
}

// queueExpiredArchives hands ready packages past the cutoff to the existing
// archive delete worker, which removes both the file and its metadata row.
func (s *Server) queueExpiredArchives(cutoff time.Time) int64 {
	rows, err := s.m.pg.Query(`SELECT id, COALESCE(compressed_size, 0)
FROM task_archives
WHERE state='ready' AND archived_at IS NOT NULL AND archived_at < $1`, cutoff)
	if err != nil {
		log.Printf("[retention] list archives: %v", err)
		return 0
	}
	defer rows.Close()
	var reclaimed int64
	for rows.Next() {
		var id, size int64
		if err := rows.Scan(&id, &size); err != nil {
			log.Printf("[retention] scan archive: %v", err)
			continue
		}
		if _, err := s.m.pg.QueueTaskArchiveDelete(id); err != nil {
			log.Printf("[retention] queue archive %d: %v", id, err)
			continue
		}
		reclaimed += size
	}
	if err := rows.Err(); err != nil {
		log.Printf("[retention] archives: %v", err)
	}
	return reclaimed
}

// taskFileBytes measures a task workspace and its exploration transcripts.
func taskFileBytes(dataDir, taskID string, explorationID int64) int64 {
	var total int64
	total += pathBytes(filepath.Join(dataDir, "tasks", taskID))
	transcripts := filepath.Join(dataDir, "transcripts")
	entries, err := os.ReadDir(transcripts)
	if err != nil {
		return total
	}
	prefix := "exp" + strconv.FormatInt(explorationID, 10) + "-"
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if entry.IsDir() {
			total += pathBytes(filepath.Join(transcripts, entry.Name()))
		} else if info, err := entry.Info(); err == nil {
			total += info.Size()
		}
	}
	return total
}

// pathBytes sums regular-file sizes below path. Unreadable entries count as
// zero rather than aborting a sweep.
func pathBytes(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, infoErr := entry.Info(); infoErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// pruneEvidenceStaging removes abandoned CAS staging files older than cutoff.
func pruneEvidenceStaging(dir string, cutoff time.Time) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var reclaimed int64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			continue
		}
		reclaimed += info.Size()
	}
	return reclaimed
}

// diskFreeBytes reports the space available to unprivileged users on the
// filesystem holding dir.
func diskFreeBytes(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}
