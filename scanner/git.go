package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"codemap/analysis"
)

const gitContextWaitDelay = 100 * time.Millisecond

// DiffInfo holds all diff-related data for changed files. Paths are slash paths
// relative to the diffed root, exactly as they are on disk.
type DiffInfo struct {
	Changed   map[string]bool     // all changed files (modified + deleted + untracked)
	Untracked map[string]bool     // new/untracked files only
	Deleted   map[string]bool     // changed files that no longer exist on disk
	Renamed   map[string]string   // new path -> old path
	Stats     map[string]DiffStat // +/- line counts
}

// ValidateGitRef rejects a ref git would read as an option. Refs reach codemap
// from agents over MCP, and "--output=<file>" makes git diff overwrite a file.
// Git itself forbids ref names that start with "-".
func ValidateGitRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") {
		return fmt.Errorf("invalid git ref %q: a ref cannot be empty or start with '-'", ref)
	}
	return nil
}

// DefaultBaseRef is the ref a diff compares against when the caller names none:
// main when it exists, else the remote's default branch, else the first common
// default that does. It returns "main" when nothing resolves, so the diff fails
// with git's own message instead of comparing against something unexpected.
func DefaultBaseRef(ctx context.Context, root string) string {
	const fallback = "main"
	git := func(args ...string) (string, bool) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	exists := func(ref string) bool {
		_, ok := git("rev-parse", "--verify", "--quiet", ref+"^{commit}")
		return ok
	}
	if exists(fallback) {
		return fallback
	}
	if remote, ok := git("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); ok && exists(remote) {
		return remote
	}
	for _, ref := range []string{"origin/main", "master", "origin/master", "trunk", "origin/trunk", "develop", "origin/develop"} {
		if exists(ref) {
			return ref
		}
	}
	return fallback
}

// gitRecords runs a git command that prints NUL-terminated records (-z). Only
// that form carries every path verbatim: line output quotes non-ASCII names,
// and a rename prints as "{old => new}".
func gitRecords(ctx context.Context, root string, args ...string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = gitContextWaitDelay
	cmd.Dir = root
	output, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if detail := strings.TrimSpace(string(exitErr.Stderr)); detail != "" {
				return nil, fmt.Errorf("%w: %s", err, detail)
			}
		}
		return nil, err
	}
	text := strings.TrimSuffix(string(output), "\x00")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\x00"), nil
}

// GitDiffInfo returns comprehensive diff information for the repo while
// honoring cancellation of Git subprocesses.
func GitDiffInfo(ctx context.Context, root, ref string) (*DiffInfo, error) {
	if err := ValidateGitRef(ref); err != nil {
		return nil, err
	}
	info := &DiffInfo{
		Changed:   make(map[string]bool),
		Untracked: make(map[string]bool),
		Deleted:   make(map[string]bool),
		Renamed:   make(map[string]string),
		Stats:     make(map[string]DiffStat),
	}

	// --relative keeps paths relative to root when root is a subdirectory of
	// the repository; the closing "--" keeps ref from being read as a path.
	records, err := gitRecords(ctx, root, "diff", "--numstat", "-z", "--relative", ref, "--")
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(records); i++ {
		// "<added>\t<removed>\t<path>", or for a rename an empty path followed
		// by the old and new paths as two more records.
		parts := strings.SplitN(records[i], "\t", 3)
		if len(parts) != 3 || !isNumstatCount(parts[0]) || !isNumstatCount(parts[1]) {
			continue
		}
		path := parts[2]
		if path == "" {
			if i+2 >= len(records) {
				break
			}
			path = records[i+2]
			info.Renamed[path] = records[i+1]
			i += 2
		}
		// A binary file's counts are "-", which Atoi leaves at 0.
		added, _ := strconv.Atoi(parts[0])
		removed, _ := strconv.Atoi(parts[1])
		info.Changed[path] = true
		info.Stats[path] = DiffStat{Added: added, Removed: removed}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path))); os.IsNotExist(err) {
			info.Deleted[path] = true
		}
	}

	untracked, err := gitRecords(ctx, root, "ls-files", "-z", "--others", "--exclude-standard")
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		untracked = nil
	}
	for _, path := range untracked {
		info.Changed[path] = true
		info.Untracked[path] = true
	}
	return info, nil
}

