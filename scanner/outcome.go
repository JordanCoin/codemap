package scanner

import (
	"fmt"
	"slices"

	"codemap/analysis"
)

// Deprecated scanner spellings are aliases, not a second provenance contract.
// The analysis package owns the shared vocabulary; scanner consumes it.
type ScanSourceStatus = analysis.SourceStatus
type ScanSourceOutcome = analysis.Source

const (
	ScanSourceAuthoritative = analysis.SourceAuthoritative
	ScanSourceMixed         = analysis.SourceMixed
	ScanSourceFallback      = analysis.SourceFallback
	ScanSourceTimeout       = analysis.SourceTimeout
	ScanSourceUnavailable   = analysis.SourceUnavailable
	ScanSourceFailed        = analysis.SourceFailed
)

// fileEdge is a scanner-proven file dependency that needs no fuzzy resolution.
type fileEdge struct {
	from string
	to   string
}

// ScanOutcome contains dependency analyses and their provenance.
type ScanOutcome struct {
	Analyses         []FileAnalysis    `json:"analyses"`
	Sources          []analysis.Source `json:"sources,omitempty"`
	precomputedEdges []fileEdge
	files            []FileInfo
	hasFileInventory bool
}

// SortImports orders each file's imports by name. A graph keeps them in this
// order, and so does the dependency view printed from it.
func (o ScanOutcome) SortImports() {
	for _, a := range o.Analyses {
		slices.Sort(a.Imports)
	}
}

// GraphCoverage describes graph blind spots and scanner provenance.
type GraphCoverage struct {
	Status  analysis.CoverageStatus `json:"status,omitempty"`
	Notes   []string                `json:"notes,omitempty"`
	Sources []analysis.Source       `json:"sources,omitempty"`
	Issues  []analysis.Issue        `json:"issues,omitempty"`
}

// Contract converts graph provenance into the published coverage contract,
// carrying the per-reference issues that CoverageFromSources (sources only)
// cannot know about.
func (c GraphCoverage) Contract() analysis.Coverage {
	coverage := CoverageFromSources(c.Sources)
	coverage.Issues = slices.Clone(c.Issues)
	return analysis.NormalizeCoverage(coverage)
}

// AddSource records one scanner outcome and marks degraded results partial.
// Only usable sources (authoritative, fallback, mixed) keep coverage usable: a
// timeout/failed/unavailable source (which extracted no dependency references)
// leaves the graph unavailable unless a usable source was also recorded, and an
// authoritative source can repair an earlier degraded-only unavailable reading.
func (c *GraphCoverage) AddSource(outcome ScanSourceOutcome) {
	if c == nil || outcome.Name == "" {
		return
	}
	c.Sources = append(c.Sources, outcome)
	switch outcome.Status {
	case ScanSourceAuthoritative:
		// Authoritative alone keeps the default complete coverage. It cannot
		// make coverage unavailable, so a degraded-only reading observed
		// earlier must at least become partial once a usable source exists.
		if c.Status == analysis.CoverageUnavailable {
			c.Status = analysis.CoveragePartial
		}
	case ScanSourceFallback, ScanSourceMixed:
		c.Status = analysis.CoveragePartial
	default:
		// timeout/failed/unavailable extracted no dependency references; the
		// graph is only unavailable while no usable source has been recorded.
		if hasUsableSource(c.Sources) {
			c.Status = analysis.CoveragePartial
		} else {
			c.Status = analysis.CoverageUnavailable
		}
	}
	// Record the detail once: distinct sources may legitimately carry the same
	// caveat (e.g. a shared Rust resolution note), and consumers surface every
	// note, so a duplicate would read as a doubled warning in the output.
	if outcome.Detail != "" && !slices.Contains(c.Notes, outcome.Detail) {
		c.Notes = append(c.Notes, outcome.Detail)
	}
}

// ForFile narrows coverage to what can affect one file's edges: the sources
// tagged with the file's language plus untagged sources, which apply to every
// file. Status and notes are rebuilt from the kept sources, so a Go file in a
// Go+Rust repo reads complete without the Rust caveat while --deps keeps the
// scan-level rollup (#111). A file in no known language, or one no tagged
// source matched, gets the rollup unchanged rather than a claim.
//
// ponytail: scope is the file's own language. Importers of a file share its
// ecosystem, so a cross-language edge (TS importing JSON) lands on the
// unknown-language path above and keeps the rollup.
func (c GraphCoverage) ForFile(file string) GraphCoverage {
	language := DetectLanguage(file)
	if language == "" {
		return c
	}
	var kept []analysis.Source
	for _, source := range c.Sources {
		if len(source.Languages) == 0 || slices.Contains(source.Languages, language) {
			kept = append(kept, source)
		}
	}
	if len(kept) == 0 || len(kept) == len(c.Sources) {
		return c
	}
	var scoped GraphCoverage
	for _, source := range kept {
		scoped.AddSource(source)
	}
	for _, issue := range c.Issues {
		if DetectLanguage(issue.Path) == language {
			scoped.Issues = append(scoped.Issues, issue)
		}
	}
	return scoped
}

// hasUsableSource reports whether any recorded source extracted dependency
// references (authoritative, fallback, or mixed).
func hasUsableSource(sources []analysis.Source) bool {
	for _, source := range sources {
		switch source.Status {
		case analysis.SourceAuthoritative, analysis.SourceFallback, analysis.SourceMixed:
			return true
		}
	}
	return false
}

// CoverageFromSources derives honest coverage from source capability evidence.
// A failed-only scan is unavailable; a usable fallback is partial; only an
// all-authoritative set is complete.
func CoverageFromSources(sources []analysis.Source) analysis.Coverage {
	coverage := analysis.Coverage{Sources: append([]analysis.Source(nil), sources...)}
	if len(sources) == 0 {
		coverage.Status = analysis.CoverageUnavailable
		return analysis.NormalizeCoverage(coverage)
	}
	allAuthoritative := true
	usable := false
	for _, source := range sources {
		switch source.Status {
		case analysis.SourceAuthoritative:
			usable = true
		case analysis.SourceFallback, analysis.SourceMixed:
			usable = true
			allAuthoritative = false
		default:
			allAuthoritative = false
		}
	}
	switch {
	case allAuthoritative:
		coverage.Status = analysis.CoverageComplete
	case usable:
		coverage.Status = analysis.CoveragePartial
	default:
		coverage.Status = analysis.CoverageUnavailable
	}
	return analysis.NormalizeCoverage(coverage)
}

// IncompleteScanError prevents incomplete scanner output from looking authoritative.
type IncompleteScanError struct {
	Outcome ScanSourceOutcome
	Err     error
}

func newIncompleteScanError(source string, status ScanSourceStatus, detail string, err error) error {
	outcome := analysis.Source{Name: source, Status: status, Detail: detail}
	if source == "ast-grep" {
		outcome.Languages = astGrepLanguages
	}
	return &IncompleteScanError{Outcome: outcome, Err: err}
}

func (e *IncompleteScanError) Error() string {
	if e == nil {
		return "incomplete dependency scan"
	}
	if e.Outcome.Detail != "" {
		return e.Outcome.Detail
	}
	return fmt.Sprintf("%s dependency scan is %s", e.Outcome.Name, e.Outcome.Status)
}

func (e *IncompleteScanError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
