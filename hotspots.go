package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"codemap/analysis"
	"codemap/cmd"
	"codemap/render"
	"codemap/scanner"
)

const hotspotsShown = 10

// hotspot holds one ranked file. A nil count means codemap has no such fact
// for the file, which is not the same as 0.
type hotspot struct {
	Path   string `json:"path"`
	Lines  int    `json:"lines"`
	FanOut *int   `json:"fan_out,omitempty"`
	FanIn  *int   `json:"fan_in,omitempty"`
	Types  *int   `json:"types,omitempty"`
	State  *int   `json:"state,omitempty"`
	Score  int    `json:"score"`
}

type hotspotsReport struct {
	Root           string    `json:"root"`
	Mode           string    `json:"mode"`
	Files          []hotspot `json:"files"`
	TotalFiles     int       `json:"total_files"`
	UncountedFiles int       `json:"uncounted_files,omitempty"`
	CoverageStatus string    `json:"coverage_status"`
	CoverageNotes  []string  `json:"coverage_notes,omitempty"`
}

// ponytail: line patterns, not a parse. At most one property per line is
// counted, a useState whose type argument spans lines is missed, custom hooks
// and @Observable models are not state here, and a match inside a block
// comment counts. Upgrade path is an ast-grep rule per framework.
var (
	swiftStateLine = regexp.MustCompile(`(?m)^[^/"\n]*@State(?:Object)?\b`)
	reactStateLine = regexp.MustCompile(`(?m)^[^/\n]*\buseState\s*(?:<[^\n]*>)?\(`)
	viewStateLine  = map[string]*regexp.Regexp{".swift": swiftStateLine, ".tsx": reactStateLine, ".jsx": reactStateLine}
)

// inTestTree covers what scanner.IsTestFile cannot see from a file name:
// XCTest targets (AppTests/, FooTests.swift) and tests/ directories.
func inTestTree(path string) bool {
	for _, part := range strings.Split(path, "/") {
		switch part {
		case "test", "tests", "__tests__":
			return true
		}
		if strings.HasSuffix(strings.TrimSuffix(part, ".swift"), "Tests") {
			return true
		}
	}
	return false
}

