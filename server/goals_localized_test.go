// SPDX-License-Identifier: AGPL-3.0-or-later
// Resume precondition messages stay Korean and are the ones admission returns.

package server

import "testing"

func TestResumeErrorsAreKorean(t *testing.T) {
	for label, msg := range map[string]string{
		"resume_terminal":   errGoalResumeTerminal,
		"resume_not_paused": errGoalResumeNotPaused,
	} {
		assertKoreanError(t, label, msg)
	}
}

func TestAdmitPausedPreconditions(t *testing.T) {
	terminal := &Task{ID: "done", Status: "done", Paused: true}
	running := &Task{ID: "live"}
	manager := &Manager{tasks: map[string]*Task{"done": terminal, "live": running}}
	s := &Server{m: manager, engine: &Engine{}}

	if _, err := s.admitPausedTask(terminal); err == nil || err.Error() != errGoalResumeTerminal {
		t.Fatalf("terminal err=%v", err)
	}
	if _, err := s.admitPausedTask(running); err == nil || err.Error() != errGoalResumeNotPaused {
		t.Fatalf("unpaused err=%v", err)
	}
}
