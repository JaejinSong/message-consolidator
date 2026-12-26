package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"message-consolidator/types"
)

func TestWANotionShutdownFlushAfterProducer(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	l := newTestLogger(t, srv)
	l.Receive("e", "j", types.RawMessage{Text: "before", Timestamp: time.Now()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Start(ctx); close(done) }()
	cancel()
	<-done
	l.Receive("e", "j", types.RawMessage{Text: "last", Timestamp: time.Now()})
	if requests != 0 {
		t.Fatal("cancellation flushed before producers stopped")
	}
	if err := l.Flush(context.Background()); err == nil {
		t.Fatal("expected flush error")
	}
	if requests == 0 {
		t.Fatal("last message was not attempted")
	}
}
