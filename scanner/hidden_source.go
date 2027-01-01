package scanner

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"codemap/config"
)

const maxHiddenExts = 5

// HiddenSourceNote names the source files under root that the config's `only`
// list keeps out of every scan, or "" when there are none. A list written
// before a file type arrived, or by a version that cut minority ones, hides
// those files from the tree and the graph with no other sign. A flag that asks
// for a different list is the caller's own choice for that run: no note.
func HiddenSourceNote(ctx context.Context, root string, filters Filters) string {
	return hiddenSourceNote(root, filters, func(hidden Filters) []FileInfo {
		// Best effort: a failed walk already failed the scan this note follows.
		files, _, err := ScanFilesBounded(ctx, root, NewGitIgnoreCache(root), hidden)
		if err != nil {
			return nil
		}
		return files
	})
}

// HiddenSourceNoteIn is HiddenSourceNote for a caller that already has every
// file under root, which saves a second walk of the repo.
func HiddenSourceNoteIn(all []FileInfo, root string, filters Filters) string {
	return hiddenSourceNote(root, filters, func(hidden Filters) []FileInfo {
		var files []FileInfo
		for _, f := range all {
			if MatchesFilters(f.Path, f.Ext, hidden.Only, hidden.Exclude) {
				files = append(files, f)
			}
		}
		return files
	})
}

func hiddenSourceNote(root string, filters Filters, list func(Filters) []FileInfo) string {
	cfg := config.Load(root)
	if len(cfg.Only) == 0 || !slices.Equal(cfg.Only, filters.Only) || !cfg.MissingExtensionHintsEnabled() {
		return ""
	}
	var hidden []string
	for _, ext := range SourceExtensions() {
		if !MatchesFilters("x"+ext, ext, cfg.Only, nil) && !cfg.IgnoresGuidanceForExtension(ext) {
			hidden = append(hidden, ext)
		}
	}
	if len(hidden) == 0 {
		return ""
	}
	files := list(Filters{Only: hidden, Exclude: filters.Exclude, MaxFiles: -1})
	if len(files) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, f := range files {
		counts[strings.ToLower(filepath.Ext(f.Path))]++
	}
	exts := make([]string, 0, len(counts))
	for ext := range counts {
		exts = append(exts, ext)
	}
	sort.Slice(exts, func(i, j int) bool {
		if counts[exts[i]] != counts[exts[j]] {
			return counts[exts[i]] > counts[exts[j]]
		}
		return exts[i] < exts[j]
	})
	var shown []string
	for _, ext := range exts[:min(len(exts), maxHiddenExts)] {
		shown = append(shown, fmt.Sprintf("%d %s", counts[ext], ext))
	}
	if more := len(exts) - maxHiddenExts; more > 0 {
		shown = append(shown, fmt.Sprintf("%d more file types", more))
	}
	return fmt.Sprintf("Not scanned: %d source files outside `only` in .codemap/config.json (%s). Add their extensions to `only`, or to `guidance.ignored_extensions` to hide this line.",
		len(files), strings.Join(shown, ", "))
}
