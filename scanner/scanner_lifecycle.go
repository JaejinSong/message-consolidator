package scanner

import (
	"context"
	"sync"

	"message-consolidator/internal/lifecycle"
)

type lifecycleContextKey struct{}

var scannerLifecycleState struct {
	sync.RWMutex
	current *lifecycle.Owner
}

func startOwned(ctx context.Context, owner *lifecycle.Owner, fn func(context.Context)) bool {
	return owner.Go(ctx, "scanner-detached", slackCompletionDispatchTimeout, func(jobCtx context.Context) {
		fn(context.WithValue(jobCtx, lifecycleContextKey{}, owner))
	})
}

func startDetached(ctx context.Context, fn func(context.Context)) bool {
	owner, _ := ctx.Value(lifecycleContextKey{}).(*lifecycle.Owner)
	if owner == nil {
		scannerLifecycleState.RLock()
		owner = scannerLifecycleState.current
		scannerLifecycleState.RUnlock()
	}
	if owner == nil {
		return false
	}
	return startOwned(ctx, owner, fn)
}

func StartManualScan(ctx context.Context, email, lang string) bool {
	return startDetached(ctx, func(jobCtx context.Context) {
		var wg sync.WaitGroup
		Scan(jobCtx, email, lang, &wg)
		wg.Wait()
	})
}