// Unlisted returns the changed files that are missing from shown, sorted: the
// deleted ones, and the ones the scan left out (ignored or filtered). A file
// list built from the scan alone would drop both without a word.
func (d *DiffInfo) Unlisted(shown []FileInfo) (deleted, notScanned []string) {
	listed := make(map[string]bool, len(shown))
	for _, f := range shown {
		listed[filepath.ToSlash(f.Path)] = true
	}
	for path := range d.Changed {
		switch {
		case listed[path]:
		case d.Deleted[path]:
			deleted = append(deleted, path)
		default:
			notScanned = append(notScanned, path)
		}
	}
	sort.Strings(deleted)
	sort.Strings(notScanned)
	return deleted, notScanned
}

// DropUntracked removes untracked files from the change set. A branch or PR
// comparison must not attribute a reviewer's scratch files to the change
// under review (#154).
func (d *DiffInfo) DropUntracked() {
	for path := range d.Untracked {
		delete(d.Changed, path)
	}
	d.Untracked = make(map[string]bool)
}

// isNumstatCount reports whether s is a numstat count: all digits or "-".
func isNumstatCount(s string) bool {
	if s == "-" {
		return true
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// DiffStat returns +/- line counts for changed files
type DiffStat struct {
	Added   int
	Removed int
}

// FilterToChanged filters a slice of FileInfo to only include changed files
func FilterToChanged(files []FileInfo, changed map[string]bool) []FileInfo {
	var result []FileInfo
	for _, f := range files {
		if changed[f.Path] || changed[filepath.ToSlash(f.Path)] {
			result = append(result, f)
		}
	}
	return result
}

// FilterToChangedWithInfo filters and annotates files with diff info
func FilterToChangedWithInfo(files []FileInfo, info *DiffInfo) []FileInfo {
	result := []FileInfo{} // never nil: JSON callers iterate "files"
	for _, f := range files {
		path := f.Path
		slashPath := filepath.ToSlash(f.Path)
		if info.Changed[path] || info.Changed[slashPath] {
			// Annotate with diff info
			f.IsNew = info.Untracked[path] || info.Untracked[slashPath]
			if stat, ok := info.Stats[path]; ok {
				f.Added = stat.Added
				f.Removed = stat.Removed
			} else if stat, ok := info.Stats[slashPath]; ok {
				f.Added = stat.Added
				f.Removed = stat.Removed
			}
			f.RenamedFrom = info.Renamed[slashPath]
			result = append(result, f)
		}
	}
	return result
}

// FilterAnalysisToChanged filters FileAnalysis slice to only changed files
func FilterAnalysisToChanged(files []FileAnalysis, changed map[string]bool) []FileAnalysis {
	var result []FileAnalysis
	for _, f := range files {
		if changed[f.Path] || changed[filepath.ToSlash(f.Path)] {
			result = append(result, f)
		}
	}
	return result
}

// ImpactInfo describes which changed files are used by other files
type ImpactInfo struct {
	File   string // the changed file's path, or "dir/" for a multi-file Go package
	UsedBy int    // number of other files that import/use this file
}

// DiffImpact is the impact of a change plus how far the graph behind it can be
// trusted for the changed files.
type DiffImpact struct {
	Impact         []ImpactInfo
	CoverageStatus string
	CoverageNotes  []string
}

// AnalyzeImpact analyzes which changed files are imported by other files,
// honoring caller cancellation. A graph that cannot be built is reported as
// unavailable coverage, not as an empty impact.
func AnalyzeImpact(ctx context.Context, root string, changedFiles []FileInfo) (DiffImpact, error) {
	if err := ctx.Err(); err != nil {
		return DiffImpact{}, err
	}
	if len(changedFiles) == 0 {
		return DiffImpact{}, nil
	}

	filters := ConfiguredFilters(root)
	outcome, err := ScanForDeps(ctx, root, filters)
	var graph *FileGraph
	if err == nil {
		graph, err = BuildFileGraphFromOutcome(ctx, root, outcome, filters)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return DiffImpact{}, ctxErr
	}
	if err != nil {
		return DiffImpact{
			CoverageStatus: string(analysis.CoverageUnavailable),
			CoverageNotes:  []string{"no import graph, so impact is unknown: " + err.Error()},
		}, nil
	}

	result := DiffImpact{Impact: AnalyzeImpactFromGraph(changedFiles, outcome.Analyses, graph)}
	result.CoverageStatus, result.CoverageNotes = changedCoverage(changedFiles, graph)
	return result, nil
}

// ImpactFromCachedGraph is AnalyzeImpact with a graph read back from disk, which
// keeps edges and coverage but neither the Go package list nor the scanned
// files. scanned, the current file list, stands in for both. It reports false
// when graph is nil or a changed file needs more than the graph holds: shell
// loads are matched by name in the sources.
func ImpactFromCachedGraph(changedFiles, scanned []FileInfo, graph *FileGraph) (DiffImpact, bool) {
	if graph == nil {
		return DiffImpact{}, false
	}
	for _, f := range changedFiles {
		if DetectLanguage(f.Path) == "bash" {
			return DiffImpact{}, false
		}
	}
	full := *graph
	full.Module = "cached"
	full.Packages = make(map[string][]string)
	full.KnownFiles = make(map[string]bool, len(scanned))
	for _, f := range scanned {
		path := filepath.ToSlash(f.Path)
		full.KnownFiles[path] = true
		// Go imports resolve to every non-test file of a package, so the files
		// of one that is imported all have importers.
		if strings.HasSuffix(path, ".go") && len(full.Importers[path]) > 0 {
			pkg := goModule{path: full.Module}.importPath(fileDir(path))
			full.Packages[pkg] = append(full.Packages[pkg], path)
		}
	}
	result := DiffImpact{Impact: AnalyzeImpactFromGraph(changedFiles, nil, &full)}
	result.CoverageStatus, result.CoverageNotes = changedCoverage(changedFiles, &full)
	return result, true
}

// changedCoverage folds the changed files' coverage into one status (the worst)
// and the distinct notes behind it. Files with no import analysis are skipped:
// a changed README says nothing about the graph.
func changedCoverage(changedFiles []FileInfo, graph *FileGraph) (string, []string) {
	status := analysis.CoverageComplete
	var notes []string
	seen := make(map[string]bool)
	for _, f := range changedFiles {
		if DetectLanguage(f.Path) == "" {
			continue
		}
		coverage := graph.FileCoverage(filepath.ToSlash(f.Path))
		switch coverage.EffectiveStatus() {
		case analysis.CoverageUnavailable:
			status = analysis.CoverageUnavailable
		case analysis.CoveragePartial:
			if status == analysis.CoverageComplete {
				status = analysis.CoveragePartial
			}
		}
		for _, note := range coverage.Notes {
			if !seen[note] {
				seen[note] = true
				notes = append(notes, note)
			}
		}
	}
	return string(status), notes
}

// AnalyzeImpactFromGraph counts each changed file's importers in the resolved
// import graph, the same edges --importers reports. Matching import names
// against file names instead counted "import typing" as a use of any typing.py.
// Files of one Go package share a row, because Go imports name packages.
func AnalyzeImpactFromGraph(changedFiles []FileInfo, analyses []FileAnalysis, graph *FileGraph) []ImpactInfo {
	users := make(map[string]map[string]bool)
	use := func(label, importer string) {
		if users[label] == nil {
			users[label] = make(map[string]bool)
		}
		users[label][importer] = true
	}
	shellNames := make(map[string]string) // stem -> changed shell file
	for _, f := range changedFiles {
		path := filepath.ToSlash(f.Path)
		label := path
		if _, shared := graph.SharedGoPackage(path); shared {
			label = pathpkg.Dir(path) + "/"
		}
		for _, importer := range graph.Importers[path] {
			use(label, importer)
		}
		if DetectLanguage(path) == "bash" {
			shellNames[importStem(path)] = path
		}
	}

	// A shell load built from a variable has no graph edge. Match those by name:
	// a warning that names too much beats one that misses a bats helper.
	if len(shellNames) > 0 {
		for _, a := range analyses {
			for _, ref := range a.References {
				if ref.Kind != bashDynamicImport && ref.Kind != bashHelperLoad {
					continue
				}
				if target, ok := shellNames[importStem(ref.Path)]; ok && target != filepath.ToSlash(a.Path) {
					use(target, filepath.ToSlash(a.Path))
				}
			}
		}
	}

	impacts := make([]ImpactInfo, 0, len(users))
	for label, importers := range users {
		impacts = append(impacts, ImpactInfo{File: label, UsedBy: len(importers)})
	}
	// Count descending, then path, so ties never come out in map order.
	sort.Slice(impacts, func(i, j int) bool {
		if impacts[i].UsedBy != impacts[j].UsedBy {
			return impacts[i].UsedBy > impacts[j].UsedBy
		}
		return impacts[i].File < impacts[j].File
	})
	return impacts
}

func importStem(path string) string {
	base := pathpkg.Base(filepath.ToSlash(path))
	return strings.TrimSuffix(base, pathpkg.Ext(base))
}
