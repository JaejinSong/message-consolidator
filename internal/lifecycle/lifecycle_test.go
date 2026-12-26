package lifecycle

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

const testWait = 5 * time.Second

type testKey struct{}

func isDone(o *Owner) bool {
	select {
	case <-o.Done():
		return true
	default:
		return false
	}
}

func waitDone(t *testing.T, o *Owner) {
	t.Helper()
	select {
	case <-o.Done():
	case <-time.After(testWait):
		t.Fatal("owner did not drain")
	}
}

func TestRootCancelCancelsJobRejectsNewOnesAndWaits(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	o := New(root)
	entered, release := make(chan context.Context, 1), make(chan struct{})
	caller, stopCaller := context.WithCancel(context.WithValue(context.Background(), testKey{}, "value"))
	if !o.Go(caller, "job", 0, func(ctx context.Context) { entered <- ctx; <-release }) {
		t.Fatal("job rejected")
	}
	job := <-entered
	stopCaller()
	if job.Err() != nil || job.Value(testKey{}) != "value" {
		t.Fatal("caller cancellation or values propagated incorrectly")
	}
	cancel()
	<-job.Done()
	if o.Go(context.Background(), "late", 0, func(context.Context) { t.Error("rejected job ran") }) {
		t.Fatal("job accepted after root cancellation")
	}
	if isDone(o) {
		t.Fatal("done closed before job returned")
	}
	close(release)
	waitDone(t, o)
}

func TestCloseRejectsNewJobsWithoutCancellingRunningOnes(t *testing.T) {
	o := New(context.Background())
	entered, release := make(chan context.Context, 1), make(chan struct{})
	o.Go(context.Background(), "job", 0, func(ctx context.Context) { entered <- ctx; <-release })
	job := <-entered
	o.Close()
	o.Close()
	if job.Err() != nil {
		t.Fatal("Close cancelled a running job")
	}
	if o.Go(context.Background(), "late", 0, func(context.Context) { t.Error("rejected job ran") }) {
		t.Fatal("job accepted after Close")
	}
	close(release)
	waitDone(t, o)
}

func TestJobTimeoutAndPanicStillFinish(t *testing.T) {
	o := New(context.Background())
	o.Go(context.Background(), "slow", time.Millisecond, func(ctx context.Context) { <-ctx.Done() })
	o.Go(context.Background(), "panics", 0, func(context.Context) { panic("boom") })
	o.Close()
	waitDone(t, o)
}

func TestDrainLetsJobFinishWithinGrace(t *testing.T) {
	o := New(context.Background())
	entered := make(chan struct{})
	var jobErr error
	o.Go(context.Background(), "job", 0, func(ctx context.Context) {
		close(entered)
		time.Sleep(20 * time.Millisecond)
		jobErr = ctx.Err()
	})
	<-entered
	if err := o.Drain(context.Background(), testWait); err != nil {
		t.Fatal(err)
	}
	if jobErr != nil {
		t.Fatalf("job was cancelled inside grace: %v", jobErr)
	}
}

func TestDrainCancelsJobAfterGrace(t *testing.T) {
	o := New(context.Background())
	o.Go(context.Background(), "job", 0, func(ctx context.Context) { <-ctx.Done() })
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	if err := o.Drain(ctx, time.Millisecond); err != nil {
		t.Fatal(err)
	}
}

func TestDrainStopsAtBudgetWhenJobIgnoresCancellation(t *testing.T) {
	o := New(context.Background())
	release := make(chan struct{})
	o.Go(context.Background(), "stubborn", 0, func(context.Context) { <-release })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := o.Drain(ctx, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	close(release)
	waitDone(t, o)
}

func TestConcurrentAdmissionDrainsAcceptedJobs(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	o := New(root)
	var admissions, jobs sync.WaitGroup
	release := make(chan struct{})
	for range 100 {
		admissions.Add(1)
		go func() {
			defer admissions.Done()
			jobs.Add(1)
			if !o.Go(context.Background(), "job", 0, func(context.Context) { defer jobs.Done(); <-release }) {
				jobs.Done()
			}
		}()
	}
	cancel()
	admissions.Wait()
	close(release)
	jobs.Wait()
	waitDone(t, o)
}

func TestInstallSwapsOwnersAndReturnsPrevious(t *testing.T) {
	next := Jobs{Interruptible: New(context.Background()), Drained: New(context.Background())}
	previous := Install(next)
	defer Install(previous)
	if Interruptible() != next.Interruptible || Drained() != next.Drained {
		t.Fatal("installed owners are not current")
	}
	if previous.Interruptible == nil || previous.Drained == nil {
		t.Fatal("default owners missing")
	}
}
