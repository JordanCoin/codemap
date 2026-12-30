package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"codemap/analysis"
	"codemap/boundaries"
	"codemap/cmd"
	"codemap/config"
	"codemap/scanner"
)

// layersSchema versions the machine-readable output of `codemap layers`.
const layersSchema = "codemap.layers/v1"

// layersShown and crossingsShown bound the text output; --json lists all.
const (
	layersShown    = 20
	crossingsShown = 20
)

type layersReport struct {
	Schema   string        `json:"schema"`
	Root     string        `json:"root"`
	Coverage checkCoverage `json:"coverage"`
	boundaries.Observed
}

func runLayersSubcommand(args []string, launchDir string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("layers", flag.ContinueOnError)
	fs.SetOutput(stderr)
	suggest := fs.Bool("suggest", false, "Print a draft .codemap/boundaries.json from the observed import directions")
	jsonMode := fs.Bool("json", false, "Emit a single JSON object")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: codemap layers [options]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Show the layers a repository's paths encode (directories, and filename roles such")
		fmt.Fprintln(stderr, "as .client and .server) and count the imports between them, test files left out.")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Options:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "Error: unexpected argument %q; codemap layers reads the current repository (use -C <repo> to change it)\n", fs.Arg(0))
		return 2
	}
	root, err := resolveCheckRoot(launchDir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	graph, err := checkGraph(context.Background(), root, checkFilters(root))
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	status := graph.Coverage.EffectiveStatus()
	report := layersReport{
		Schema: layersSchema, Root: root,
		Coverage: checkCoverage{Status: string(status), Gaps: graph.Coverage.Notes},
		Observed: boundaries.Observe(graph, isTestPath),
	}

	if *suggest {
		if status == analysis.CoverageUnavailable {
			fmt.Fprintln(stderr, "Error: no import graph for this repository, so there is no direction to suggest rules from")
			renderCoverage(stderr, report.Coverage.Status, report.Coverage.Gaps)
			return 2
		}
		draft := boundaries.Suggest(report.Observed)
		if len(draft.Forbid) == 0 {
			fmt.Fprintln(stderr, "No draft: no two layers have 3 or more imports in one direction and none in the other. See codemap layers.")
			return 2
		}
		// The note goes to stderr so stdout can be redirected into the file.
		fmt.Fprintf(stderr, "Draft only: these %d rules describe the imports of today, not a decision. Delete the ones you would not defend in review, then save it as .codemap/boundaries.json and run codemap check.\n", len(draft.Forbid))
		renderCoverage(stderr, report.Coverage.Status, report.Coverage.Gaps)
		if err := writeIndentedJSON(stdout, draft); err != nil {
			fmt.Fprintf(stderr, "Error encoding JSON: %v\n", err)
			return 1
		}
		return 0
	}
	if *jsonMode {
		if err := writeIndentedJSON(stdout, report); err != nil {
			fmt.Fprintf(stderr, "Error encoding JSON: %v\n", err)
			return 1
		}
		return 0
	}
	renderLayers(stdout, report)
	return 0
}

func renderLayers(w io.Writer, report layersReport) {
	fmt.Fprintf(w, "=== Layers (%d source files grouped by path; %d test files left out) ===\n", report.SourceFiles, report.TestFiles)
	for _, group := range []struct{ kind, title, edges string }{
		{"directory", "Directories", "Imports between directories"},
		{"role", "Filename roles", "Imports between filename roles"},
	} {
		var layers []boundaries.ObservedLayer
		for _, layer := range report.Layers {
			if layer.Kind == group.kind {
				layers = append(layers, layer)
			}
		}
		if len(layers) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s:\n", group.title)
		var shown []string
		for _, layer := range layers[:min(len(layers), layersShown)] {
			shown = append(shown, fmt.Sprintf("%s %d", printable(layer.Name), layer.Files))
		}
		fmt.Fprintf(w, "  %s\n", strings.Join(shown, " · "))
		if more := len(layers) - layersShown; more > 0 {
			fmt.Fprintf(w, "  ... %d more: codemap layers --json\n", more)
		}

		var crossings []boundaries.Crossing
		for _, crossing := range report.Crossings {
			if crossing.Kind == group.kind {
				crossings = append(crossings, crossing)
			}
		}
		fmt.Fprintf(w, "%s:\n", group.edges)
		if len(crossings) == 0 {
			fmt.Fprintln(w, "  none found")
			continue
		}
		// One line per pair, busier direction first. The rarer direction is the
		// one worth opening, so that is the import the line names.
		printed, pairs := 0, 0
		done := map[[2]string]bool{}
		for _, crossing := range crossings {
			if done[[2]string{crossing.To, crossing.From}] {
				continue
			}
			done[[2]string{crossing.From, crossing.To}] = true
			pairs++
			if printed == crossingsShown {
				continue
			}
			printed++
			line := fmt.Sprintf("  %s -> %s  %d, back %d", printable(crossing.From), printable(crossing.To), crossing.Imports, crossing.Reverse)
			for _, back := range crossings {
				if back.From == crossing.To && back.To == crossing.From {
					line += fmt.Sprintf(" (first: %s -> %s)", stepString(back.Example), printable(back.Target))
				}
			}
			fmt.Fprintln(w, line)
		}
		if pairs > printed {
			fmt.Fprintf(w, "  ... %d more pairs: codemap layers --json\n", pairs-printed)
		}
	}
	renderCoverage(w, report.Coverage.Status, report.Coverage.Gaps)
	fmt.Fprintln(w, "Next: codemap layers --suggest prints draft rules for codemap check")
}

// checkCoverage says how much of the import graph an answer had.
type checkCoverage struct {
	Status string   `json:"status"`
	Gaps   []string `json:"gaps,omitempty"`
}

func isTestPath(path string) bool { return scanner.IsTestFile(path) || inTestTree(path) }

func resolveCheckRoot(launchDir string) (string, error) {
	root, err := filepath.Abs(launchDir)
	if err == nil {
		root, _, err = cmd.ResolveNearestGitRoot(root)
	}
	if err == nil {
		_, err = cmd.ValidateProjectPath(root)
	}
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}
	return root, nil
}

// checkFilters are the filters of a verdict that has to be the same on every
// machine. `only` is a display preference, and codemap derives one per machine
// when config.json is absent, so a gate that honoured it could pass by not
// looking. A committed exclude still applies and the report names it.
func checkFilters(root string) scanner.Filters {
	if cmd.AutoConfigActive(root) {
		return scanner.Filters{}
	}
	cfg := config.Load(root)
	return scanner.Filters{Exclude: cfg.Exclude, MaxFiles: cfg.MaxFiles}
}

func checkGraph(ctx context.Context, root string, filters scanner.Filters) (*scanner.FileGraph, error) {
	outcome, err := scanner.ScanForDeps(ctx, root, filters)
	if err != nil {
		return nil, fmt.Errorf("scanning %s: %w", root, err)
	}
	graph, err := scanner.BuildFileGraphFromOutcome(ctx, root, outcome, filters)
	if err != nil {
		return nil, fmt.Errorf("building the file graph: %w", err)
	}
	return graph, nil
}

func stepString(step boundaries.Step) string {
	if step.Line > 0 {
		return fmt.Sprintf("%s:%d", printable(step.File), step.Line)
	}
	return printable(step.File)
}

func writeIndentedJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
