// SPDX-License-Identifier: AGPL-3.0-or-later
// Goal ambiguity gate: length floor, target presence and the targetless opt-out.

package server

import (
	"strings"
	"testing"
)

// Padding without dots keeps the target form under test as the only match.
const gatePadding = "review the module carefully and record one finding with evidence "

func TestGoalGateAcceptsEveryTargetForm(t *testing.T) {
	cases := map[string]string{
		"url":              gatePadding + "at https://example.com/app every endpoint",
		"bare domain":      gatePadding + "on api.target.example.org for exposure",
		"ipv4":             gatePadding + "against 10.0.0.5 and every service",
		"ipv4 with port":   gatePadding + "against 10.0.0.5:8443 and every service",
		"localhost port":   gatePadding + "on localhost:3000 before and after reload",
		"absolute path":    gatePadding + "under /app/data/core for secrets",
		"targetless short": "[targetless] summarize the notes",
		"targetless long":  "[targetless] " + gatePadding + "into a ranked hypothesis list",
	}
	for name, goal := range cases {
		if err := goalGateCheck(goal); err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
		}
	}
}

func TestGoalGateRejectsAmbiguousGoals(t *testing.T) {
	cases := map[string]string{
		"empty":                "",
		"too short":            "audit the site",
		"short but targeted":   "check https://x.test", // length floor precedes target detection
		"long without target":  strings.Repeat(gatePadding, 2),
		"long prose no target": strings.Repeat("do a thorough security review of everything and report anything interesting. ", 2),
	}
	for name, goal := range cases {
		if err := goalGateCheck(goal); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// The length floor is inclusive at 80 bytes; below it the short-goal message
// wins even when a target is present.
func TestGoalGateLengthBoundary(t *testing.T) {
	short := strings.Repeat("a", 50)
	if err := goalGateCheck(short + " https://x.test"); err == nil {
		t.Fatal("short targeted goal accepted")
	} else if !strings.Contains(err.Error(), "80") {
		t.Fatalf("short goal message=%q", err)
	}

	// Exactly the floor, no target form: the missing-target message wins.
	exact := strings.Repeat("a", goalMinLen)
	err := goalGateCheck(exact)
	if err == nil {
		t.Fatal("long target-less goal accepted")
	}
	if strings.Contains(err.Error(), "80") {
		t.Fatalf("target error rendered as a length error: %q", err)
	}
}

// A targetless marker anywhere in the text opts out, regardless of length.
func TestGoalGateTargetlessMarker(t *testing.T) {
	for _, goal := range []string{"[targetless]", "analyze [targetless] this", "  [targetless] x  "} {
		if err := goalGateCheck(goal); err != nil {
			t.Errorf("%q: %v", goal, err)
		}
	}
}
