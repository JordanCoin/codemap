package cmd

import (
	"context"
	"path/filepath"
	"strconv"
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
	payload := []byte(`{"source":"compact","transcript_path":` + strconv.Quote(filepath.Join(t.TempDir(), "missing.jsonl")) + `}`)
	for range 20 {
		ctx, cancel := context.WithCancel(context.Background())
		facts := startCompactFacts(ctx, payload, nil)
		time.Sleep(20 * time.Millisecond)
		cancel()
		if got := facts(); !strings.Contains(got, "could not be read") {
			t.Fatalf("ready facts were dropped: %q", got)
		}
	}
}
