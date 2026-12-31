package cmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codemap/analysis"
	"codemap/config"
	"codemap/scanner"
	"codemap/watch"
)

// Fitting the output cap tries several trees; the repo is read for one of them.
func TestTreeViewBuildsTheGraphOnceForEveryRender(t *testing.T) {
	builds := stubTreeGraph(t, func(ctx context.Context) error { return nil })
	view := scanTreeView(context.Background(), makeRepoOnBranch(t, "main"), config.ProjectConfig{})
	view.addHubs(context.Background())
	view.addLineCounts(context.Background())
	for depth := 1; depth < 4; depth++ {
		for _, lean := range []string{"", "1", "2", treeLeanDirsOnly} {
			if view.at(depth, lean) == "" {
				t.Fatalf("empty tree at depth %d, lean %q", depth, lean)
			}
		}
	}
	if builds.Load() != 1 {
		t.Fatalf("graph built %d times, want 1", builds.Load())
	}
}

// stubTreeGraph replaces the graph build with fn and counts its calls.
func stubTreeGraph(t *testing.T, fn func(context.Context) error) *atomic.Int32 {
	t.Helper()
	builds, orig := new(atomic.Int32), buildTreeGraph
	t.Cleanup(func() { buildTreeGraph = orig })
	buildTreeGraph = func(ctx context.Context, _ string, _ scanner.Filters) (*scanner.FileGraph, error) {
		builds.Add(1)
		return &scanner.FileGraph{}, fn(ctx)
	}
	return builds
}

