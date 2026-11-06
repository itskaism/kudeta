// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func makeZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseSums(t *testing.T) {
	const (
		good = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		up   = "ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"
	)
	raw := strings.Join([]string{
		good + "  kudeta-1-linux-amd64.zip",
		up + " *kudeta-1-windows-amd64.zip",
		"",
		"two words here",
		"deadbeef  short.zip",
		"nothex" + good[6:] + "  bad.zip",
		good + "  " + good + "  extra.zip",
	}, "\n")

	got := parseSums(raw)
	if len(got) != 2 {
		t.Fatalf("parsed %v", got)
	}
	if got["kudeta-1-linux-amd64.zip"] != good {
		t.Error("plain entry lost")
	}
	if got["kudeta-1-windows-amd64.zip"] != strings.ToLower(up) {
		t.Error("starred entry or lowercase normalization lost")
	}
}

func TestIsHexSHA256(t *testing.T) {
	valid := strings.Repeat("aF0", 21) + "a"
	if len(valid) != 64 || !isHexSHA256(valid) {
		t.Fatalf("fixture length %d", len(valid))
	}
	for _, bad := range []string{"", "abc", strings.Repeat("g", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		if isHexSHA256(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestExtractBinaryNested(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses the Unix entry name")
	}
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "r.zip")
	body := makeZip(t, map[string]string{
		"pkg/README.md":      "readme",
		"pkg/skills/a.md":    "skill",
		"pkg/kudeta":         "#!/bin/sh\nexit 0\n",
		"pkg/config.example": "{}",
		"kudeta/":            "",
	})
	if err := os.WriteFile(zipPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "out")
	if err := extractBinary(zipPath, dst); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, dst); !strings.Contains(got, "exit 0") {
		t.Errorf("extracted %q", got)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Error("extracted binary is not executable")
	}
}

func TestExtractBinaryFailures(t *testing.T) {
	dir := t.TempDir()

	missing := filepath.Join(dir, "missing.zip")
	if err := os.WriteFile(missing, makeZip(t, map[string]string{"pkg/README.md": "x"}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractBinary(missing, filepath.Join(dir, "a")); err == nil {
		t.Error("archive without the binary accepted")
	}

	empty := filepath.Join(dir, "empty.zip")
	if err := os.WriteFile(empty, makeZip(t, map[string]string{"pkg/kudeta": ""}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractBinary(empty, filepath.Join(dir, "b")); err == nil {
		t.Error("empty binary accepted")
	}

	broken := filepath.Join(dir, "broken.zip")
	if err := os.WriteFile(broken, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractBinary(broken, filepath.Join(dir, "c")); err == nil {
		t.Error("invalid zip accepted")
	}
}

func TestDownload(t *testing.T) {
	ctx := context.Background()
	dst := filepath.Join(t.TempDir(), "part")

	asset := Asset{Name: "a.zip", URL: "https://github.com/a", Size: 5}
	sum, err := download(ctx, responding(200, "hello"), asset, dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("hello"))
	if sum != hex.EncodeToString(want[:]) {
		t.Errorf("digest = %q", sum)
	}
	if got := contents(t, dst); got != "hello" {
		t.Errorf("written %q", got)
	}

	if _, err := download(ctx, responding(200, "hi"), Asset{Name: "a", URL: "https://github.com/a", Size: 5}, dst, nil); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("short body = %v", err)
	}
	if _, err := download(ctx, responding(500, ""), asset, dst, nil); err == nil {
		t.Error("HTTP 500 accepted")
	}
	if _, err := download(ctx, responding(200, "x"), Asset{Name: "a", URL: "https://evil.example/x"}, dst, nil); err == nil {
		t.Error("foreign host accepted")
	}
}

func TestProgressWriterThrottles(t *testing.T) {
	var got []string
	var pcts []int
	pw := &progressWriter{total: 100, prog: func(_ Phase, pct int, msg string) {
		pcts = append(pcts, pct)
		got = append(got, msg)
	}}
	if _, err := pw.Write(make([]byte, 50)); err != nil { // last is zero → emits
		t.Fatal(err)
	}
	if _, err := pw.Write(make([]byte, 10)); err != nil { // too soon → silent
		t.Fatal(err)
	}
	if len(got) != 1 || pcts[0] != 50 {
		t.Fatalf("events = %v pct=%v", got, pcts)
	}
	if pw.written != 60 {
		t.Errorf("written = %d", pw.written)
	}
}

func TestHumanSizeAndShort(t *testing.T) {
	cases := map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1 << 20: "1.0 MB", 5 << 30: "5.0 GB"}
	for in, want := range cases {
		if got := humanSize(in); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", in, got, want)
		}
	}
	if got := short("0123456789abcdef"); got != "0123456789ab…" {
		t.Errorf("short = %q", got)
	}
	if got := short("abc"); got != "abc" {
		t.Errorf("short = %q", got)
	}
}

func TestStageWithoutPlatformAsset(t *testing.T) {
	err := Stage(context.Background(), responding(200, ""), &Release{TagName: "v1.2.3"}, "1.0.0", nil)
	if err == nil || !strings.Contains(err.Error(), AssetName("v1.2.3", runtime.GOOS, runtime.GOARCH)) {
		t.Fatalf("err = %v", err)
	}
}

func TestStageRejectsMissingSumsEntry(t *testing.T) {
	name := AssetName("v2.0.0", runtime.GOOS, runtime.GOARCH)
	rel := &Release{TagName: "v2.0.0", Assets: []Asset{
		{Name: sumsAsset, URL: "https://github.com/sums"},
		{Name: name, URL: "https://github.com/dl", Size: 1},
	}}
	c := routed(map[string]string{
		"/sums": strings.Repeat("0", 64) + "  other.zip\n",
	})
	p := mustPaths(t)
	defer cleanupStage(p)
	err := Stage(context.Background(), c, rel, "1.0.0", nil)
	if err == nil || !strings.Contains(err.Error(), sumsAsset) {
		t.Fatalf("err = %v", err)
	}
	if _, serr := os.Stat(p.New); serr == nil {
		t.Error("staged file left behind")
	}
}

func TestStageDigestMismatch(t *testing.T) {
	name := AssetName("v2.0.0", runtime.GOOS, runtime.GOARCH)
	zipBody := makeZip(t, map[string]string{"pkg/kudeta": "#!/bin/sh\nexit 0\n"})
	rel := &Release{TagName: "v2.0.0", Assets: []Asset{
		{Name: sumsAsset, URL: "https://github.com/sums"},
		{Name: name, URL: "https://github.com/dl/" + name, Size: int64(len(zipBody))},
	}}
	c := routed(map[string]string{
		"/sums": strings.Repeat("0", 64) + "  " + name + "\n",
		"/dl/":  string(zipBody),
	})
	p := mustPaths(t)
	defer cleanupStage(p)

	err := Stage(context.Background(), c, rel, "1.0.0", nil)
	if err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("err = %v", err)
	}
	if _, serr := os.Stat(p.New); serr == nil {
		t.Error("staged file left on mismatch")
	}
}

func TestStageSucceeds(t *testing.T) {
	requireUnix(t)
	name := AssetName("v2.0.0", runtime.GOOS, runtime.GOARCH)
	zipBody := makeZip(t, map[string]string{"pkg/kudeta": "#!/bin/sh\nexit 0\n"})
	zipSum := sha256.Sum256(zipBody)
	rel := &Release{TagName: "v2.0.0", Assets: []Asset{
		{Name: sumsAsset, URL: "https://github.com/sums"},
		{Name: name, URL: "https://github.com/dl/" + name, Size: int64(len(zipBody))},
	}}
	c := routed(map[string]string{
		"/sums": hex.EncodeToString(zipSum[:]) + "  " + name + "\n",
		"/dl/":  string(zipBody),
	})
	p := mustPaths(t)
	defer cleanupStage(p)

	var phases []Phase
	if err := Stage(context.Background(), c, rel, "1.0.0", func(ph Phase, _ int, _ string) { phases = append(phases, ph) }); err != nil {
		t.Fatal(err)
	}
	m, ok := readMarker(p.Marker)
	if !ok || m.From != "1.0.0" || m.To != "2.0.0" {
		t.Errorf("marker = %+v,%v", m, ok)
	}
	info, err := os.Stat(p.New)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Error("staged binary not executable")
	}
	sum := contents(t, p.Sum)
	binSum, err := fileSHA256(p.New)
	if err != nil || sum != binSum {
		t.Errorf("sum file %q, binary %q", sum, binSum)
	}
	if len(phases) == 0 || phases[len(phases)-1] != PhaseStaged {
		t.Errorf("phases = %v", phases)
	}
	if _, err := os.Stat(p.New + ".part"); !os.IsNotExist(err) {
		t.Error("part file survived")
	}
	if _, err := os.Stat(p.New + ".zip.part"); !os.IsNotExist(err) {
		t.Error("zip part file survived")
	}
}

func mustPaths(t *testing.T) Paths {
	t.Helper()
	p, err := ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func cleanupStage(p Paths) {
	cleanStaged(p)
	for _, path := range []string{p.Marker, p.New + ".part", p.New + ".zip.part"} {
		_ = os.Remove(path)
	}
}
