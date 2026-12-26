package cmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codemap/config"
)

func TestSessionTreeWithoutDeadlineRendersEachTreeOnce(t *testing.T) {
	renders := 0
	tree := newSessionTree(context.Background(), func(context.Context, int, string) (string, error) {
		renders++
		return "tree", nil
	})
	for range 2 {
		if got := tree.at(3, ""); got != "tree\n" {
			t.Fatalf("at() = %q", got)
		}
	}
	if renders != 1 || tree.short {
		t.Fatalf("renders = %d, short = %v; want 1, false", renders, tree.short)
	}
}

// The clock is not involved: the first render is recorded as slower than the
// time that is left, so every further full render must be skipped.
func TestSessionTreeKeepsTimeForTheShallowTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	var rendered []string
	tree := newSessionTree(ctx, func(_ context.Context, depth int, lean string) (string, error) {
		rendered = append(rendered, lean)
		return "lean " + lean, nil
	})
	tree.at(2, "")
	tree.slowest = 40 * time.Minute
	if got := tree.at(2, "1"); got != "" || !tree.short {
		t.Fatalf("at() = %q, short = %v; want no render and short", got, tree.short)
	}
	tree.at(1, "")
	got, notice := tree.shallow(t.TempDir(), config.ProjectConfig{})
	if got != "lean 2\n" || !strings.Contains(notice, "depth 1") {
		t.Fatalf("shallow() = %q, %q", got, notice)
	}
	if want := ",2"; strings.Join(rendered, ",") != want {
		t.Fatalf("rendered lean levels %q, want %q", strings.Join(rendered, ","), want)
	}
}

func TestSessionTreeStoppedRenderFallsBackToTopLevelEntries(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".git", "src", "ignored"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{".gitignore": "ignored/\n", "main.go": "", "notes.txt": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	tree := newSessionTree(ctx, func(context.Context, int, string) (string, error) {
		cancel()
		return "half a tr", errors.New("killed")
	})
	if got := tree.at(2, ""); got != "" || !tree.short {
		t.Fatalf("at() = %q, short = %v; want a stopped render dropped", got, tree.short)
	}
	got, notice := tree.shallow(root, config.ProjectConfig{Only: []string{"go"}})
	if got != "  src/\n  main.go\n" {
		t.Fatalf("shallow() = %q", got)
	}
	if !strings.Contains(notice, "top-level entries only") || !strings.Contains(notice, "codemap .") {
		t.Fatalf("notice = %q", notice)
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
