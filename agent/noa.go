// SPDX-License-Identifier: AGPL-3.0-or-later
// Optional noa context compression adapter.

package agent

import (
	"log"
	"path/filepath"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/noaadapter"
)

// noaWarn tags noa diagnostics with the session and sends them to the package
// logger (agents have no per-instance logger).
func noaWarn(session string) func(string) {
	return func(msg string) { log.Printf("[noa] %s: %s", session, msg) }
}

// noa replaces the built-in context manager with model-driven compression when
// the experimental platform toggle is on. Only noaadapter.Enable attaches it;
// not calling it means off. The resolver is evaluated per run, so flipping the
// toggle affects later runs without rebuilding agents.

// enableNoa wires noa into opts when enabled reports true. Compression originals
// go under <workDir>/noa/<sessionID>, using the shared work root for every agent
// kind. Integration errors never abort a task: they warn and keep the built-in
// compaction. Success clears opts.Compaction because a set Compaction alongside
// the noa compactor triggers an agentcore warning on every run.
func enableNoa(opts *agentcore.Options, enabled func() bool, archiveRoot, sessionID string, onWarn func(string)) {
	if enabled == nil || !enabled() {
		return
	}
	if opts.OnWarn == nil {
		opts.OnWarn = onWarn
	}
	err := noaadapter.Enable(opts, noaadapter.Options{
		ArchiveBaseDir: filepath.Join(archiveRoot, "noa"),
		SessionID:      sessionID,
		OnWarn:         onWarn,
	})
	if err != nil {
		if onWarn != nil {
			onWarn("failed to enable noa compression, falling back to built-in compaction: " + err.Error())
		}
		return
	}
	opts.Compaction = nil
}
