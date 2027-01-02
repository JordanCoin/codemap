// Package find ranks project files against a natural-language query using
// what the dependency scanner already extracts (file paths and the
// function/type names inside them) plus the words in each file's body. It is
// lexical, not semantic: a query has to share vocabulary with the code it
// wants, though word forms (parse, parsed, parser) count as one word. Hits
// that matched only in a body are tagged "(body)".
package find

import (
	"context"
	"fmt"
	"io"
	"math"
	"path"
	"slices"
	"sort"
	"strings"

	"codemap/analysis"
	"codemap/scanner"
)

const (
	Schema       = "codemap.find/v1"
	DefaultLimit = 10
	maxMatched   = 5
	bodyTag      = "(body)"
	// maxNamesShown keeps a hit to one line; JSON lists all of Matched.
	maxNamesShown = 3
	maxBodySize   = 1 << 20
)

type Hit struct {
	Path    string   `json:"path"`
	Score   float64  `json:"score"`
	Matched []string `json:"matched"`
	// Line is the 1-based line that carries the most of the query, and Text
	// is what it says: where to start reading, and why the file is listed.
	Line      int    `json:"line,omitempty"`
	Text      string `json:"text,omitempty"`
	Importers int    `json:"importers"`
	Hub       bool   `json:"hub"`
	// Package is set when Importers counts the importers of the file's
	// multi-file Go package rather than of the file itself.
	Package string `json:"package,omitempty"`
}

type Report struct {
	Schema   string            `json:"schema"`
	Query    string            `json:"query"`
	Hits     []Hit             `json:"hits"`
	Coverage analysis.Coverage `json:"coverage"`
}

func search(ctx context.Context, root string, filters scanner.Filters, query string, limit int, weights Weights) ([]Hit, scanner.ScanOutcome, error) {
	outcome, err := scanner.ScanForDeps(ctx, root, filters)
	if err != nil {
		return nil, outcome, err
	}
	docs, err := Load(ctx, root, filters, outcome.Analyses)
	if err != nil {
		return nil, outcome, err
	}
	hits := truncate(RankDocs(docs, query, weights), limit)
	locate(hits, docs, query)
	return hits, outcome, nil
}

// Run scans root, ranks files against query, and annotates hits with importer
// counts from the same graph every other codemap command uses.
func Run(ctx context.Context, root string, filters scanner.Filters, query string, limit int, weights Weights) (Report, error) {
	ctx = scanner.ShareWalks(ctx)
	hits, outcome, err := search(ctx, root, filters, query, limit, weights)
	if err != nil {
		return Report{}, err
	}
	report := Report{Schema: Schema, Query: query, Hits: hits}
	sources := outcome.Sources
	if fg, graphErr := scanner.BuildFileGraphFromOutcome(ctx, root, outcome, filters); graphErr == nil {
		sources = fg.Coverage.Sources
		for i := range report.Hits {
			importers := fg.Importers[report.Hits[i].Path]
			report.Hits[i].Importers = len(importers)
			report.Hits[i].Hub = fg.IsFileHub(report.Hits[i].Path)
			if pkg, shared := fg.SharedGoPackage(report.Hits[i].Path); shared {
				report.Hits[i].Package = pkg
			}
		}
	}
	report.Coverage = scanner.CoverageFromSources(sources)
	return report, nil
}

func sortHits(hits []Hit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Path < hits[j].Path
	})
}

func truncate(hits []Hit, limit int) []Hit {
	if limit <= 0 {
		limit = DefaultLimit
	}
	if len(hits) > limit {
		return hits[:limit]
	}
	return hits
}

// Render writes the compact text form: one line per hit, the best line in it,
// then what the importer counts leave out.
func Render(w io.Writer, r Report) {
	if len(r.Hits) == 0 {
		fmt.Fprintf(w, "No files match %q\n", r.Query)
	}
	RenderHits(w, r.Hits)
	if r.Coverage.Status == analysis.CoverageComplete {
		return
	}
	fmt.Fprintf(w, "Coverage: %s — importer counts miss some links; codemap --deps lists the gaps\n", r.Coverage.Status)
}

// RenderHits writes each hit's path, importer count and matching names, and
// under it the line to read first.
func RenderHits(w io.Writer, hits []Hit) {
	for _, h := range hits {
		line := h.Path
		switch {
		case h.Package != "":
			line += fmt.Sprintf(" ←%d (its package)", h.Importers)
		case h.Importers > 0:
			line += fmt.Sprintf(" ←%d", h.Importers)
		}
		// The file's own name is on the line already, and the quoted line says
		// more than "(body)".
		names := slices.DeleteFunc(slices.Clone(h.Matched), func(name string) bool {
			return name == path.Base(h.Path) || name == bodyTag && h.Line > 0
		})
		if names = names[:min(len(names), maxNamesShown)]; len(names) > 0 {
			line += " · " + strings.Join(names, ", ")
		}
		fmt.Fprintln(w, line)
		if h.Line > 0 {
			fmt.Fprintf(w, "  :%d  %s\n", h.Line, h.Text)
		}
	}
}

func round(f float64) float64 { return math.Round(f*1000) / 1000 }
