package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"codemap/config"
	"codemap/limits"
	"codemap/render"
	"codemap/scanner"
	"codemap/watch"
)

// hubsNotReady is the tree's hub note when the hook's time ran out first.
const hubsNotReady = "the dependency graph was not ready within the hook's time limit; run codemap --hubs"

// treeView is one scan of a repo that can be rendered at any depth and lean
// level. Hooks try several renders to fit their output cap, and reading the
// repo again for each one is what made them run out of time (#281).
type treeView struct {
	project    scanner.Project // LineCounts are applied per render
	lineCounts map[string]int
	filters    scanner.Filters
	scanNote   string // how this file list differs from a scan, if it does
	hiddenNote string
	rendered   map[string]string
}

// within runs fn aside and returns its result, or false when ctx ends first.
// fn then finishes unobserved, so a step that is slow to notice its context
// (one directory read on a stalled disk) cannot hold the hook.
func within[T any](ctx context.Context, fn func() T) (T, bool) {
	var zero T
	if ctx.Err() != nil {
		return zero, false
	}
	done := make(chan T, 1)
	go func() { done <- fn() }()
	select {
	case result := <-done:
		return result, true
	case <-ctx.Done():
		return zero, false
	}
}

// scanTreeFiles lists the tree's files; tests replace it.
var scanTreeFiles = scanner.ScanFilesBounded

// gitListNote is the tree's note when git's file list stood in for the scan.
const gitListNote = "Files are git's list, because the scan was not ready within the hook's time limit; codemap . has the scan"

// scanTreeView reads root's files with its project config. A scan that is not
// done in half the time is replaced by git's own file list, which costs far
// less on a repo with many files and ignore rules. It returns nil when neither
// is ready. Hubs and line counts are added by addHubs and addLineCounts, so
// that running out of time for them keeps the tree.
func scanTreeView(ctx context.Context, root string, cfg config.ProjectConfig) *treeView {
	type listing struct {
		files []scanner.FileInfo
		total int
		err   error
	}
	filters := scanner.Filters{Only: cfg.Only, Exclude: cfg.Exclude, MaxFiles: cfg.MaxFiles}
	scanCtx, cancel := partOfRemaining(ctx)
	defer cancel()
	scan := scanTreeFiles // read here: an unfinished scan is left running
	list, scanned := within(scanCtx, func() listing {
		treeFilters := filters
		treeFilters.IncludeSymlinks = true
		files, total, err := scan(scanCtx, root, scanner.NewGitIgnoreCache(root), treeFilters)
		return listing{files, total, err}
	})
	scanned = scanned && scanCtx.Err() == nil
	if scanned && list.err != nil {
		return nil
	}
	view, ok := within(ctx, func() *treeView {
		all, gitErr := gitListedFiles(root)
		files, total := list.files, list.total
		if !scanned {
			if gitErr != nil {
				return nil
			}
			files, total = filesFromGitList(root, all, filters)
		}
		view := &treeView{
			filters:  filters,
			rendered: map[string]string{},
			project: scanner.Project{
				Root: root, Mode: "tree", Files: files, Only: cfg.Only, Exclude: cfg.Exclude,
				HubNote: hubsNotReady, UntrackedDirs: UntrackedDirs(root),
			},
		}
		if total > len(files) {
			view.project.ScanBound = &scanner.ScanBound{Scanned: len(files), Total: total, Limit: limits.ScanFileBound(cfg.MaxFiles)}
		}
		if !scanned {
			view.scanNote = gitListNote
		}
		if gitErr == nil {
			view.hiddenNote = scanner.HiddenSourceNoteIn(all, root, filters)
		}
		return view
	})
	if !ok {
		return nil
	}
	return view
}

// filesFromGitList is what a scan with filters would return, from git's list.
// The two differ only on tracked files that an ignore rule matches: git lists
// them, a scan does not.
func filesFromGitList(root string, all []scanner.FileInfo, filters scanner.Filters) (files []scanner.FileInfo, total int) {
	bound := limits.ScanFileBound(filters.MaxFiles)
	seen := make(map[string]bool, len(all))
	for _, file := range all {
		if seen[file.Path] {
			continue // a file in a merge conflict is listed once per side
		}
		seen[file.Path] = true
		if scanner.IgnoredDirs[filepath.Base(file.Path)] || !scanner.MatchesFilters(file.Path, file.Ext, filters.Only, filters.Exclude) {
			continue
		}
		// Deleted files are still listed, and so are submodules, as one entry.
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(file.Path)))
		if err != nil || info.IsDir() {
			continue
		}
		if total++; bound <= 0 || total <= bound {
			file.Size = info.Size()
			files = append(files, file)
		}
	}
	return files, total
}

