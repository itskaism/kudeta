// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Autumn-27/norma/skill"
)

// Shipped skills must parse and carry a description; a broken scalar silently
// empties the metadata and hides the skill from agents.
func TestShippedSkillsParseCleanly(t *testing.T) {
	dir := filepath.Join("..", "skills")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("no shipped skills dir: %v", err)
	}
	reg, err := skill.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir on shipped skills: %v", err)
	}
	byDir := map[string]skill.Skill{}
	if reg != nil {
		for _, sk := range reg.List() {
			if sk.Dir != "" {
				byDir[filepath.Base(sk.Dir)] = sk
			}
		}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sk, ok := byDir[e.Name()]
		if !ok {
			t.Errorf("skill %s: not parsed by LoadDir", e.Name())
			continue
		}
		if sk.Description == "" {
			t.Errorf("skill %s: empty description", e.Name())
		}
	}
	if _, ok := byDir["codeaudit"]; !ok {
		t.Error("codeaudit skill missing")
	}
	if _, ok := byDir["antislop"]; !ok {
		t.Error("antislop skill missing")
	}
}
