// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"runtime"
	"strings"
	"time"
)

const sumsAsset = "SHA256SUMS"

// maxBinarySize caps the extracted executable against zip bombs.
const maxBinarySize = 512 << 20

// Phase is an update stage name and doubles as the SSE phase value.
type Phase string

const (
	PhaseIdle     Phase = "idle"
	PhaseDownload Phase = "downloading"
	PhaseVerify   Phase = "verifying"
	PhaseExtract  Phase = "extracting"
	PhaseStaged   Phase = "staged"
	PhaseFailed   Phase = "failed"
)

// Progress receives phase, percentage (only meaningful while downloading,
// otherwise -1) and a user-facing message.
type Progress func(ph Phase, pct int, msg string)

// Stage downloads the current platform archive of rel, verifies it and leaves
// the binary staged. The caller restarts the process afterwards.
func Stage(ctx context.Context, c *http.Client, rel *Release, currentVersion string, prog Progress) error {
	if prog == nil {
		prog = func(Phase, int, string) {}
	}
	p, err := ResolvePaths()
	if err != nil {
		return err
	}
	if err := checkWritable(p.Dir); err != nil {
		return err
	}

	name := AssetName(rel.TagName, runtime.GOOS, runtime.GOARCH)
	asset, ok := rel.FindAsset(name)
	if !ok {
		return fmt.Errorf("this release has no package for %s/%s (missing %s)", runtime.GOOS, runtime.GOARCH, name)
	}

	prog(PhaseDownload, 0, "Fetching the checksum list…")
	sums, err := fetchSums(ctx, c, rel)
	if err != nil {
		return err
	}
	want, ok := sums[name]
	if !ok {
		return fmt.Errorf("%s has no entry for %s, so installing an unverified binary is refused", sumsAsset, name)
	}

	// Both temporary files live in the destination directory so the final
	// rename stays on one filesystem and is atomic.
	zipPath := p.New + ".zip.part"
	binPath := p.New + ".part"
	defer func() {
		_ = os.Remove(zipPath)
		_ = os.Remove(binPath)
	}()

	prog(PhaseDownload, 0, fmt.Sprintf("Downloading %s (%s)…", name, humanSize(asset.Size)))
	got, err := download(ctx, c, asset, zipPath, prog)
	if err != nil {
		return err
	}

	prog(PhaseVerify, -1, "Verifying SHA256…")
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("SHA256 does not match: expected %s, got %s (the download is corrupt or was altered)", short(want), short(got))
	}

	prog(PhaseExtract, -1, "Extracting and running the smoke test…")
	if err := extractBinary(zipPath, binPath); err != nil {
		return err
	}
	if err := smokeTest(binPath); err != nil {
		return fmt.Errorf("the new version does not run on this system: %w", err)
	}

	// The staged binary gets its own digest file: bootstrap re-checks it before
	// the swap, covering the window between staging and restart.
	binSum, err := fileSHA256(binPath)
	if err != nil {
		return fmt.Errorf("could not compute the new binary checksum: %w", err)
	}
	if err := os.WriteFile(p.Sum, []byte(binSum), 0o644); err != nil {
		return fmt.Errorf("could not write the checksum: %w", err)
	}
	if err := os.Rename(binPath, p.New); err != nil {
		_ = os.Remove(p.Sum)
		return fmt.Errorf("could not stage the new version: %w", err)
	}

	if err := writeMarker(p.Marker, marker{
		From:     currentVersion,
		To:       strings.TrimPrefix(rel.TagName, "v"),
		StagedAt: time.Now().Unix(),
	}); err != nil {
		prog(PhaseStaged, -1, "Warning: the upgrade marker could not be written, so this upgrade has no automatic rollback protection")
	}

	prog(PhaseStaged, 100, "The new version is ready. Restarting…")
	return nil
}

// fetchSums downloads the checksum manifest and indexes it by file name.
func fetchSums(ctx context.Context, c *http.Client, rel *Release) (map[string]string, error) {
	asset, ok := rel.FindAsset(sumsAsset)
	if !ok {
		return nil, fmt.Errorf("this release has no %s entry, so integrity cannot be checked and the update is refused", sumsAsset)
	}
	body, err := get(ctx, c, asset.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", sumsAsset, err)
	}
	defer body.Close()

	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", sumsAsset, err)
	}
	out := parseSums(string(raw))
	if len(out) == 0 {
		return nil, fmt.Errorf("%s is empty or unreadable", sumsAsset)
	}
	return out, nil
}

