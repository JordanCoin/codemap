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

// diffShare is what the hub step leaves for the branch's changes, which cost
// little once the graph is there.
const diffShare = time.Second

// allButLast bounds one step to the time ctx has left minus share, or minus a
// quarter of it when that is less. No deadline: no bound.
func allButLast(ctx context.Context, share time.Duration) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	left := time.Until(deadline)
	return context.WithTimeout(ctx, left-min(share, left/4))
}

// gitWithin is a git command that ends with ctx: past the hook's limit even a
// finished map is lost, so no late step may outlive it.
func gitWithin(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = killedRenderWait
	return cmd
}

// lastMoment outlives ctx by a fraction of the time kept back for printing.
func lastMoment(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline.Add(200*time.Millisecond))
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
		if gitCache.ShouldIgnore(path) {
			continue
		}
		if entry.IsDir() {
			// The scan never enters these, so the tree would not show them.
			if scanner.IgnoredDirs[name] || scanner.IsNestedGitRepo(filepath.Join(root, name)) ||
				!scanner.MatchesFilters(name+"/.codemap-probe", "", nil, projCfg.Exclude) {
				continue
			}
			fmt.Fprintf(&dirs, "  %s/\n", name)
		} else if scanner.MatchesFilters(name, filepath.Ext(name), projCfg.Only, projCfg.Exclude) {
			fmt.Fprintf(&files, "  %s\n", name)
		}
	}
	return dirs.String() + files.String()
}
