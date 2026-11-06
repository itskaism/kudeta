// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config resolves bootstrap settings for the server: an optional JSON
// file, the PostgreSQL connection, the skill root and the default display
// language. Environment variables always outrank the file, and the file
// outranks built-in defaults.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Database is the PostgreSQL connection block. A complete DSN can be supplied
// directly, or the components are assembled into one.
type Database struct {
	DSN      string `json:"dsn"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	DBName   string `json:"dbname"`
	SSLMode  string `json:"sslmode"`
}

// Config is the JSON file shape.
type Config struct {
	Database Database `json:"database"`
	SkillDir string   `json:"skill_dir"`
	// Language is the bootstrap language. Empty means DefaultLanguage; the
	// runtime setting layered above it by the server wins once wired.
	Language string `json:"language"`
}

// BaseDir anchors files that ship with the executable. It is the executable's
// directory, except for throwaway `go run` builds, whose location is useless:
// those fall back to the working directory.
func BaseDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	dir := filepath.Dir(exe)
	if isGoRunDir(dir) {
		return "."
	}
	return dir
}

// isGoRunDir reports whether dir belongs to a throwaway `go run` binary: under
// the system temp directory, or anywhere inside a Go build cache.
func isGoRunDir(dir string) bool {
	if tmp := os.TempDir(); tmp != "" {
		rel, err := filepath.Rel(tmp, dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	for _, seg := range strings.Split(filepath.ToSlash(dir), "/") {
		if seg == "go-build" {
			return true
		}
	}
	return false
}

// Path resolves the config file: explicit KUDETA_CONFIG, then config.json in the
// working directory, then beside the executable. The first hit wins; without
// one, the working-directory path is returned so the error names the expected
// location.
func Path() string {
	if v := strings.TrimSpace(os.Getenv("KUDETA_CONFIG")); v != "" {
		return v
	}
	var candidates []string
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, "config.json"))
	}
	candidates = append(candidates, filepath.Join(BaseDir(), "config.json"))
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return candidates[0]
}

// Load parses the config file. Missing files and malformed JSON are not fatal:
// callers get whatever could be read, usually the zero value.
func Load() Config {
	var c Config
	b, err := os.ReadFile(Path())
	if err != nil {
		return c
	}
	_ = json.Unmarshal(b, &c)
	return c
}

// SkillDir resolves the skill root: KUDETA_SKILL_DIR, then skill_dir in the
// file, then skills/ beside the executable. The directory is created if needed;
// a creation failure is left for the caller to notice.
func SkillDir() string {
	d := strings.TrimSpace(os.Getenv("KUDETA_SKILL_DIR"))
	if d == "" {
		d = strings.TrimSpace(Load().SkillDir)
	}
	if d == "" {
		d = filepath.Join(BaseDir(), "skills")
	}
	_ = os.MkdirAll(d, 0o755)
	return d
}
