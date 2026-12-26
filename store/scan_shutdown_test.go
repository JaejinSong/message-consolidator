package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFlushAllScanMetadataReturnsCancellation(t *testing.T) {
	const email = "shutdown-test@example.invalid"
	metadataMu.Lock()
	dirtyScanKeys[email+":source:target"] = true
	scanCache[email+":source:target"] = "1"
	metadataMu.Unlock()
	t.Cleanup(func() {
		metadataMu.Lock()
		delete(dirtyScanKeys, email+":source:target")
		delete(scanCache, email+":source:target")
		metadataMu.Unlock()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := FlushAllScanMetadata(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("flush error = %v", err)
	}
}

func TestScanRetryHonorsDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := retryScanMetadata(ctx, func() error { return errors.New("database is locked") })
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("retry took %v, error = %v", time.Since(start), err)
	}
}
