package cmd

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCompactFactsSayWhenTimeRunsOut(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	// A FIFO-like slow read is not portable; an expired hook is the same path.
	got := startCompactFacts(ctx, []byte(`{"source":"compact","transcript_path":"/nowhere"}`), nil)()
	if !strings.Contains(got, "No session map") {
		t.Errorf("got %q", got)
	}
	if got := startCompactFacts(context.Background(), []byte(`{"source":"compact"}`), nil)(); !strings.Contains(got, "no transcript path") {
		t.Errorf("got %q", got)
	}
	if got := startCompactFacts(context.Background(), nil, nil)(); got != "" {
		t.Errorf("no payload: got %q", got)
	}
}

// A slow tree asks for the facts after their time is up; ready ones count.
func TestCompactFactsReadyInTimeSurviveASlowTree(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 100 {
		done := make(chan string, 1)
		done <- "ready"
		if got := awaitCompactFacts(ctx, done, time.Second); got != "ready" {
			t.Fatalf("ready facts were dropped: %q", got)
		}
	}
	if got := awaitCompactFacts(ctx, make(chan string), time.Second); !strings.Contains(got, "took longer than 1s") {
		t.Errorf("got %q", got)
	}
}
