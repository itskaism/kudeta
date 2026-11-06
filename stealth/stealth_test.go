// SPDX-License-Identifier: AGPL-3.0-or-later
package stealth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStart_WritesIdentityFilesAndEnv(t *testing.T) {
	dir := t.TempDir()
	r, err := Start(dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()

	curl, err := os.ReadFile(filepath.Join(dir, ".opsec", ".curlrc"))
	if err != nil {
		t.Fatal(err)
	}
	wget, err := os.ReadFile(filepath.Join(dir, ".opsec", ".wgetrc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(curl), r.UA()) || !strings.Contains(string(wget), r.UA()) {
		t.Fatalf("current UA missing from rc files:\n%s\n%s", curl, wget)
	}
	if os.Getenv("CURL_HOME") == "" || os.Getenv("WGETRC") == "" {
		t.Fatal("child tools will not pick the identity up: env not set")
	}
	if !strings.Contains(string(curl), "Accept-Language") {
		t.Fatal("language header missing")
	}
}

func TestRotate_ChangesUA(t *testing.T) {
	r, err := Start(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	seen := map[string]bool{}
	for range 20 {
		_ = r.rotate()
		seen[r.UA()] = true
	}
	if len(seen) < 3 {
		t.Fatalf("rotation stuck on %d identities", len(seen))
	}
}

func TestJitter_TakesAtLeastTheMinimum(t *testing.T) {
	start := time.Now()
	Jitter(20*time.Millisecond, 30*time.Millisecond)
	if d := time.Since(start); d < 20*time.Millisecond {
		t.Fatalf("jitter returned after %s, want >= 20ms", d)
	}
}
