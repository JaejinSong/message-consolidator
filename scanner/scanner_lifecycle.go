package scanner

import (
	"context"
	"sync"

	"message-consolidator/internal/safego"
)

type scannerLifecycle struct {
	mu     sync.Mutex
	root   context.Context
	closed bool
	active int
	done   chan struct{}
}

type lifecycleContextKey struct{}

var scannerLifecycleState struct {
	sync.RWMutex
	current *scannerLifecycle
}

func newScannerLifecycle(root context.Context) *scannerLifecycle {
	l := &scannerLifecycle{root: root, done: make(chan struct{})}
	context.AfterFunc(root, l.close)
	return l
}

func (l *scannerLifecycle) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.closed = true
		if l.active == 0 {
			close(l.done)
		}
	}
}

func (l *scannerLifecycle) finish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active--
	if l.closed && l.active == 0 {
		close(l.done)
	}
}

func (l *scannerLifecycle) start(ctx context.Context, fn func(context.Context)) bool {
	l.mu.Lock()
	if l.closed || l.root.Err() != nil {
		if !l.closed {
			l.closed = true
			if l.active == 0 {
				close(l.done)
			}
		}
		l.mu.Unlock()
		return false
	}
	l.active++
	l.mu.Unlock()
	jobCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), slackCompletionDispatchTimeout)
	stop := context.AfterFunc(l.root, cancel) //nolint:contextcheck // Preserve scan values while process shutdown owns cancellation.
	go func() {
		defer l.finish()
		defer cancel()
		defer stop()
		defer safego.Recover("scanner-detached")
		fn(context.WithValue(jobCtx, lifecycleContextKey{}, l))
	}()
	return true
}

func startDetached(ctx context.Context, fn func(context.Context)) bool {
	l, _ := ctx.Value(lifecycleContextKey{}).(*scannerLifecycle)
	if l == nil {
		scannerLifecycleState.RLock()
		l = scannerLifecycleState.current
		scannerLifecycleState.RUnlock()
	}
	if l == nil {
		return false
	}
	return l.start(ctx, fn)
}

func StartManualScan(ctx context.Context, email, lang string) bool {
	return startDetached(ctx, func(jobCtx context.Context) {
		var wg sync.WaitGroup
		Scan(jobCtx, email, lang, &wg)
		wg.Wait()
	})
}
