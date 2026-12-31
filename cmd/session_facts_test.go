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
