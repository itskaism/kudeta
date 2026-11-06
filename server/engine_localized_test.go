// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

// User-facing engine errors are Korean while internal tool errors may stay
// English. These checks pin the messages an HTTP caller can observe.

func TestControlWorkMissingWorkErrorIsLocalized(t *testing.T) {
	engine := NewEngine(nil)
	err := engine.ControlWork(context.Background(), 99, "pause")
	if err == nil {
		t.Fatal("control work without a live handle returned nil")
	}
	if !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("error does not wrap errWorkControlConflict: %v", err)
	}
	assertKoreanError(t, "control_work_no_running", err.Error())
}

func TestControlWorkBusyErrorIsLocalized(t *testing.T) {
	engine := NewEngine(nil)
	workCtx, cancelWork := context.WithCancelCause(context.Background())
	engine.registerWork(7, cancelWork)

	first := make(chan error, 1)
	go func() { first <- engine.ControlWork(context.Background(), 7, "pause") }()
	<-workCtx.Done()

	err := engine.ControlWork(context.Background(), 7, "cancel")
	if !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("busy error lost the sentinel: %v", err)
	}
	assertKoreanError(t, "work_control_busy", err.Error())

	_, complete := engine.detachWork(7)
	complete(nil)
	if err := <-first; err != nil {
		t.Fatalf("first controller: %v", err)
	}
}

func TestControlWorkWaitErrorIsLocalized(t *testing.T) {
	engine := NewEngine(nil)
	_, cancelWork := context.WithCancelCause(context.Background())
	engine.registerWork(8, cancelWork)

	waitCtx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	err := engine.ControlWork(waitCtx, 8, "pause")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait error = %v, want deadline exceeded", err)
	}
	assertKoreanError(t, "work_control_wait", err.Error())

	_, complete := engine.detachWork(8)
	complete(nil)
}

func TestDetachedIntentErrorsAreLocalized(t *testing.T) {
	if err := fmt.Errorf(errDetachedWorkerNotReady); err == nil {
		t.Fatal("empty error template")
	}
	assertKoreanError(t, "detached_worker_not_ready", errDetachedWorkerNotReady)

	conflict := fmt.Errorf(errIntentCtrlStateConflictFmt, db.ErrIntentStateConflict)
	if !errors.Is(conflict, db.ErrIntentStateConflict) {
		t.Fatalf("state conflict lost its sentinel: %v", conflict)
	}
	assertKoreanError(t, "detached_state_conflict", conflict.Error())
}

func TestControlWorkRejectsUnknownAction(t *testing.T) {
	engine := NewEngine(nil)
	err := engine.ControlWork(context.Background(), 1, "restart")
	if err == nil {
		t.Fatal("unknown action accepted")
	}
	if errors.Is(err, errWorkControlConflict) {
		t.Fatalf("unknown action reported as a control conflict: %v", err)
	}
}
