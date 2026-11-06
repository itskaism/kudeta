// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeLanguage(t *testing.T) {
	cases := map[string]string{
		"en": "en", " EN ": "en", "Ko": "ko", "zh": "zh", "ES\t": "es", "ja": "ja",
		"": "", "fr": "", "e": "", "english": "", "ko-KR": "",
	}
	for in, want := range cases {
		if got := NormalizeLanguage(in); got != want {
			t.Errorf("NormalizeLanguage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLanguagePrecedence(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, []byte(`{"language":"ja"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUDETA_CONFIG", cfg)
	t.Setenv("KUDETA_LANG", "")

	if got := Language(); got != "ja" {
		t.Fatalf("file language = %q, want ja", got)
	}
	t.Setenv("KUDETA_LANG", "ZH")
	if got := Language(); got != "zh" {
		t.Fatalf("env language = %q, want zh (env outranks the file)", got)
	}
	t.Setenv("KUDETA_LANG", "fr") // unsupported → file
	if got := Language(); got != "ja" {
		t.Fatalf("unsupported env must fall through, got %q", got)
	}
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUDETA_LANG", "")
	if got := Language(); got != DefaultLanguage {
		t.Fatalf("unconfigured language = %q, want %q", got, DefaultLanguage)
	}
}

func TestActiveLanguage(t *testing.T) {
	prev := CurrentLanguage
	t.Cleanup(func() { CurrentLanguage = prev })

	CurrentLanguage = nil
	if got := ActiveLanguage(); got != "ko" {
		t.Errorf("unwired hook = %q, want ko", got)
	}
	for hook, want := range map[string]string{"ES": "es", " ja ": "ja", "fr": "ko", "": "ko"} {
		CurrentLanguage = func() string { return hook }
		if got := ActiveLanguage(); got != want {
			t.Errorf("hook %q = %q, want %q", hook, got, want)
		}
	}
}

// TestPathResolution covers each candidate in turn. KUDETA_CONFIG is returned
// verbatim and never probed.
func TestPathResolution(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KUDETA_CONFIG", "")

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cwdFile := filepath.Join(cwd, "config.json")
	if got := Path(); got != cwdFile {
		t.Fatalf("fallback = %q, want %q", got, cwdFile)
	}

	if err := os.WriteFile(cwdFile, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Path(); got != cwdFile {
		t.Errorf("Path = %q, want the cwd file %q", got, cwdFile)
	}

	t.Setenv("KUDETA_CONFIG", "  /custom/elsewhere.json  ")
	if got := Path(); got != "/custom/elsewhere.json" {
		t.Errorf("explicit path = %q, want the trimmed override", got)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	t.Setenv("KUDETA_CONFIG", cfg)

	if c := Load(); c != (Config{}) {
		t.Errorf("missing file must load zero config, got %+v", c)
	}

	if err := os.WriteFile(cfg, []byte(`{"database":{"host":"h","port":1},"skill_dir":"s","language":"es"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Load()
	if c.Database.Host != "h" || c.Database.Port != 1 || c.SkillDir != "s" || c.Language != "es" {
		t.Errorf("loaded %+v", c)
	}

	if err := os.WriteFile(cfg, []byte(`{"skill_dir":"partial","database":{"port":"not-a-number"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := Load(); c.SkillDir != "partial" {
		t.Errorf("malformed JSON should keep parsed prefix, got %+v", c)
	}
}

func TestSkillDirPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("KUDETA_CONFIG", "")

	envDir := filepath.Join(dir, "env-skills")
	t.Setenv("KUDETA_SKILL_DIR", " "+envDir+" ")
	if got := SkillDir(); got != envDir {
		t.Fatalf("env skill dir = %q, want %q", got, envDir)
	}
	if fi, err := os.Stat(envDir); err != nil || !fi.IsDir() {
		t.Errorf("skill dir should be created: %v", err)
	}

	t.Setenv("KUDETA_SKILL_DIR", "")
	fileDir := filepath.Join(dir, "file-skills")
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, []byte(`{"skill_dir":"`+fileDir+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUDETA_CONFIG", cfg)
	if got := SkillDir(); got != fileDir {
		t.Fatalf("file skill dir = %q, want %q", got, fileDir)
	}

	t.Setenv("KUDETA_CONFIG", filepath.Join(dir, "absent.json"))
	if got, want := SkillDir(), filepath.Join(BaseDir(), "skills"); got != want {
		t.Fatalf("default skill dir = %q, want %q", got, want)
	}
}

func TestIsGoRunDir(t *testing.T) {
	tmp := t.TempDir()
	cases := []struct {
		dir  string
		want bool
	}{
		{os.TempDir(), true},
		{tmp, true},
		{filepath.Join(tmp, "b001"), true},
		{"/home/x/go-build/aa/bb-d", true},
		{"/usr/local/bin", false},
	}
	for _, c := range cases {
		if got := isGoRunDir(c.dir); got != c.want {
			t.Errorf("isGoRunDir(%q) = %v, want %v", c.dir, got, c.want)
		}
	}
	if BaseDir() == "" {
		t.Error("BaseDir must never be empty")
	}
}