func buildHotspots(root string, filters scanner.Filters) (hotspotsReport, error) {
	ctx := scanner.ShareWalks(context.Background())
	outcome, err := scanForDepsOutcomeWithHint(ctx, root, filters)
	if err != nil {
		return hotspotsReport{}, err
	}
	fg, err := scanner.BuildFileGraphFromOutcome(ctx, root, outcome, filters)
	if err != nil {
		return hotspotsReport{}, err
	}
	inventory, err := scanner.ScanFiles(ctx, root, scanner.NewGitIgnoreCache(root), filters.Only, filters.Exclude)
	if err != nil {
		return hotspotsReport{}, err
	}
	var files []scanner.FileInfo
	for _, f := range inventory {
		path := filepath.ToSlash(f.Path)
		if scanner.IsSourceExt(f.Ext) && !scanner.IsTestFile(path) && !inTestTree(path) {
			files = append(files, f)
		}
	}
	types := make(map[string]int, len(outcome.Analyses))
	for _, a := range outcome.Analyses {
		types[filepath.ToSlash(a.Path)] = len(a.Types)
	}

	lines := cmd.CountLines(root, files)
	report := hotspotsReport{
		Root: root, Mode: "hotspots", Files: []hotspot{},
		TotalFiles: len(files), UncountedFiles: len(files) - len(lines),
		CoverageStatus: string(fg.Coverage.EffectiveStatus()), CoverageNotes: fg.Coverage.Notes,
	}
	for _, f := range files {
		path := filepath.ToSlash(f.Path)
		n, ok := lines[path]
		if !ok {
			continue
		}
		h := hotspot{Path: path, Lines: n, Score: n}
		if fg.FileCoverage(path).EffectiveStatus() != analysis.CoverageUnavailable {
			out, in := len(fg.Imports[path]), len(fg.Importers[path])
			h.FanOut, h.FanIn, h.Score = &out, &in, n*max(out, 1)
			// Swift is the only language with a scanner rule for type declarations.
			// A long-line file has no type list: unknown, not 0.
			if scanner.DetectLanguage(path) == "swift" && !scanner.ImportsOnlyScan(root, f) {
				count := types[path]
				h.Types = &count
			}
		}
		report.Files = append(report.Files, h)
	}
	sort.Slice(report.Files, func(i, j int) bool {
		a, b := report.Files[i], report.Files[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.Path < b.Path
	})
	report.Files = report.Files[:min(len(report.Files), hotspotsShown)]
	for i := range report.Files {
		h := &report.Files[i]
		pattern := viewStateLine[strings.ToLower(filepath.Ext(h.Path))]
		if pattern == nil {
			continue
		}
		if data, ok := cmd.ReadRegularFile(filepath.Join(root, filepath.FromSlash(h.Path))); ok {
			count := len(pattern.FindAll(data, -1))
			h.State = &count
		}
	}
	return report, nil
}

func renderHotspots(w io.Writer, report hotspotsReport) {
	if len(report.Files) == 0 {
		fmt.Fprintln(w, "No hotspots: no non-test source files with countable lines.")
	} else {
		fmt.Fprintf(w, "=== Hotspots (top %d of %d non-test source files) ===\n", len(report.Files), report.TotalFiles)
		fmt.Fprintln(w, "Ranked by lines x max(fan-out, 1). fan-out = files it references, fan-in = files that import it (a Go import counts every file of the package); a missing count is unknown, not 0.")
		for i, h := range report.Files {
			fmt.Fprintf(w, "%3d. %s  %d lines", i+1, printable(h.Path), h.Lines)
			for _, c := range []struct {
				label string
				n     *int
			}{{"fan-out", h.FanOut}, {"fan-in", h.FanIn}, {"types", h.Types}, {"state", h.State}} {
				if c.n != nil {
					fmt.Fprintf(w, " · %s %d", c.label, *c.n)
				}
			}
			fmt.Fprintln(w)
		}
		if arg := shellArg(report.Files[0].Path); arg != "" {
			fmt.Fprintf(w, "Next: codemap --file%s\n", arg)
		}
	}
	if report.UncountedFiles > 0 {
		fmt.Fprintf(w, "Not ranked: %d source files (binary, unreadable or over %dMB)\n", report.UncountedFiles, render.MaxLineCountBytes>>20)
	}
	renderCoverage(w, report.CoverageStatus, report.CoverageNotes)
}

func runHotspotsMode(root string, jsonMode bool, filters scanner.Filters) {
	report, err := buildHotspots(root, filters)
	if err != nil {
		if errors.Is(err, scanner.ErrAstGrepNotFound) {
			printAstGrepInstallHint(os.Stderr, err)
		} else {
			fmt.Fprintf(os.Stderr, "Error building file graph: %v\n", err)
		}
		os.Exit(1)
	}
	if jsonMode {
		_ = json.NewEncoder(os.Stdout).Encode(report)
		return
	}
	renderHotspots(os.Stdout, report)
}

var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9_./-]*$`)

// shellArg renders path as the argument of a suggested --file command: " path"
// when it needs no quoting, "='path'" otherwise, and "" when it holds a
// control character. Paths come from the repo, and an agent may run the line.
func shellArg(path string) string {
	switch {
	case plainShellWord.MatchString(path):
		return " " + path
	case strings.ContainsFunc(path, unicode.IsControl):
		return ""
	}
	return "='" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// printable escapes a path that would otherwise write control characters to
// the terminal.
func printable(path string) string {
	if strings.ContainsFunc(path, unicode.IsControl) {
		return strconv.Quote(path)
	}
	return path
}
