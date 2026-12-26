package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type callRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *callRecorder) add(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, name)
}

func (r *callRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *callRecorder) indexOf(name string) int {
	return slices.Index(r.snapshot(), name)
}

func newRecordedSteps(r *callRecorder, drainErr error, backgroundDone <-chan struct{}) shutdownSteps {
	return shutdownSteps{drainHTTP: func(context.Context) error { r.add("drain"); return drainErr }, cancelBackground: func() { r.add("cancel") }, backgroundDone: backgroundDone, disconnectClients: func(context.Context) error { r.add("disconnect"); return nil }, bootDone: closedChan(), notionDone: closedChan(), notionFlush: func(context.Context) error { r.add("notionFlush"); return nil }, interruptibleDone: closedChan(), drainJobs: func(context.Context) error { r.add("drainJobs"); return nil }, flush: func(context.Context) error { r.add("flush"); return nil }, closeDB: func() error { r.add("closeDB"); return nil }}
}

func closedChan() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func TestRunShutdown_RunsStepsInDocumentedOrder(t *testing.T) {
	r := &callRecorder{}
	if err := runShutdown(newRecordedSteps(r, nil, closedChan()), time.Second); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"cancel", "drain", "disconnect", "drainJobs", "notionFlush", "flush", "closeDB"} {
		if r.indexOf(name) != i {
			t.Fatalf("unexpected order: %v", r.snapshot())
		}
	}
}

func TestRunShutdown_WaitsForBackgroundDoneBeforeDisconnecting(t *testing.T) {
	r := &callRecorder{}
	done := make(chan struct{})
	steps := newRecordedSteps(r, nil, done)
	steps.cancelBackground = func() { r.add("cancel"); close(done) }
	if err := runShutdown(steps, time.Second); err != nil {
		t.Fatal(err)
	}
	if r.indexOf("disconnect") < 0 {
		t.Fatal("disconnect skipped")
	}
}

func TestRunShutdown_ContinuesWhenBackgroundNeverFinishes(t *testing.T) {
	r := &callRecorder{}
	if err := runShutdown(newRecordedSteps(r, nil, make(chan struct{})), 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	if r.indexOf("closeDB") >= 0 {
		t.Fatal("closed database with scanner running")
	}
}

func TestRunShutdown_ContinuesWhenDrainFails(t *testing.T) {
	r := &callRecorder{}
	if err := runShutdown(newRecordedSteps(r, errors.New("drain failed"), closedChan()), time.Second); err != nil {
		t.Fatal(err)
	}
	if r.indexOf("closeDB") < 0 {
		t.Fatal("closeDB skipped")
	}
}

func TestRunShutdown_CancelsBackgroundBeforeDrainStarts(t *testing.T) {
	r := &callRecorder{}
	steps := newRecordedSteps(r, nil, closedChan())
	steps.drainHTTP = func(ctx context.Context) error {
		if r.indexOf("cancel") < 0 {
			t.Error("cancel must precede drain")
		}
		<-ctx.Done()
		return ctx.Err()
	}
	if err := runShutdown(steps, 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	if r.indexOf("closeDB") >= 0 {
		t.Fatal("closed database after deadline")
	}
}
