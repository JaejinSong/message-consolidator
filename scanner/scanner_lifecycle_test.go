package scanner

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLifecycleWaitsForDetachedJob(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	l := newScannerLifecycle(root)
	entered, release := make(chan context.Context, 1), make(chan struct{})
	scan, stopScan := context.WithCancel(context.WithValue(context.Background(), lifecycleTestKey{}, "value"))
	if !l.start(scan, func(ctx context.Context) { entered <- ctx; <-release }) {
		t.Fatal("job rejected")
	}
	job := <-entered
	stopScan()
	if job.Err() != nil || job.Value(lifecycleTestKey{}) != "value" {
		t.Fatal("scan cancellation or values propagated incorrectly")
	}
	cancel()
	<-job.Done()
	select {
	case <-l.done:
		t.Fatal("done closed before job returned")
	default:
	}
	if l.start(context.Background(), func(context.Context) { t.Error("rejected job ran") }) {
		t.Fatal("job accepted after shutdown")
	}
	close(release)
	select {
	case <-l.done:
	case <-time.After(time.Second):
		t.Fatal("job did not drain")
	}
}

type lifecycleTestKey struct{}

func TestBackgroundLoopDrainsBeforeDone(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	entered, release := make(chan struct{}), make(chan struct{})
	loop := &primeLoop{name: "test", traceName: "/test", runFn: func(context.Context, *sync.WaitGroup) { close(entered); <-release }}
	done := startBackgroundLoops(root, []*primeLoop{loop})
	<-entered
	cancel()
	select {
	case <-done:
		t.Fatal("done closed while loop running")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("loop did not drain")
	}
}

func TestLifecycleConcurrentAdmissionDrainsAcceptedJobs(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	l := newScannerLifecycle(root)
	var admissions sync.WaitGroup
	var jobs sync.WaitGroup
	release := make(chan struct{})
	for range 100 {
		admissions.Add(1)
		go func() {
			defer admissions.Done()
			jobs.Add(1)
			if !l.start(context.Background(), func(context.Context) { defer jobs.Done(); <-release }) {
				jobs.Done()
			}
		}()
	}
	cancel()
	admissions.Wait()
	close(release)
	jobs.Wait()
	select {
	case <-l.done:
	case <-time.After(time.Second):
		t.Fatal("accepted jobs did not drain")
	}
}
