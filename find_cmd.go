package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"codemap/cmd"
	"codemap/config"
	"codemap/find"
	"codemap/scanner"
)

func runFindSubcommand(args []string, launchDir string) int {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	limit := fs.Int("limit", find.DefaultLimit, "Maximum hits to return")
	jsonMode := fs.Bool("json", false, "Emit a single JSON object")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: codemap find [options] <query>")
		fmt.Fprintln(os.Stderr)
		fmt.Fprintln(os.Stderr, "Rank files by how well their path, the names they define and their text match")
		fmt.Fprintln(os.Stderr, "the query. Each hit shows the line that matches best and how many files import")
		fmt.Fprintln(os.Stderr, "it. It matches words, in any form, not meaning: try the words the code would use.")
		fmt.Fprintln(os.Stderr)
		fmt.Fprintln(os.Stderr, "Options:")
		fs.PrintDefaults()
	}
	// Flags may follow the query (`codemap find "theme" --limit 3`), so keep
	// parsing until only positional words remain.
	var words []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		words = append(words, rest[0])
		rest = rest[1:]
	}
	query := strings.TrimSpace(strings.Join(words, " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, "Error: codemap find needs a query")
		return 2
	}
	if *limit <= 0 {
		fmt.Fprintln(os.Stderr, "Error: --limit must be greater than zero")
		return 2
	}

	absRoot, err := filepath.Abs(launchDir)
	if err == nil {
		absRoot, _, err = cmd.ResolveNearestGitRoot(absRoot)
	}
	if err == nil {
		_, err = cmd.ValidateProjectPath(absRoot)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving project root: %v\n", err)
		return 1
	}

	cmd.EnsureAutoConfig(absRoot)
	cfg := config.Load(absRoot)
	weights, err := find.WeightsFrom(cfg.Find.Weights)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error in .codemap/config.json: %v\n", err)
		return 1
	}
	report, err := find.Run(context.Background(), absRoot, scanner.Filters{Only: cfg.Only, Exclude: cfg.Exclude, MaxFiles: cfg.MaxFiles}, query, *limit, weights)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error scanning project: %v\n", err)
		return 1
	}
	if *jsonMode {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
			return 1
		}
		return 0
	}
	find.Render(os.Stdout, report)
	return 0
}
