package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"codemap/config"
	"codemap/scanner"
)

// sessionStartReserve is the part of the hook timeout kept back to assemble
// and print what is ready.
func sessionStartReserve(timeout time.Duration) time.Duration {
	return min(timeout/8, time.Second)
}

// partOfRemaining bounds one step to half of the time ctx has left, so a slow
// step cannot use up the time of the ones after it. No deadline: no bound.
func partOfRemaining(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Until(deadline)/2)
}

// runUntil runs cmd and reports whether ctx ended first; cmd is then killed.
func runUntil(ctx context.Context, cmd *exec.Cmd) (stopped bool) {
	cmd.WaitDelay = killedRenderWait
	if cmd.Start() != nil {
		return false
	}
	release := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	_ = cmd.Wait()
	return !release()
}

// sessionTree renders the session-start tree until time runs short. Fitting
// the output cap can take one render per depth and lean level, and each one
// scans the repo again.
type sessionTree struct {
	ctx      context.Context
	render   func(ctx context.Context, depth int, lean string) (string, error)
	rendered map[string]string
	slowest  time.Duration
	short    bool // a render was skipped or stopped for lack of time
}

func newSessionTree(ctx context.Context, render func(ctx context.Context, depth int, lean string) (string, error)) *sessionTree {
	return &sessionTree{ctx: ctx, render: render, rendered: map[string]string{}}
}

// at returns the tree at depth and lean, or "" with short set when there is no
// time left for it and for the shallow tree that would replace it.
func (t *sessionTree) at(depth int, lean string) string {
	key := fmt.Sprintf("%d/%s", depth, lean)
	if out, ok := t.rendered[key]; ok {
		return out
	}
	if deadline, ok := t.ctx.Deadline(); t.short || (ok && time.Until(deadline) < 2*t.slowest) {
		t.short = true
		return ""
	}
	return t.run(key, depth, lean)
}

func (t *sessionTree) run(key string, depth int, lean string) string {
	started := time.Now()
	out, err := t.render(t.ctx, depth, lean)
	t.slowest = max(t.slowest, time.Since(started))
	if err != nil && t.ctx.Err() != nil {
		t.short = true
		return ""
	}
	t.rendered[key] = out + "\n"
	return t.rendered[key]
}

// shallow returns the smallest tree there is still time for, and a line that
// says what it is and how to get the full one.
func (t *sessionTree) shallow(root string, projCfg config.ProjectConfig) (tree, notice string) {
	const key = "1/2"
	tree, ok := t.rendered[key]
	if !ok && t.ctx.Err() == nil {
		tree = t.run(key, 1, "2")
	}
	if tree != "" {
		return tree, "(tree limited to depth 1 by the hook's time limit; run `codemap .` for the full tree)\n\n"
	}
	return topLevelEntries(root, projCfg), "(top-level entries only: the tree was not ready within the hook's time limit; run `codemap .` for it)\n\n"
}

// topLevelEntries lists root's directories, then its files, without a scan.
func topLevelEntries(root string, projCfg config.ProjectConfig) string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	gitCache := scanner.NewGitIgnoreCache(root)
	gitCache.EnsureDir(root)
	var dirs, files strings.Builder
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(root, name)
		if entry.IsDir() {
			// A "dir/" pattern matches what is in the directory, not its own path.
			path = filepath.Join(path, ".codemap-probe")
		}
		if name == ".git" || gitCache.ShouldIgnore(path) {
			continue
		}
		if entry.IsDir() {
			fmt.Fprintf(&dirs, "  %s/\n", name)
		} else if scanner.MatchesFilters(name, filepath.Ext(name), projCfg.Only, projCfg.Exclude) {
			fmt.Fprintf(&files, "  %s\n", name)
		}
	}
	return dirs.String() + files.String()
}
