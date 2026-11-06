// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// smokeEnv short-circuits Bootstrap inside a smoke-test child.
const smokeEnv = "KUDETA_SELFUPDATE_SMOKE"

// Action tells main what to do after bootstrap.
type Action int

const (
	// Continue starts the server normally.
	Continue Action = iota
	// Restart exits with ExitRestart so the supervisor starts the new binary.
	Restart
)

// State describes this start's upgrade outcome for /api/update/check.
type State struct {
	Pending     bool
	RolledBack  bool
	FailedStage bool
	Detail      string
}

// Bootstrap runs before any port or database is opened. It either installs a
// staged binary, confirms a recent install (rolling back repeated failures) or
// does nothing.
func Bootstrap() (Action, State) {
	if os.Getenv(smokeEnv) != "" {
		return Continue, State{}
	}
	p, err := ResolvePaths()
	if err != nil {
		log.Printf("[update] skipping the self-check: %v", err)
		return Continue, State{}
	}
	if _, err := os.Stat(p.New); err == nil {
		return applyStaged(p)
	}
	if m, ok := readMarker(p.Marker); ok {
		return confirmOrRollback(p, m)
	}
	return Continue, State{}
}

// applyStaged verifies and installs the staged binary. Verification failure
// discards it and keeps the current version, which is the last defence against
// handing the supervisor a binary that cannot exec at all.
func applyStaged(p Paths) (Action, State) {
	m, _ := readMarker(p.Marker)

	if err := verifyStaged(p); err != nil {
		log.Printf("[update] the new version failed verification, so it is discarded and the current version runs: %v", err)
		cleanStaged(p)
		_ = os.Remove(p.Marker)
		return Continue, State{FailedStage: true, Detail: "new version failed verification and was discarded: " + err.Error()}
	}

	if err := swap(p); err != nil {
		log.Printf("[update] the version swap failed, so the current version runs: %v", err)
		cleanStaged(p)
		_ = os.Remove(p.Marker)
		return Continue, State{FailedStage: true, Detail: "version swap failed: " + err.Error()}
	}

	// Keep the marker: the next start runs the new binary and confirms it.
	m.Attempts = 0
	if m.StagedAt == 0 {
		m.StagedAt = time.Now().Unix()
	}
	if err := writeMarker(p.Marker, m); err != nil {
		log.Printf("[update] could not write the upgrade marker (automatic rollback is unavailable): %v", err)
	}
	log.Printf("[update] replaced the binary with version %s. Exiting to restart (exit %d)", orUnknown(m.To), ExitRestart)
	return Restart, State{Pending: true}
}

// confirmOrRollback counts a start of the new version. Once the limit is
// exceeded the previous binary is restored. Counting only happens when Go code
// runs, so it covers crashes after exec; unexecutable files are caught earlier
// by the smoke test.
func confirmOrRollback(p Paths, m marker) (Action, State) {
	m.Attempts++
	if m.Attempts > maxAttempts {
		if err := rollback(p); err != nil {
			// Restarting again risks a loop, so stay on the current state and
			// let the log explain.
			log.Printf("[update] the new version failed to start %d times and the rollback also failed: %v", maxAttempts, err)
			_ = os.Remove(p.Marker)
			return Continue, State{Detail: "the new version failed to start and the rollback also failed: " + err.Error()}
		}
		log.Printf("[update] the new version failed to start %d times, so it rolled back to %s. Exiting to restart (exit %d)",
			maxAttempts, orUnknown(m.From), ExitRestart)
		_ = os.Remove(p.Marker)
		return Restart, State{RolledBack: true, Detail: fmt.Sprintf("the new version failed to start, so it rolled back to the previous version (%s)", orUnknown(m.From))}
	}
	if err := writeMarker(p.Marker, m); err != nil {
		log.Printf("[update] could not update the upgrade marker: %v", err)
	}
	log.Printf("[update] new version starting (%d/%d attempts). The upgrade is confirmed once it stays up", m.Attempts, maxAttempts)
	return Continue, State{Pending: true}
}

// Settle confirms that the new version stayed up and clears the marker. Main
// calls it after SettleDelay.
func Settle() {
	p, err := ResolvePaths()
	if err != nil {
		return
	}
	settle(p)
}