// addLineCounts reads every file, or leaves the counts out when ctx ends first.
func (v *treeView) addLineCounts(ctx context.Context) {
	if counts, ok := within(ctx, func() map[string]int { return CountLines(v.project.Root, v.project.Files) }); ok {
		v.lineCounts = counts
		v.rendered = map[string]string{}
	}
}

// addHubs fills in the hubs. When ctx ends first it keeps those of the last
// graph on disk, with its date, or else the note that says they are missing.
func (v *treeView) addHubs(ctx context.Context) {
	type hubs struct {
		entries []scanner.HubEntry
		note    string
	}
	root, fileCount := v.project.Root, len(v.project.Files)
	last := watch.ReadState(root)
	found, ok := within(ctx, func() hubs {
		if !shouldSkipHubAnalysis(fileCount, true) {
			waitForDaemonGraph(ctx, root)
		}
		if ctx.Err() != nil {
			return hubs{} // nobody waits for a graph started now
		}
		entries, note := TreeHubs(ctx, root, fileCount, v.filters)
		return hubs{entries, note}
	})
	v.rendered = map[string]string{}
	// A graph stopped by ctx reports an error or partial coverage that is
	// only true of this run.
	if ok && ctx.Err() == nil {
		v.project.Hubs, v.project.HubNote = found.entries, found.note
		return
	}
	if fg, _ := watch.ValidateCachedGraph(last, root, config.Load(root)); fg != nil {
		entries, _ := rankHubs(fg)
		v.project.Hubs = entries
		v.project.HubNote = fmt.Sprintf("counts are from %s, the current graph was not ready within the hook's time limit; run codemap --hubs",
			last.Graph.CompletedAt.Local().Format("2006-01-02 15:04"))
	}
}

// waitForDaemonGraph waits while a running daemon is still building its first
// graph, which costs less than building the same one next to it.
func waitForDaemonGraph(ctx context.Context, root string) {
	for currentDaemonState(root) == nil && watch.IsRunning(root) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// treeCutNoteBytes is room for the line TreeWithin ends a cut tree with, which
// it adds on top of its limit.
const treeCutNoteBytes = 300

// fit renders the most useful tree of at most budget bytes: every file name
// down to depth, with as many extras as fit, or else the cut `codemap .` makes,
// which fills the budget with the folders that still fit.
func (v *treeView) fit(depth, budget int) string {
	lean, fits := pickTreeLean(func(level string) string { return v.at(depth, level) }, budget)
	if fits {
		return v.at(depth, lean)
	}
	project := v.project
	project.Depth, project.LineCounts = depth, v.lineCounts
	notes := v.notes()
	var out strings.Builder
	render.TreeWithin(&out, project, max(budget-len(notes)-treeCutNoteBytes, 0))
	return cutAtLine(out.String()+notes, budget, "")
}

// notes are the lines after the tree about what the scan left out.
func (v *treeView) notes() string {
	var out strings.Builder
	if v.project.ScanBound != nil {
		fmt.Fprintf(&out, "  Coverage: partial — %s\n", v.project.ScanBound.Note())
	}
	for _, note := range []string{v.scanNote, v.hiddenNote} {
		if note != "" {
			fmt.Fprintln(&out, note)
		}
	}
	return out.String()
}

// at renders the tree at depth and lean level (see treeLeanDirsOnly).
func (v *treeView) at(depth int, lean string) string {
	key := fmt.Sprintf("%d/%s", depth, lean)
	if out, ok := v.rendered[key]; ok {
		return out
	}
	project := v.project
	project.Depth = depth
	project.DirsOnly = lean == treeLeanDirsOnly
	if lean != "2" && !project.DirsOnly {
		project.LineCounts = v.lineCounts
	}
	if lean == "1" || lean == "2" {
		project.HubListMax = 3
	}
	var out strings.Builder
	render.Tree(&out, project)
	out.WriteString(v.notes())
	v.rendered[key] = out.String()
	return v.rendered[key]
}