// The whole path from the hook's time limit to the graph build: a graph that
// takes longer than the limit costs the hub marks, never the tree.
func TestSessionStartPrintsTheTreeWhenTheGraphOutlastsTheTimeout(t *testing.T) {
	root := makeRepoOnBranch(t, "main")
	withHookRuntimeStubs(t, nil, nil, func(string) bool { return true }, func(time.Duration) {})
	builds := stubTreeGraph(t, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	for i, codex := range []string{"", "1"} {
		t.Setenv("CODEX", codex)
		var hookErr error
		out := captureOutput(func() {
			withStdinInput(t, `{"session_id":"s"}`, func() { hookErr = RunHookWithTimeout("session-start", root, 4*time.Second) })
		})
		if hookErr != nil {
			t.Fatalf("CODEX=%q: %v", codex, hookErr)
		}
		// The hook leaves the build running, and the stub must outlive it.
		for wait := time.Now().Add(10 * time.Second); int(builds.Load()) <= i; time.Sleep(time.Millisecond) {
			if time.Now().After(wait) {
				t.Fatalf("CODEX=%q: the graph build never started", codex)
			}
		}
		if codex == "1" {
			var envelope struct {
				HookSpecificOutput struct{ AdditionalContext string }
			}
			if err := json.Unmarshal([]byte(out), &envelope); err != nil {
				t.Fatalf("not one envelope: %v\n%s", err, out)
			}
			out = envelope.HookSpecificOutput.AdditionalContext
		}
		for _, want := range []string{"Project Context", "main.go", "No ⭐️ hub marks: " + hubsNotReady} {
			if !strings.Contains(out, want) {
				t.Errorf("CODEX=%q: output lacks %q:\n%s", codex, want, out)
			}
		}
	}
}

func TestSubagentFallbackHasDirectoriesAndNamesTheMissingHubs(t *testing.T) {
	root := makeRepoOnBranch(t, "main")
	if err := os.Mkdir(filepath.Join(root, "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(root, "svc", name), []byte("package svc\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := renderSubagentFallback(context.Background(), root)
	if !strings.Contains(out, "svc/ (") || !strings.Contains(out, hubsNotReady) {
		t.Fatalf("fallback after a scan:\n%s", out)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	out = renderSubagentFallback(ended, root)
	if !strings.Contains(out, "  svc/\n") || !strings.Contains(out, "top-level entries only") {
		t.Fatalf("fallback without a scan:\n%s", out)
	}
}

// A host may leave the pipe open after the payload.
func TestReadHookPayloadDoesNotWaitForTheEndOfStdin(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() { os.Stdin = orig; writer.Close(); reader.Close() })
	if _, err := writer.WriteString(`{"session_id":"open"}`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if id, err := hookSessionIDFromStdinContext(ctx); err != nil || id != "open" {
		t.Fatalf("session id = %q, %v", id, err)
	}
}

func TestTopLevelEntriesListsWhatTheTreeWould(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".git", ".codemap", "node_modules", "src", "ignored", "excluded", "nested/.git"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{".gitignore": "ignored/\n", "main.go": "", "notes.txt": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := topLevelEntries(root, config.ProjectConfig{Only: []string{"go"}, Exclude: []string{"excluded"}})
	if got != "  src/\n  main.go\n" {
		t.Fatalf("topLevelEntries() = %q", got)
	}
}

func TestPartOfRemaining(t *testing.T) {
	ctx, cancel := partOfRemaining(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("a context without a deadline got one")
	}
	parent, cancelParent := context.WithTimeout(context.Background(), time.Hour)
	defer cancelParent()
	half, cancelHalf := partOfRemaining(parent)
	defer cancelHalf()
	if deadline, _ := half.Deadline(); time.Until(deadline) > 30*time.Minute {
		t.Fatalf("got %s, want at most half an hour", time.Until(deadline))
	}
}

// With no time left the hook must still print the project's context.
func TestSessionStartPastItsDeadlineStillPrintsContext(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := makeGitRepo(t)
	if err := os.Mkdir(filepath.Join(root, "service"), 0o755); err != nil {
		t.Fatal(err)
	}
	withHookRuntimeStubs(t, nil, nil, func(string) bool { return true }, func(time.Duration) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var hookErr error
	out := captureOutput(func() { hookErr = hookSessionStartContext(ctx, root) })
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	for _, want := range []string{"Project Context", "  service/\n", "top-level entries only"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A daemon started before the auto config existed holds a graph every reader
// rejects, so each session would build its own.
func TestDaemonGraphUnusable(t *testing.T) {
	root, now := makeRepoOnBranch(t, "main"), time.Now()
	unfiltered := config.Load(root)
	RefreshAutoConfig(root)
	for _, tt := range []struct {
		name   string
		cfg    config.ProjectConfig
		status watch.GraphLifecycle
		age    time.Duration
		want   bool
	}{
		{"current filters", config.Load(root), watch.GraphLifecycleAvailable, time.Hour, false},
		{"other filters", unfiltered, watch.GraphLifecycleAvailable, 0, true},
		{"other filters, over the size limit", unfiltered, watch.GraphLifecycleSkippedSize, 0, true},
		{"being rebuilt", config.Load(root), watch.GraphLifecycleStale, time.Second, false},
		{"stale and never rebuilt", config.Load(root), watch.GraphLifecycleStale, 2 * time.Minute, true},
	} {
		graph := watch.NewGraphState(root, tt.cfg, tt.status, now, []string{"main.go"})
		state := &watch.State{Graph: &graph, UpdatedAt: now.Add(-tt.age)}
		if got := daemonGraphUnusable(root, state, now); got != tt.want {
			t.Errorf("%s: unusable = %v, want %v", tt.name, got, tt.want)
		}
	}
	graph := watch.NewGraphState(root, config.Load(root), watch.GraphLifecycleAvailable, now, []string{"main.go"})
	graph.BuilderRevision = "older"
	if !daemonGraphUnusable(root, &watch.State{Graph: &graph, UpdatedAt: now}, now) {
		t.Error("a graph from another codemap version is usable")
	}
}

// A new daemon's first graph can outlast the hook. The last session's graph is
// then worth showing, with its date; it must never pass for the current one.
func TestAddHubsDatesTheLastGraphWhenTheNewOneIsNotReady(t *testing.T) {
	root := makeRepoOnBranch(t, "main")
	RefreshAutoConfig(root)
	cfg, built, count := config.Load(root), time.Now().Add(-time.Hour), 1
	graph := watch.NewGraphState(root, cfg, watch.GraphLifecycleAvailable, built, []string{"main.go"})
	writeWatchState(t, root, watch.State{
		UpdatedAt: built, FileCount: 1, ConfiguredFileCount: &count, Graph: &graph,
		Importers: map[string][]string{"main.go": {"a.go", "b.go", "c.go"}},
		Coverage:  scanner.GraphCoverage{Status: analysis.CoverageComplete},
	})
	builds := stubTreeGraph(t, func(context.Context) error { return nil })
	view := scanTreeView(context.Background(), root, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	view.addHubs(ctx)
	out := view.at(1, "")
	for _, want := range []string{"←3  main.go", "counts are from " + built.Format("2006-01-02 15:04") + ", the current graph was not ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("tree lacks %q:\n%s", want, out)
		}
	}
	if builds.Load() != 0 {
		t.Errorf("built %d graphs next to the daemon's", builds.Load())
	}
}
