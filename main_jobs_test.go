package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"message-consolidator/internal/lifecycle"
)

const jobTestWait = 5 * time.Second

func TestRunShutdown_JoinsDetachedJobsBeforeClosingDB(t *testing.T) {
	r := &callRecorder{}
	root, cancel := context.WithCancel(context.Background())
	interruptible, drained := lifecycle.New(root), lifecycle.New(context.Background())
	release, releaseReport, drainedStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	interruptible.Go(context.Background(), "report", 0, func(ctx context.Context) {
		<-ctx.Done()
		<-releaseReport
		r.add("reportCancelled")
	})

	steps := newRecordedSteps(r, nil, closedChan())
	steps.cancelBackground = cancel
	// Why: a handler finishing during the HTTP drain must still be able to start its job.
	steps.drainHTTP = func(ctx context.Context) error {
		if !drained.Go(ctx, "correction", 0, func(ctx context.Context) {
			close(drainedStarted)
			<-release
			if ctx.Err() != nil {
				t.Error("drained job was cancelled")
			}
			r.add("correctionSaved")
		}) {
			t.Error("job rejected while HTTP was draining")
		}
		return nil
	}
	steps.interruptibleDone = interruptible.Done()
	steps.drainJobs = drainJobs(drained)

	result := make(chan error, 1)
	go func() { result <- runShutdown(steps, jobTestWait) }()
	<-drainedStarted
	time.Sleep(20 * time.Millisecond)
	if r.indexOf("flush") >= 0 || r.indexOf("closeDB") >= 0 {
		t.Fatalf("shutdown did not wait for the running job: %v", r.snapshot())
	}
	// Why: finishing the drained job first proves shutdown also waits for the cancelled one.
	close(release)
	time.Sleep(20 * time.Millisecond)
	if r.indexOf("flush") >= 0 || r.indexOf("closeDB") >= 0 {
		t.Fatalf("shutdown did not wait for the cancelled job: %v", r.snapshot())
	}
	close(releaseReport)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	closed := r.indexOf("closeDB")
	for _, job := range []string{"reportCancelled", "correctionSaved"} {
		if i := r.indexOf(job); i < 0 || i > closed {
			t.Errorf("%s must precede closeDB: %v", job, r.snapshot())
		}
	}
	if drained.Go(context.Background(), "late", 0, func(context.Context) {}) {
		t.Error("job accepted after shutdown")
	}
}

func TestRunShutdown_JobIgnoringCancellationCannotExceedBudget(t *testing.T) {
	for _, kind := range []string{"interruptible", "drained"} {
		t.Run(kind, func(t *testing.T) {
			r := &callRecorder{}
			root, cancel := context.WithCancel(context.Background())
			owner := lifecycle.New(root)
			release := make(chan struct{})
			defer close(release)
			owner.Go(context.Background(), "stubborn", 0, func(context.Context) { <-release })

			steps := newRecordedSteps(r, nil, closedChan())
			steps.cancelBackground = cancel
			if kind == "interruptible" {
				steps.interruptibleDone = owner.Done()
			} else {
				steps.drainJobs = drainJobs(owner)
			}
			start := time.Now()
			if err := runShutdown(steps, 30*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want deadline exceeded", err)
			}
			if elapsed := time.Since(start); elapsed > jobTestWait {
				t.Fatalf("shutdown took %v", elapsed)
			}
			if r.indexOf("closeDB") >= 0 {
				t.Fatal("database closed under a running job")
			}
		})
	}
}
