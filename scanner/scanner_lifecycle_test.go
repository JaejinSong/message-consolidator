package scanner

import (
	"context"
	"sync"
	"testing"
	"time"

	"message-consolidator/internal/lifecycle"
)

func TestDetachedJobsStayWithTheirOwner(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	owner := lifecycle.New(root)
	ctx := context.WithValue(context.Background(), lifecycleContextKey{}, owner)
	entered, release := make(chan struct{}), make(chan struct{})
	accepted := startDetached(ctx, func(jobCtx context.Context) {
		// Why: a job spawned by a detached job must land on the same owner, not the package global.
		if !startDetached(jobCtx, func(context.Context) { close(entered); <-release }) {
			t.Error("nested job rejected")
		}
	})
	if !accepted {
		t.Fatal("job rejected")
	}
	<-entered
	cancel()
	if startDetached(ctx, func(context.Context) { t.Error("rejected job ran") }) {
		t.Fatal("job accepted after shutdown")
	}
	select {
	case <-owner.Done():
		t.Fatal("done closed before nested job returned")
	default:
	}
	close(release)
	select {
	case <-owner.Done():
	case <-time.After(time.Second):
		t.Fatal("job did not drain")
	}
}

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
