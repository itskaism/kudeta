// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestControlWorkMissingWorkConflict(t *testing.T) {
	engine := NewEngine(nil)
	err := engine.ControlWork(context.Background(), 99, "pause")
	if err == nil {
		t.Fatal("control work without a live handle returned nil")
	}
	if !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("error does not wrap errWorkControlConflict: %v", err)
	}
}

func TestControlWorkBusyConflict(t *testing.T) {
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

	_, complete := engine.detachWork(7)
	complete(nil)
	if err := <-first; err != nil {
		t.Fatalf("first controller: %v", err)
	}
}

func TestControlWorkWaitDeadline(t *testing.T) {
	engine := NewEngine(nil)
	_, cancelWork := context.WithCancelCause(context.Background())
	engine.registerWork(8, cancelWork)

	waitCtx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	err := engine.ControlWork(waitCtx, 8, "pause")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait error = %v, want deadline exceeded", err)
	}

	_, complete := engine.detachWork(8)
	complete(nil)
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
