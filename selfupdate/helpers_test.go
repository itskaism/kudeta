// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testPaths(t *testing.T) Paths {
	t.Helper()
	dir := t.TempDir()
	return Paths{
		Dir:     dir,
		Current: filepath.Join(dir, "kudeta"),
		New:     filepath.Join(dir, "kudeta.new"),
		Sum:     filepath.Join(dir, "kudeta.new.sha256"),
		Old:     filepath.Join(dir, "kudeta.old"),
		Marker:  filepath.Join(dir, "kudeta.upgrade.json"),
	}
}

// fakeBin writes a shell script whose output identifies it and whose exit code
// is controlled by the caller.
func fakeBin(t *testing.T, path, word string, code int) {
	t.Helper()
	script := "#!/bin/sh\necho " + word + "\nexit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func staged(t *testing.T, p Paths, word string, code int) {
	t.Helper()
	fakeBin(t, p.New, word, code)
	sum, err := fileSHA256(p.New)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.Sum, []byte(sum), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func requireUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake binaries are sh scripts")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func responding(status int, body string) *http.Client {
	return &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	})}
}

func routed(routes map[string]string) *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		for fragment, body := range routes {
			if strings.Contains(r.URL.String(), fragment) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Body:          io.NopCloser(strings.NewReader(body)),
					Header:        make(http.Header),
					ContentLength: int64(len(body)),
				}, nil
			}
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
}
