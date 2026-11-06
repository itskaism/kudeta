// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Paths lists every file involved in an upgrade. They all sit beside the
// executable because a service's working directory is not dependable.
type Paths struct {
	Dir     string
	Current string
	New     string
	Sum     string
	Old     string
	Marker  string
}

// ResolvePaths derives the upgrade paths from the running executable. The
// extension (notably ".exe") is kept on every derived name.
func ResolvePaths() (Paths, error) {
	exe, err := os.Executable()
	if err != nil {
		return Paths{}, fmt.Errorf("could not locate the executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	name := filepath.Base(exe)
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	join := func(suffix string) string { return filepath.Join(dir, stem+suffix+ext) }

	return Paths{
		Dir:     dir,
		Current: exe,
		New:     join(".new"),
		Sum:     join(".new") + ".sha256",
		Old:     join(".old"),
		Marker:  filepath.Join(dir, stem+".upgrade.json"),
	}, nil
}

// marker records a swap in progress so repeated failed starts can roll it back.
type marker struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Attempts int    `json:"attempts"`
	StagedAt int64  `json:"staged_at"`
}

// readMarker returns ok=false for a missing or malformed marker.
func readMarker(path string) (marker, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return marker{}, false
	}
	var m marker
	if json.Unmarshal(b, &m) != nil {
		return marker{}, false
	}
	return m, true
}

func writeMarker(path string, m marker) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// cleanStaged drops the staged pair so a failed or completed attempt is not
// retried on the next start.
func cleanStaged(p Paths) {
	_ = os.Remove(p.New)
	_ = os.Remove(p.Sum)
}