func settle(p Paths) {
	if _, ok := readMarker(p.Marker); !ok {
		return
	}
	if err := os.Remove(p.Marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[update] could not remove the upgrade marker: %v", err)
		return
	}
	log.Printf("[update] the new version is running steadily. Upgrade complete (the previous version is kept at %s)", p.Old)
}

// SettleDelay is how long the new version must survive before it counts as
// successful.
const SettleDelay = 30 * time.Second

// verifyStaged checks the digest side file and then really runs the binary.
func verifyStaged(p Paths) error {
	want, err := os.ReadFile(p.Sum)
	if err != nil {
		return fmt.Errorf("could not read the checksum: %w", err)
	}
	got, err := fileSHA256(p.New)
	if err != nil {
		return fmt.Errorf("could not compute the checksum: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(want)), got) {
		return errors.New("SHA256 does not match (the download is corrupt or was altered)")
	}
	return smokeTest(p.New)
}

// smokeTest runs the candidate with -h and requires a zero exit within 30
// seconds. This catches truncation, wrong architecture and missing libraries.
func smokeTest(bin string) error {
	if err := os.Chmod(bin, 0o755); err != nil {
		return fmt.Errorf("could not make the file executable: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "-h")
	cmd.Env = append(os.Environ(), smokeEnv+"=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return errors.New("the smoke test timed out (the new binary does not respond)")
	}
	if err != nil {
		snippet := strings.TrimSpace(string(out))
		if len(snippet) > 300 {
			snippet = snippet[:300] + "…"
		}
		return fmt.Errorf("smoke test failed: %v: %s", err, snippet)
	}
	return nil
}

// swap installs the staged binary. Renaming a running executable is allowed on
// both Unix and Windows, so the process need not stop first.
func swap(p Paths) error {
	// Windows rename does not replace, so a backup from an earlier round has to
	// go first.
	if err := os.Remove(p.Old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("could not clear the previous backup %s: %w", p.Old, err)
	}
	if err := os.Rename(p.Current, p.Old); err != nil {
		return fmt.Errorf("could not back up the current version: %w", err)
	}
	if err := os.Rename(p.New, p.Current); err != nil {
		// The current binary already moved away; put it back or the next start
		// has nothing to execute.
		if rerr := os.Rename(p.Old, p.Current); rerr != nil {
			return fmt.Errorf("new version install failed (%v) and restoring the current version failed too: %w", err, rerr)
		}
		return fmt.Errorf("new version install failed: %w", err)
	}
	_ = os.Remove(p.Sum)
	return nil
}

// rollback restores the backup and keeps the failed binary for diagnosis.
func rollback(p Paths) error {
	if _, err := os.Stat(p.Old); err != nil {
		return fmt.Errorf("no backup to roll back to (%s): %w", p.Old, err)
	}
	failed := p.Current + ".failed"
	_ = os.Remove(failed)
	if err := os.Rename(p.Current, failed); err != nil {
		return fmt.Errorf("could not move the failed version aside: %w", err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		return fmt.Errorf("could not restore the previous version: %w", err)
	}
	return nil
}

// Rollback is the manual /api/update/rollback operation. It only swaps; the
// caller exits with ExitRestart.
func Rollback() error {
	p, err := ResolvePaths()
	if err != nil {
		return err
	}
	if _, err := os.Stat(p.Old); err != nil {
		return errors.New("no previous version to roll back to (missing " + p.Old + ")")
	}
	cleanStaged(p)
	if err := smokeTest(p.Old); err != nil {
		return fmt.Errorf("refusing the rollback because the previous version cannot run: %w", err)
	}
	// Swap current and backup so the rollback itself stays reversible.
	tmp := p.Current + ".swap"
	_ = os.Remove(tmp)
	if err := os.Rename(p.Current, tmp); err != nil {
		return fmt.Errorf("could not move the current version: %w", err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		_ = os.Rename(tmp, p.Current)
		return fmt.Errorf("could not install the previous version: %w", err)
	}
	if err := os.Rename(tmp, p.Old); err != nil {
		log.Printf("[update] could not clear the backup after the rollback (no effect on execution): %v", err)
	}
	_ = os.Remove(p.Marker)
	return nil
}

// HasBackup reports whether a previous version is available for rollback.
func HasBackup() bool {
	p, err := ResolvePaths()
	if err != nil {
		return false
	}
	_, err = os.Stat(p.Old)
	return err == nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
