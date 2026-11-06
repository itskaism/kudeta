// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import "testing"

func TestAdmitPausedPreconditions(t *testing.T) {
	terminal := &Task{ID: "done", Status: "done", Paused: true}
	running := &Task{ID: "live"}
	manager := &Manager{tasks: map[string]*Task{"done": terminal, "live": running}}
	s := &Server{m: manager, engine: &Engine{}}

	if _, err := s.admitPausedTask(terminal); err == nil {
		t.Fatal("terminal task admitted")
	}
	if _, err := s.admitPausedTask(running); err == nil {
		t.Fatal("unpaused task admitted")
	}
}
