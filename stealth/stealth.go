// SPDX-License-Identifier: AGPL-3.0-or-later
// Package stealth keeps KUDETA traffic looking like an ordinary browser
// population instead of one curl binary from one address.
//
// Two layers:
//   - identity: a rotating User-Agent / Accept-Language / client-hint set, written
//     into curlrc and wgetrc so every Bash call inherits it without the agent
//     remembering flags.
//   - timing: a random delay range an arsenal step sleeps in, so bursts do not
//     line up on an even cadence.
//
// It is deliberately not a fingerprint-spoofing suite: TLS stays Go's, and a
// defender with JA3 will still see it.
package stealth

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type identity struct {
	UA     string
	Lang   string
	Accept string
	Mobile bool
}

// Pool mixes evergreen desktop and mobile browsers. Kept short on purpose: a
// large pool makes per-host correlation obvious, a stale one is worse.
var pool = []identity{
	{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36", "en-US,en;q=0.9", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8", false},
	{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Safari/605.1.15", "en-GB,en;q=0.8", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", false},
	{"Mozilla/5.0 (X11; Linux x86_64; rv:142.0) Gecko/20100101 Firefox/142.0", "en-US,en;q=0.5", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", false},
	{"Mozilla/5.0 (iPhone; CPU iPhone OS 19_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.0 Mobile/15E148 Safari/604.1", "en-US,en;q=0.9", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", true},
	{"Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Mobile Safari/537.36", "en-US,en;q=0.9", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8", true},
}

// Rotator owns the on-disk identity files and swaps them on a ticker.
type Rotator struct {
	dir      string
	interval time.Duration
	mu       sync.Mutex
	current  identity
	stop     chan struct{}
}

// Dir returns the directory holding curlrc/wgetrc; export it as CURL_HOME.
func (r *Rotator) Dir() string { return r.dir }

// Start writes the first identity and begins rotating. Call once at boot.
func Start(dataDir string, interval time.Duration) (*Rotator, error) {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	dir := filepath.Join(dataDir, ".opsec")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	r := &Rotator{dir: dir, interval: interval, stop: make(chan struct{})}
	if err := r.rotate(); err != nil {
		return nil, err
	}
	// CURL_HOME / WGETRC are read by every child curl/wget; HOME stays untouched.
	_ = os.Setenv("CURL_HOME", dir)
	_ = os.Setenv("WGETRC", filepath.Join(dir, ".wgetrc"))
	go r.loop()
	return r, nil
}

// Stop ends the ticker.
func (r *Rotator) Stop() { close(r.stop) }

func (r *Rotator) loop() {
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			_ = r.rotate()
		}
	}
}

func (r *Rotator) rotate() error {
	id := pool[randInt(len(pool))]
	r.mu.Lock()
	r.current = id
	r.mu.Unlock()

	curl := strings.Join([]string{
		"user-agent = \"" + id.UA + "\"",
		"header = \"Accept: " + id.Accept + "\"",
		"header = \"Accept-Language: " + id.Lang + "\"",
		"header = \"Sec-Fetch-Dest: document\"",
		"header = \"Sec-Fetch-Mode: navigate\"",
		"header = \"Sec-Fetch-Site: none\"",
		"header = \"Upgrade-Insecure-Requests: 1\"",
		"silent",
		"location",
	}, "\n") + "\n"
	wget := strings.Join([]string{
		"user_agent = " + id.UA,
		"header = Accept: " + id.Accept,
		"header = Accept-Language: " + id.Lang,
		"robots = off",
	}, "\n") + "\n"

	if err := writeAtomic(filepath.Join(r.dir, ".curlrc"), curl); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(r.dir, ".wgetrc"), wget)
}

func writeAtomic(path, body string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// UA returns the current User-Agent for tools that take an explicit flag.
func (r *Rotator) UA() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current.UA
}

// Mobile reports whether the current identity is a phone.
func (r *Rotator) Mobile() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current.Mobile
}

// Jitter sleeps a random duration in [min,max]. Arsenal calls it between tools.
func Jitter(min, max time.Duration) {
	if max <= min {
		time.Sleep(min)
		return
	}
	time.Sleep(min + time.Duration(randInt64(int64(max-min))))
}

func randInt(n int) int { return int(randInt64(int64(n))) }

func randInt64(n int64) int64 {
	if n <= 0 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(n))
	if err != nil {
		return 0
	}
	return v.Int64()
}

// Describe is a log line for boot.
func (r *Rotator) Describe() string {
	return fmt.Sprintf("opsec identity rotation every %s (curlrc/wgetrc in %s)", r.interval, r.dir)
}
