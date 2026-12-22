// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

const (
	// AutoCheckpointOrigin tags deterministic 0-token incomplete checkpoints
	// recorded by the platform when an intent exhausts without writing back.
	AutoCheckpointOrigin = "platform_auto_checkpoint"

	autoCheckpointMaxFiles = 10
	autoCheckpointMaxTools = 5
)

type runFileEntry struct {
	rel     string
	modTime time.Time
}

// collectRecentRunFiles lists up to limit newest regular non-hidden files in
// runDir (and cmd-output/) so a subsequent worker knows what artifacts remain.
func collectRecentRunFiles(runDir string, limit int) []string {
	if strings.TrimSpace(runDir) == "" || limit <= 0 {
		return nil
	}
	var found []runFileEntry
	scanDir := func(dir, prefix string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			name := ent.Name()
			if name == "" || strings.HasPrefix(name, ".") {
				continue
			}
			if ent.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if ent.IsDir() {
				continue
			}
			info, err := ent.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			rel := name
			if prefix != "" {
				rel = filepath.Join(prefix, name)
			}
			found = append(found, runFileEntry{rel: scrubRunSecrets(filepath.ToSlash(rel)), modTime: info.ModTime()})
		}
	}
	scanDir(runDir, "")
	scanDir(filepath.Join(runDir, "cmd-output"), "cmd-output")
	if len(found) == 0 {
		return nil
	}
	sort.Slice(found, func(i, j int) bool {
		if !found[i].modTime.Equal(found[j].modTime) {
			return found[i].modTime.After(found[j].modTime)
		}
		return found[i].rel < found[j].rel
	})
	if len(found) > limit {
		found = found[:limit]
	}
	out := make([]string, len(found))
	for i, f := range found {
		out[i] = f.rel
	}
	return out
}

func redactRecentTools(tools []string, limit int) []string {
	if len(tools) == 0 || limit <= 0 {
		return nil
	}
	if len(tools) > limit {
		tools = tools[len(tools)-limit:]
	}
	out := make([]string, 0, len(tools))
	for _, raw := range tools {
		s := strings.TrimSpace(scrubRunSecrets(raw))
		if s == "" {
			continue
		}
		if len(s) > 160 {
			s = s[:160] + "..."
		}
		out = append(out, s)
	}
	return out
}

// RecordExhaustedIntentCheckpoint writes a deterministic, zero-token incomplete
// fact when an intent ends exhausted without writing back a fact or finding.
// Prior automatic checkpoints on the same intent are dismissed so re-runs keep
// only the latest handoff. Returns (0, nil) if the worker neither ran tools nor
// left workspace files.
func RecordExhaustedIntentCheckpoint(ts *db.ExplorationStore, intentID int64, runDir, reason string, recentTools []string) (int64, error) {
	if ts == nil || intentID <= 0 {
		return 0, nil
	}
	files := collectRecentRunFiles(runDir, autoCheckpointMaxFiles)
	tools := redactRecentTools(recentTools, autoCheckpointMaxTools)
	if len(files) == 0 && len(tools) == 0 {
		return 0, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "exhausted"
	}

	// Dismiss any earlier automatic checkpoint yielded by this intent so only
	// the newest handoff remains active.
	if yieldedIDs, err := ts.FactsYielded(intentID); err == nil && len(yieldedIDs) > 0 {
		if existing, err := ts.NodesByIDs(yieldedIDs); err == nil {
			for _, child := range existing {
				if child != nil && child.Kind == db.KindFact && child.Origin == AutoCheckpointOrigin && child.State == "confirmed" {
					_ = ts.SetNodeState(child.ID, "dismissed")
				}
			}
		}
	}

	var detail strings.Builder
	fmt.Fprintf(&detail, "Intent #%d ended incomplete (%s) without writing back a fact or finding.\n", intentID, reason)
	if runDir != "" {
		fmt.Fprintf(&detail, "Workdir: %s\n", scrubRunSecrets(runDir))
	}
	if len(files) > 0 {
		fmt.Fprintf(&detail, "Recent files (%d): %s\n", len(files), strings.Join(files, ", "))
	}
	if len(tools) > 0 {
		fmt.Fprintf(&detail, "Last tool calls (%d):\n", len(tools))
		for _, tc := range tools {
			fmt.Fprintf(&detail, "- %s\n", tc)
		}
	}

	payload := map[string]any{
		"summary":      fmt.Sprintf("Incomplete automatic checkpoint for intent #%d (%s): %d file(s), %d recent tool call(s).", intentID, reason, len(files), len(tools)),
		"detail":       strings.TrimSpace(detail.String()),
		"confidence":   "inferred",
		"incomplete":   true,
		"stop_reason":  reason,
		"run_dir":      scrubRunSecrets(runDir),
		"files":        files,
		"recent_tools": tools,
	}
	id, err := ts.AddNode(db.KindFact, payload, 4, "confirmed", AutoCheckpointOrigin, nil)
	if err != nil {
		return 0, err
	}
	if err := ts.Link(intentID, db.RelYields, id); err != nil {
		return id, err
	}
	return id, nil
}
