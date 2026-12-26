package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestShutdownLifecycleWaitsForProducers(t *testing.T) {
	for _, phase := range []string{"scanner", "clients", "boot", "notion"} {
		t.Run(phase, func(t *testing.T) {
			rec := &callRecorder{}
			steps := newRecordedSteps(rec, nil, closedChan())
			block := make(chan struct{})
			defer close(block)
			switch phase {
			case "scanner":
				steps.backgroundDone = block
			case "clients":
				steps.disconnectClients = func(context.Context) error { <-block; return nil }
			case "boot":
				steps.bootDone = block
			case "notion":
				steps.notionDone = block
			}
			err := runShutdown(steps, 20*time.Millisecond)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected deadline, got %v", err)
			}
			for _, name := range []string{"notionFlush", "flush", "closeDB"} {
				if rec.indexOf(name) >= 0 {
					t.Errorf("%s ran while %s was blocked", name, phase)
				}
			}
		})
	}
}

func TestShutdownStopsOnPhaseFailure(t *testing.T) {
	for _, phase := range []string{"clients", "notion", "memory"} {
		t.Run(phase, func(t *testing.T) {
			rec := &callRecorder{}
			steps := newRecordedSteps(rec, nil, closedChan())
			fail := func(context.Context) error { return errors.New("phase failure") }
			switch phase {
			case "clients":
				steps.disconnectClients = fail
			case "notion":
				steps.notionFlush = fail
			case "memory":
				steps.flush = fail
			}
			if err := runShutdown(steps, time.Second); err == nil {
				t.Fatal("expected failure")
			}
			if rec.indexOf("closeDB") >= 0 {
				t.Fatal("database closed after failure")
			}
		})
	}
}
