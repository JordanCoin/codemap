package cmd

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strings"

	"codemap/analysis"
	"codemap/config"
	"codemap/limits"
	"codemap/scanner"
	"codemap/watch"
)

// buildTreeGraph builds the graph TreeHubs reads; tests replace it.
var buildTreeGraph = scanner.BuildFileGraph

// TreeHubs ranks hubs for the tree's star marks: the daemon's validated graph
// when it was built with the same filters, else a fresh scan. The note says
// why hubs are missing or partial; it is empty for a complete graph.
func TreeHubs(ctx context.Context, root string, fileCount int, filters scanner.Filters) ([]scanner.HubEntry, string) {
	cfg := config.Load(root)
	var fg *scanner.FileGraph
	if slices.Equal(filters.Only, cfg.Only) && slices.Equal(filters.Exclude, cfg.Exclude) {
		fg, _ = watch.ValidateCachedGraph(watch.ReadState(root), root, cfg)
	}
	if fg == nil {
		if fileCount > limits.LargeRepoFileCount {
			return nil, fmt.Sprintf("%d files is above the %d-file graph limit; run codemap --deps", fileCount, limits.LargeRepoFileCount)
		}
		var err error
		if fg, err = buildTreeGraph(ctx, root, filters); err != nil {
			return nil, "dependency graph unavailable: " + err.Error()
		}
	}
	return rankHubs(fg)
}

// rankHubs orders fg's hubs for the tree, with the note TreeHubs documents.
func rankHubs(fg *scanner.FileGraph) ([]scanner.HubEntry, string) {
	coverage := fg.Coverage.EffectiveStatus()
	if coverage == analysis.CoverageUnavailable {
		return nil, "dependency graph unavailable: " + strings.Join(fg.Coverage.Notes, "; ")
	}
	hubs := scanner.CollapseGoPackageHubs(fg.HubFiles(), fg.Importers)
	sort.SliceStable(hubs, func(i, j int) bool { return hubs[i].Importers > hubs[j].Importers })
	if hubs == nil {
		hubs = []scanner.HubEntry{}
	}
	var notes []string
	if coverage == analysis.CoveragePartial {
		notes = append(notes, "graph coverage partial, counts are lower bounds (codemap --deps lists the gaps)")
	}
	if gap := unlinkedLanguage(fg); gap != "" {
		notes = append(notes, gap)
	}
	return hubs, strings.Join(notes, "; ")
}

// unlinkedLanguage names the repository's largest language whose files have
// next to no import links in fg. Its central files cannot show up as hubs, and
// a hub list that only holds the smaller language reads as if it were all.
func unlinkedLanguage(fg *scanner.FileGraph) string {
	files, linked := map[string]int{}, map[string]int{}
	total := 0
	for path := range fg.KnownFiles {
		language := scanner.DetectLanguage(path)
		if language == "" || scanner.IsTestFile(path) {
			continue
		}
		total++
		files[language]++
		if len(fg.Imports[path]) > 0 || len(fg.Importers[path]) > 0 {
			linked[language]++
		}
	}
	worst := ""
	for language, n := range files {
		// Scripts seldom import each other, so a small share says nothing.
		if n < 50 || n*3 < total || linked[language]*10 >= n {
			continue
		}
		if worst == "" || n > files[worst] || n == files[worst] && language < worst {
			worst = language
		}
	}
	if worst == "" {
		return ""
	}
	name := scanner.LangDisplay[worst]
	if name == "" {
		name = worst
	}
	return fmt.Sprintf("%s is missing here: only %d of its %d files have import links codemap can follow", name, linked[worst], files[worst])
}

// UntrackedDirs returns the directories under root that git reports as
// wholly untracked, as slash paths relative to root. Not a git repo: nil.
func UntrackedDirs(root string) map[string]bool {
	cmd := exec.Command("git", "ls-files", "--others", "--exclude-standard", "--directory", "-z")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	dirs := map[string]bool{}
	for _, entry := range strings.Split(string(out), "\x00") {
		if dir, ok := strings.CutSuffix(entry, "/"); ok && dir != "" && dir != "." {
			dirs[dir] = true
		}
	}
	return dirs
}
