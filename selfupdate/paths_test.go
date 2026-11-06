// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathsStayBesideExecutable(t *testing.T) {
	p, err := ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if p.Dir == "" || filepath.Dir(p.Current) != p.Dir {
		t.Fatalf("current %q not in dir %q", p.Current, p.Dir)
	}
	for name, path := range map[string]string{"New": p.New, "Sum": p.Sum, "Old": p.Old, "Marker": p.Marker} {
		if filepath.Dir(path) != p.Dir {
			t.Errorf("%s = %q escapes %q", name, path, p.Dir)
		}
	}
	if p.Sum != p.New+".sha256" {
		t.Errorf("sum %q is not new + .sha256 (%q)", p.Sum, p.New)
	}
	ext := filepath.Ext(p.Current)
	if filepath.Ext(p.New) != ext || filepath.Ext(p.Old) != ext {
		t.Errorf("extension not preserved: current=%q new=%q old=%q", p.Current, p.New, p.Old)
	}
	if filepath.Ext(p.Marker) != ".json" {
		t.Errorf("marker = %q", p.Marker)
	}
}

func TestMarkerRoundTrip(t *testing.T) {
	p := testPaths(t)
	in := marker{From: "0.1.0", To: "0.2.0", Attempts: 2, StagedAt: 123}
	if err := writeMarker(p.Marker, in); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p.Marker)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o600 != 0o600 {
		t.Errorf("marker mode = %v", info.Mode().Perm())
	}
	out, ok := readMarker(p.Marker)
	if !ok || out != in {
		t.Fatalf("readMarker = %+v, %v", out, ok)
	}

	if err := os.WriteFile(p.Marker, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readMarker(p.Marker); ok {
		t.Error("malformed marker must not read")
	}
	if _, ok := readMarker(filepath.Join(p.Dir, "absent")); ok {
		t.Error("missing marker must not read")
	}
}

func TestCleanStaged(t *testing.T) {
	p := testPaths(t)
	for _, path := range []string{p.New, p.Sum} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cleanStaged(p)
	for _, path := range []string{p.New, p.Sum} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived", path)
		}
	}
}
