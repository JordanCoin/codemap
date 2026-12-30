package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"codemap/boundaries"
	"codemap/internal/runtimefile"
	"codemap/scanner"
)

// loadBaseline reads the baseline. The default file sits next to the rules and
// may be missing; one named with --baseline-file may not.
func loadBaseline(configPath, named string) (entries []boundaries.Entry, path string, err error) {
	path = named
	if path == "" {
		path = filepath.Join(filepath.Dir(configPath), boundaries.BaselineFileName)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if named != "" {
			return nil, path, fmt.Errorf("no baseline at %s; write one with: codemap check --baseline write --baseline-file %s", path, named)
		}
		return nil, path, nil
	}
	if err != nil {
		return nil, path, err
	}
	entries, err = boundaries.ParseBaseline(data)
	if err != nil {
		return nil, path, fmt.Errorf("%s: %w", path, err)
	}
	if entries == nil {
		entries = []boundaries.Entry{}
	}
	return entries, path, nil
}

// unreadEntry reports whether an entry that no violation matched can still
// hold: its file is there and its imports or symbols were not read. Only a file
// that was read shows that a violation is fixed.
func unreadEntry(root string, rules *boundaries.Config, graph *scanner.FileGraph, result boundaries.Result) func(boundaries.Entry) bool {
	imports, symbols := map[string]bool{}, map[string]bool{}
	for _, rule := range rules.Forbid {
		imports[rule.ID] = true
	}
	for _, rule := range rules.ForbidSymbols {
		symbols[rule.ID] = true
	}
	return func(entry boundaries.Entry) bool {
		gap := result.ImportGaps[scanner.DetectLanguage(entry.File)]
		if entry.Symbol != "" {
			gap = result.SymbolGaps[entry.File]
		}
		if ruleGone := !imports[entry.Rule] && !symbols[entry.Rule]; ruleGone || graph.KnownFiles[entry.File] && !gap {
			return false
		}
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(entry.File)))
		return err == nil
	}
}

func splitGone(gone []boundaries.Entry, unread func(boundaries.Entry) bool) (fixed, unknown []boundaries.Entry) {
	for _, entry := range gone {
		if unread(entry) {
			unknown = append(unknown, entry)
		} else {
			fixed = append(fixed, entry)
		}
	}
	return fixed, unknown
}

// writeBaseline records today's violations, or with prune only drops the
// entries that no longer occur.
func writeBaseline(path string, before []boundaries.Entry, violations []boundaries.Violation, prune bool, unread func(boundaries.Entry) bool) (string, error) {
	added, old, gone := boundaries.Split(violations, before, nil)
	fixed, unknown := splitGone(gone, unread)
	keep := violations
	if prune {
		keep = old
	}
	entries := append(boundaries.Entries(keep), unknown...)
	data, err := boundaries.FormatBaseline(entries)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := runtimefile.WriteAtomic(path, data, 0o644); err != nil {
		return "", err
	}
	summary := fmt.Sprintf("Wrote %s: %d violation(s), %d added, %d removed", path, len(entries), len(added), len(fixed))
	if prune {
		summary = fmt.Sprintf("Wrote %s: %d violation(s), %d removed; %d new violation(s) not added", path, len(entries), len(fixed), len(added))
	}
	if len(unknown) > 0 {
		summary += fmt.Sprintf("; %d kept because their files were not read (first: %s)", len(unknown), unknown[0].File)
	}
	return summary, nil
}

// debtShown bounds the files printed per rule; --json lists all of them.
const debtShown = 20

// debtFile is the old violations of one rule in one file.
type debtFile struct {
	Rule  string `json:"rule"`
	File  string `json:"file"`
	Lines []int  `json:"lines"`
	// Importers counts non-test files that import File, or its Go package.
	Importers int `json:"importers"`
}

// debtOf groups violations by rule, the rule with most first, then by file,
// the most imported first: that is the code others read and copy.
func debtOf(violations []boundaries.Violation, graph *scanner.FileGraph) []debtFile {
	type key struct{ rule, file string }
	at, total := map[key]int{}, map[string]int{}
	files := []debtFile{}
	for _, v := range violations {
		k := key{v.Rule.ID, v.From}
		i, ok := at[k]
		if !ok {
			i = len(files)
			at[k] = i
			files = append(files, debtFile{Rule: k.rule, File: k.file, Lines: []int{}, Importers: scanner.CountHubImporters(graph.Importers[k.file])})
		}
		files[i].Lines = append(files[i].Lines, v.Line)
		total[k.rule]++
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		switch {
		case total[a.Rule] != total[b.Rule]:
			return total[a.Rule] > total[b.Rule]
		case a.Rule != b.Rule:
			return a.Rule < b.Rule
		case a.Importers != b.Importers:
			return a.Importers > b.Importers
		case len(a.Lines) != len(b.Lines):
			return len(a.Lines) > len(b.Lines)
		}
		return a.File < b.File
	})
	return files
}

func renderDebt(w io.Writer, report checkReport) {
	what := "in " + report.BaselineFile
	if !report.HasBaseline {
		what = "today, no baseline"
	}
	fmt.Fprintf(w, "=== Debt: violations %s, most imported file first ===\n", what)
	if len(report.Debt) == 0 {
		fmt.Fprintln(w, "none")
	}
	for i := 0; i < len(report.Debt); {
		end, uses := i, 0
		for ; end < len(report.Debt) && report.Debt[end].Rule == report.Debt[i].Rule; end++ {
			uses += len(report.Debt[end].Lines)
		}
		fmt.Fprintf(w, "%s: %d in %d file(s)\n", report.Debt[i].Rule, uses, end-i)
		for _, file := range report.Debt[i:min(end, i+debtShown)] {
			lines := make([]string, 0, 5)
			for _, line := range file.Lines[:min(5, len(file.Lines))] {
				lines = append(lines, fmt.Sprint(line))
			}
			more := ""
			if n := len(file.Lines) - 5; n > 0 {
				more = fmt.Sprintf(" +%d more", n)
			}
			fmt.Fprintf(w, "  %s:%s%s · %d importer(s)\n", printable(file.File), strings.Join(lines, ","), more, file.Importers)
		}
		if more := end - i - debtShown; more > 0 {
			fmt.Fprintf(w, "  ... %d more file(s): codemap check --debt --json\n", more)
		}
		i = end
	}
	if report.HasBaseline && len(report.Violations) > 0 {
		fmt.Fprintf(w, "Not listed: %d new violation(s): codemap check\n", len(report.Violations))
	}
	for _, line := range report.Unevaluated {
		fmt.Fprintf(w, "NOT EVALUATED %s\n", line)
	}
	renderGaps(w, report)
}
