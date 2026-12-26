package channels

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types/events"
)

func TestWAShutdownWaitsForCallback(t *testing.T) {
	m := NewWAManager()
	entered, release := make(chan struct{}), make(chan struct{})
	m.OnLoggedOut = func(string) { close(entered); <-release }
	go m.handleEvent("e", nil, &events.LoggedOut{})
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := m.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v", err)
	}
	close(release)
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestTelegramShutdownRejectsNewClient(t *testing.T) {
	m := NewTelegramManager()
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.startClient("e", TelegramCreds{}, "", false); err == nil {
		t.Fatal("start accepted after shutdown")
	}
}

func TestTelegramShutdownWaitsForEveryGeneration(t *testing.T) {
	m := NewTelegramManager()
	ctx, cancel := context.WithCancel(context.Background())
	state := &tgAuthState{cancel: cancel, joined: make(chan struct{})}
	m.running[state] = struct{}{}
	deadline, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := m.Shutdown(deadline); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v", err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("generation was not cancelled")
	}
	close(state.joined)
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
