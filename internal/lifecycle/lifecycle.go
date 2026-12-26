// Package lifecycle owns detached goroutines so shutdown can stop admission, cancel, and
// join them before the database closes.
package lifecycle

import (
	"context"
	"sync"
	"time"

	"message-consolidator/internal/safego"
	"message-consolidator/logger"
)

// Owner accepts detached jobs until closed; Done closes once it is closed and every accepted job returned.
type Owner struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	closed bool
	active int
}

// New returns an Owner that stops accepting and cancels its jobs when root is cancelled.
func New(root context.Context) *Owner {
	ctx, cancel := context.WithCancel(root)
	o := &Owner{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	context.AfterFunc(ctx, o.Close)
	return o
}

// Close stops admission without cancelling running jobs. Safe to call repeatedly.
func (o *Owner) Close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closeLocked()
}

func (o *Owner) closeLocked() {
	if o.closed {
		return
	}
	o.closed = true
	if o.active == 0 {
		close(o.done)
	}
}

func (o *Owner) Done() <-chan struct{} {
	return o.done
}

func (o *Owner) admit() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	// Why: AfterFunc closes asynchronously, so a cancelled root must also reject here.
	if o.ctx.Err() != nil {
		o.closeLocked()
	}
	if o.closed {
		return false
	}
	o.active++
	return true
}

func (o *Owner) finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.active--
	if o.closed && o.active == 0 {
		close(o.done)
	}
}

// Go runs fn in an owned, panic-isolated goroutine and reports whether it was accepted.
// fn's context keeps ctx's values but only the owner, or a positive timeout, cancels it.
func (o *Owner) Go(ctx context.Context, name string, timeout time.Duration, fn func(context.Context)) bool {
	if !o.admit() {
		logger.Warnf("[LIFECYCLE] rejected job %q: shutting down", name)
		return false
	}
	jobCtx, cancel := detach(ctx, timeout)
	stop := context.AfterFunc(o.ctx, cancel) //nolint:contextcheck // The owner, not the caller, controls cancellation.
	go func() {
		defer o.finish()
		defer cancel()
		defer stop()
		defer safego.Recover(name)
		fn(jobCtx)
	}()
	return true
}

func detach(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(context.WithoutCancel(ctx), timeout)
	}
	return context.WithCancel(context.WithoutCancel(ctx))
}

// Drain stops admission, lets jobs finish for up to grace, then cancels the rest and joins them within ctx.
func (o *Owner) Drain(ctx context.Context, grace time.Duration) error {
	o.Close()
	defer o.cancel()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		logger.Warnf("[LIFECYCLE] jobs still running after %v, cancelling", grace)
		o.cancel()
	}
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