// parseSums indexes sha256sum-style lines. A line counts only when it has two
// fields and the first is exactly 64 hex characters, which keeps prose lines
// from poisoning the digest table.
func parseSums(raw string) map[string]string {
	out := make(map[string]string)
	for line := range strings.Lines(raw) {
		fields := strings.Fields(line)
		if len(fields) != 2 || !isHexSHA256(fields[0]) {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == "" {
			continue
		}
		out[name] = strings.ToLower(fields[0])
	}
	return out
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// download streams a asset to dst while hashing it and emitting throttled
// progress. It returns the digest and rejects a body shorter than the declared
// size.
func download(ctx context.Context, c *http.Client, a Asset, dst string, prog Progress) (string, error) {
	body, err := get(ctx, c, a.URL)
	if err != nil {
		return "", fmt.Errorf("failed to download %s: %w", a.Name, err)
	}
	defer body.Close()

	f, err := os.Create(dst)
	if err != nil {
		return "", fmt.Errorf("could not create the temporary file: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	pw := &progressWriter{total: a.Size, prog: prog, last: time.Now()}
	if _, err := io.Copy(io.MultiWriter(f, h, pw), body); err != nil {
		return "", fmt.Errorf("the download was interrupted: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("could not write to disk: %w", err)
	}
	if a.Size > 0 && pw.written != a.Size {
		return "", fmt.Errorf("the download is incomplete: expected %d bytes, received %d", a.Size, pw.written)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// get performs a validated GET and rejects non-200 responses.
func get(ctx context.Context, c *http.Client, rawURL string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if err := checkURL(req.URL); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kudeta-selfupdate")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

// extractBinary copies the kudeta executable out of the release archive. The
// entry is matched on its base name so the archive's top-level directory can be
// named freely.
func extractBinary(zipPath, dst string) error {
	want := "kudeta"
	if runtime.GOOS == "windows" {
		want = "kudeta.exe"
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("could not open the release package: %w", err)
	}
	defer zr.Close()

	for _, entry := range zr.File {
		if entry.FileInfo().IsDir() || !strings.EqualFold(path.Base(entry.Name), want) {
			continue
		}
		return writeEntry(entry, dst, want)
	}
	return fmt.Errorf("the release package has no %s file", want)
}

func writeEntry(entry *zip.File, dst, want string) error {
	rc, err := entry.Open()
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", entry.Name, err)
	}
	defer rc.Close()

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("could not write the new binary: %w", err)
	}
	defer f.Close()

	n, err := io.Copy(f, io.LimitReader(rc, maxBinarySize+1))
	switch {
	case err != nil:
		return fmt.Errorf("failed to extract %s: %w", entry.Name, err)
	case n > maxBinarySize:
		return fmt.Errorf("the release package binary is larger than %s, so extraction is refused", humanSize(maxBinarySize))
	case n == 0:
		return fmt.Errorf("the %s file in the release package is empty", want)
	}
	return f.Sync()
}

// checkWritable probes the destination before a large download starts.
func checkWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".kudeta-update-probe-*")
	if err != nil {
		return fmt.Errorf("cannot write to the program directory %s, so automatic updates are unavailable (check permissions or update manually): %w", dir, err)
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

// progressWriter counts bytes and reports at most once per 300ms so a download
// does not emit one SSE event per 32KiB chunk.
type progressWriter struct {
	total   int64
	written int64
	prog    Progress
	last    time.Time
}

func (w *progressWriter) Write(b []byte) (int, error) {
	w.written += int64(len(b))
	if time.Since(w.last) < 300*time.Millisecond {
		return len(b), nil
	}
	w.last = time.Now()
	pct := -1
	if w.total > 0 {
		pct = int(w.written * 100 / w.total)
	}
	w.prog(PhaseDownload, pct, fmt.Sprintf("Downloading %s / %s", humanSize(w.written), humanSize(w.total)))
	return len(b), nil
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

func short(sum string) string {
	if len(sum) > 12 {
		return sum[:12] + "…"
	}
	return sum
}
