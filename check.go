package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"codemap/analysis"
	"codemap/boundaries"
	"codemap/internal/gitexclude"
	"codemap/internal/projectpath"
	"codemap/scanner"
)

// checkSchema versions the machine-readable output of `codemap check`.
const checkSchema = "codemap.check/v1"

// The exit codes are the contract an agent or a CI job reads.
const (
	checkExitPass       = 0
	checkExitViolation  = 1
	checkExitUnanswered = 2
)

// checkShown bounds the violations printed as text; --json lists all of them.
const checkShown = 20

type checkReport struct {
	Schema      string                 `json:"schema"`
	Status      boundaries.Status      `json:"status"`
	Error       string                 `json:"error,omitempty"`
	Root        string                 `json:"root,omitempty"`
	Config      string                 `json:"config,omitempty"`
	DiffRef     string                 `json:"diff_ref,omitempty"`
	DiffBase    string                 `json:"diff_base,omitempty"`
	Violations  []boundaries.Violation `json:"violations"`
	Preexisting []boundaries.Violation `json:"preexisting"`
	// Baseline is the violations the baseline file already lists.
	Baseline      []boundaries.Violation `json:"baseline"`
	BaselineFile  string                 `json:"baseline_file,omitempty"`
	BaselineStale int                    `json:"baseline_stale,omitempty"`
	Debt          []debtFile             `json:"debt,omitempty"`
	Unevaluated   []string               `json:"unevaluated,omitempty"`
	NotChecked    []string               `json:"not_checked,omitempty"`
	UnusedAllow   []string               `json:"unused_allow,omitempty"`
	Notes         []string               `json:"notes,omitempty"`
	Coverage      checkCoverage          `json:"coverage"`
	Rules         int                    `json:"rules"`
	Transitive    int                    `json:"transitive_rules"`
	Files         int                    `json:"files_checked"`
	Edges         int                    `json:"edges_checked"`
	SymbolRules   int                    `json:"symbol_rules"`

	HasBaseline  bool `json:"-"`
	ShowBaseline bool `json:"-"`
	Outside      int  `json:"source_files_outside_rules"`
}

func runCheckSubcommand(args []string, launchDir string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	diff := fs.Bool("diff", false, "Fail only on violations that are not at the merge base with --ref")
	ref := fs.String("ref", "", "With --diff: branch or commit to compare against (default: main, else origin/main, master, origin/master)")
	strict := fs.Bool("strict", false, "Exit 2, not 0, when nothing is violated but an import edge is missing or a file could not be checked")
	explain := fs.String("explain", "", "Print one rule by id, or the rules that cover a file, without checking anything")
	baseline := fs.String("baseline", "", "\"write\": record today's violations so that only later ones fail; \"prune\": drop the fixed ones, add none")
	baselineFile := fs.String("baseline-file", "", "Baseline to read or write (default: boundaries-baseline.json next to the rules)")
	strictBaseline := fs.Bool("strict-baseline", false, "Fail on baseline violations too")
	debt := fs.Bool("debt", false, "List the baseline violations by rule, most imported file first (all violations without a baseline)")
	jsonMode := fs.Bool("json", false, "Emit a single JSON object")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: codemap check [options]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Enforce the import and symbol rules in .codemap/boundaries.json.")
		fmt.Fprintln(stderr, "Exit codes: 0 no violation, 1 violation, 2 could not evaluate.")
		fmt.Fprintln(stderr, "Start one with: codemap layers --suggest")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Options:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return checkExitPass
		}
		return checkExitUnanswered
	}

	report := checkReport{Schema: checkSchema, Status: boundaries.StatusUnknown, Violations: []boundaries.Violation{}, Preexisting: []boundaries.Violation{}, Baseline: []boundaries.Violation{}, Coverage: checkCoverage{Status: string(analysis.CoverageUnavailable)}}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		if *jsonMode {
			// Nothing was decided, whatever the scan had found by then.
			report.Status, report.Error = boundaries.StatusUnknown, err.Error()
			report.Violations, report.Preexisting = []boundaries.Violation{}, []boundaries.Violation{}
			_ = writeIndentedJSON(stdout, report)
		}
		return checkExitUnanswered
	}
	if fs.NArg() > 0 {
		return fail(fmt.Errorf("unexpected argument %q; codemap check reads the whole repository (use --diff for a change, codemap --importers for one file)", fs.Arg(0)))
	}
	if *ref != "" && !*diff {
		return fail(errors.New("--ref needs --diff"))
	}
	if *baseline != "" && *baseline != "write" && *baseline != "prune" {
		return fail(fmt.Errorf("--baseline takes write or prune, not %q", *baseline))
	}
	// A branch could otherwise pass by recording the violation it adds.
	if *diff && (*baseline != "" || *baselineFile != "" || *strictBaseline || *debt) {
		return fail(errors.New("--diff compares with the merge base and does not read a baseline"))
	}
	if *baseline != "" && (*debt || *strictBaseline) {
		return fail(errors.New("--baseline writes a file, so it takes no --debt or --strict-baseline"))
	}

	root, err := resolveCheckRoot(launchDir)
	if err != nil {
		return fail(err)
	}
	report.Root = root
	rules, configPath, err := loadBoundaries(root)
	if err != nil {
		return fail(err)
	}
	report.Config = configPath
	if *explain != "" {
		if *diff || *strict || *baseline != "" || *baselineFile != "" || *strictBaseline || *debt {
			return fail(errors.New("--explain runs no check, so it takes only --json"))
		}
		return explainRules(stdout, stderr, root, configPath, rules, *explain, *jsonMode)
	}
	report.Rules, report.SymbolRules = len(rules.Forbid)+len(rules.ForbidSymbols), len(rules.ForbidSymbols)
	for _, rule := range rules.Forbid {
		if rule.Transitive {
			report.Transitive++
		}
	}
	if note := ignoredConfigNote(root, configPath); note != "" {
		report.Notes = append(report.Notes, note)
	}

	filters := checkFilters(root)
	if len(filters.Exclude) > 0 {
		report.Notes = append(report.Notes, fmt.Sprintf("not scanned: paths matching exclude in .codemap/config.json (%s)", strings.Join(filters.Exclude, ", ")))
	}
	ctx := context.Background()
	result, graph, err := checkTree(ctx, root, rules, filters, *debt)
	if err != nil {
		return fail(err)
	}
	report.NotChecked = result.NotChecked
	report.Status, report.Unevaluated, report.UnusedAllow = result.Status, result.Unevaluated, result.UnusedAllow
	report.Coverage = checkCoverage{Status: string(result.Coverage), Gaps: result.Gaps}
	report.Files, report.Edges, report.Outside = result.FilesChecked, result.EdgesChecked, result.OutsideRules
	if result.Violations != nil {
		report.Violations = result.Violations
	}

	if *diff {
		base, err := resolveDiffBase(ctx, root, *ref)
		if err != nil {
			return fail(err)
		}
		report.DiffRef, report.DiffBase = base.ref, base.commit
		// The base is only needed to sort violations into new and old.
		if len(report.Violations) > 0 {
			before, renamed, err := violationsAt(ctx, root, base.commit, rules, filters)
			if err != nil {
				return fail(err)
			}
			added, old, _ := boundaries.Split(report.Violations, boundaries.Entries(before.Violations), renamed)
			report.Violations, report.Preexisting = append([]boundaries.Violation{}, added...), append(report.Preexisting, old...)
			if note := baseGapNote(base, before, result); note != "" && len(added) > 0 {
				report.Notes = append(report.Notes, note)
			}
			if len(added) == 0 {
				report.Status = result.WithoutViolations()
			}
		}
	}

	if !*diff {
		unread := unreadEntry(root, rules, graph, result)
		entries, path, err := loadBaseline(configPath, *baselineFile)
		if err != nil && *baseline != "write" {
			return fail(err)
		}
		if *baseline != "" {
			// An unevaluated rule would lose its entries.
			if len(report.Unevaluated) > 0 {
				return fail(fmt.Errorf("baseline not written: %s", strings.Join(report.Unevaluated, "; ")))
			}
			if result.Coverage == analysis.CoverageUnavailable {
				return fail(fmt.Errorf("baseline not written: no import could be read: %s", strings.Join(result.Gaps, "; ")))
			}
			if *baseline == "prune" && entries == nil {
				return fail(fmt.Errorf("no baseline at %s to prune", path))
			}
			summary, err := writeBaseline(path, entries, report.Violations, *baseline == "prune", unread)
			if err != nil {
				return fail(err)
			}
			fmt.Fprintln(stderr, summary)
			if note := ignoredConfigNote(root, path); note != "" {
				fmt.Fprintf(stderr, "Note: %s\n", note)
			}
			if entries, path, err = loadBaseline(configPath, *baselineFile); err != nil {
				return fail(err)
			}
		}
		if entries != nil {
			added, old, gone := boundaries.Split(report.Violations, entries, nil)
			fixed, _ := splitGone(gone, unread)
			report.HasBaseline, report.BaselineFile, report.BaselineStale = true, path, len(fixed)
			report.Violations, report.Baseline = append([]boundaries.Violation{}, added...), append(report.Baseline, old...)
			if len(added) == 0 && (!*strictBaseline || len(old) == 0) {
				report.Status = result.WithoutViolations()
			}
			if *baseline == "" {
				if note := ignoredConfigNote(root, path); note != "" {
					report.Notes = append(report.Notes, note)
				}
			}
		}
	}
	report.ShowBaseline = *strictBaseline
	if *debt {
		listed := report.Baseline
		if !report.HasBaseline {
			listed = report.Violations
		}
		report.Debt = debtOf(listed, graph)
	}

	switch {
	case *jsonMode:
		if err := writeIndentedJSON(stdout, report); err != nil {
			return fail(err)
		}
	case *debt:
		renderDebt(stdout, report)
	default:
		renderCheck(stdout, report)
	}
	switch {
	case *debt && len(report.Unevaluated) == 0 && result.Coverage != analysis.CoverageUnavailable:
		return checkExitPass
	case len(report.Violations) > 0 || *strictBaseline && len(report.Baseline) > 0:
		return checkExitViolation
	case len(report.Unevaluated) > 0 || result.Coverage == analysis.CoverageUnavailable:
		return checkExitUnanswered
	case *strict && report.Status != boundaries.StatusPass:
		return checkExitUnanswered
	}
	return checkExitPass
}

// boundariesPath finds the rules file. A linked worktree reads its own copy
// first, unlike config.json: the rules are part of the branch under check. An
// explicit --setup-root still wins.
func boundariesPath(root string) string {
	if projectpath.ConfiguredSetupRoot() == "" {
		own := filepath.Join(root, ".codemap", boundaries.FileName)
		if _, err := os.Stat(own); err == nil {
			return own
		}
	}
	return filepath.Join(projectpath.CodemapDir(root), boundaries.FileName)
}

func loadBoundaries(root string) (*boundaries.Config, string, error) {
	path := boundariesPath(root)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("no rules at %s; print a draft with: codemap layers --suggest", path)
	}
	if err != nil {
		return nil, "", err
	}
	rules, err := boundaries.Parse(data)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	return rules, path, nil
}

// ignoredConfigNote warns about a rules file that works here and is missing
// from every other clone: some repositories ignore .codemap/, and a
// .codemap/.gitignore written before boundaries.json existed ignores it.
func ignoredConfigNote(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	rel = filepath.ToSlash(rel)
	ignored, rule, err := gitexclude.CheckIgnored(root, rel)
	if err != nil || !ignored {
		return ""
	}
	return fmt.Sprintf("%s is ignored by git (%s), so CI and other clones do not have it; run git add -f %s", rel, strings.TrimSpace(rule), rel)
}

type diffBase struct{ ref, commit string }

func gitOutput(ctx context.Context, root string, env []string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = root
	command.Env = append(os.Environ(), env...)
	out, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// resolveDiffBase returns the commit where this branch left ref, so a violation
// that landed on ref since then is not blamed on the branch.
func resolveDiffBase(ctx context.Context, root, ref string) (diffBase, error) {
	candidates := []string{ref}
	if ref != "" {
		if err := scanner.ValidateGitRef(ref); err != nil {
			return diffBase{}, err
		}
	} else {
		candidates = []string{"main", "origin/main", "master", "origin/master"}
	}
	for _, candidate := range candidates {
		commit, err := gitOutput(ctx, root, nil, "rev-parse", "--verify", "--quiet", candidate+"^{commit}")
		if err != nil {
			continue
		}
		base, err := gitOutput(ctx, root, nil, "merge-base", "HEAD", strings.TrimSpace(commit))
		if err != nil {
			return diffBase{}, fmt.Errorf("no common commit between HEAD and %s; in a shallow clone, fetch full history (actions/checkout: fetch-depth: 0)", candidate)
		}
		return diffBase{candidate, strings.TrimSpace(base)}, nil
	}
	return diffBase{}, fmt.Errorf("--diff found no commit for %s; pass one with --ref", strings.Join(candidates, ", "))
}

// violationsAt runs today's rules on the tree of an older commit. It writes the
// tree to a temporary directory through a private index, so the checkout, its
// index and .git/worktrees are untouched.
func violationsAt(ctx context.Context, root, commit string, rules *boundaries.Config, filters scanner.Filters) (boundaries.Result, map[string]string, error) {
	var none boundaries.Result
	dir, err := os.MkdirTemp("", "codemap-check-*")
	if err != nil {
		return none, nil, err
	}
	defer os.RemoveAll(dir)
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return none, nil, err
	}
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index"), "GIT_LFS_SKIP_SMUDGE=1"}
	if _, err := gitOutput(ctx, root, env, "read-tree", commit); err != nil {
		return none, nil, err
	}
	if _, err := gitOutput(ctx, root, env, "checkout-index", "--all", "--prefix="+filepath.ToSlash(tree)+"/"); err != nil {
		return none, nil, err
	}
	result, _, err := checkTree(ctx, tree, rules, filters, false)
	if err != nil {
		return none, nil, fmt.Errorf("at %s: %w", commit, err)
	}
	// Without this every old violation would be blamed on the branch.
	if result.Coverage == analysis.CoverageUnavailable && len(result.Unevaluated) == 0 {
		return none, nil, fmt.Errorf("no import could be read at %s, so old and new violations cannot be told apart: %s", commit, strings.Join(result.Gaps, "; "))
	}
	if result.SymbolError != nil {
		return none, nil, fmt.Errorf("at %s: %w", commit, result.SymbolError)
	}

	info, err := scanner.GitDiffInfo(ctx, root, commit)
	if err != nil {
		return none, nil, fmt.Errorf("git diff %s: %w", commit, err)
	}
	return result, info.Renamed, nil
}

// baseGapNote names what the scan of the base missed and today's did not: an
// old violation there is listed as new.
func baseGapNote(base diffBase, before, now boundaries.Result) string {
	var gaps []string
	known := slices.Concat(now.Gaps, now.NotChecked)
	for _, gap := range slices.Concat(before.Gaps, before.NotChecked) {
		if !slices.Contains(known, gap) {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) == 0 {
		return ""
	}
	return fmt.Sprintf("not read at %s (%.12s), so violations there count as new: %s", base.ref, base.commit, strings.Join(gaps, "; "))
}

// checkTree runs the rules on one tree. Without import rules it only lists the
// files: a repository with symbol rules alone needs no import graph, except to
// rank --debt.
func checkTree(ctx context.Context, root string, rules *boundaries.Config, filters scanner.Filters, needGraph bool) (boundaries.Result, *scanner.FileGraph, error) {
	var graph *scanner.FileGraph
	unscanned := 0
	if needGraph || len(rules.Forbid) > 0 {
		var err error
		if graph, err = checkGraph(ctx, root, filters); err != nil {
			return boundaries.Result{}, nil, err
		}
	} else {
		files, total, err := scanner.ScanFilesBounded(ctx, root, scanner.NewGitIgnoreCache(root), filters)
		if err != nil {
			return boundaries.Result{}, nil, fmt.Errorf("scanning %s: %w", root, err)
		}
		graph = &scanner.FileGraph{Root: root, KnownFiles: map[string]bool{}}
		for _, file := range files {
			graph.KnownFiles[filepath.ToSlash(file.Path)] = true
		}
		unscanned = total - len(files)
	}
	result := boundaries.Check(rules, graph, isTestPath, symbolFinder(ctx, root))
	if unscanned > 0 {
		result.NotChecked = append(result.NotChecked, fmt.Sprintf("%d of %d files, past max_files", unscanned, unscanned+len(graph.KnownFiles)))
		if len(result.Violations) == 0 {
			result.Status = result.WithoutViolations()
		}
	}
	return result, graph, nil
}

func symbolFinder(ctx context.Context, root string) boundaries.FindFunc {
	return func(files, symbols []string) (scanner.SymbolScan, error) {
		return scanner.FindSymbols(ctx, root, files, symbols)
	}
}

func renderViolations(w io.Writer, label string, violations []boundaries.Violation) {
	for _, v := range violations[:min(len(violations), checkShown)] {
		if v.Kind == boundaries.KindSymbol {
			verb := "uses"
			if v.Call {
				verb = "calls"
			}
			fmt.Fprintf(w, "%s %s: %s:%d %s %s\n", label, v.Rule.ID, printable(v.From), v.Line, verb, v.Symbol)
			renderRule(w, v.Rule)
			continue
		}
		typeOnly := ""
		if v.TypeOnly {
			typeOnly = " (type-only)"
		}
		if v.Direct {
			fmt.Fprintf(w, "%s %s -> %s: %s imports %s%s\n", label, v.Rule.From, v.Rule.To, stepString(v.Chain[0]), printable(v.To), typeOnly)
		} else {
			steps := make([]string, len(v.Chain))
			for i, step := range v.Chain {
				steps[i] = stepString(step)
			}
			fmt.Fprintf(w, "%s %s -> %s: %s reaches %s through %d other file(s)%s\n", label, v.Rule.From, v.Rule.To, printable(v.From), printable(v.To), len(v.Chain)-2, typeOnly)
			fmt.Fprintf(w, "  chain: %s\n", strings.Join(steps, " -> "))
		}
		renderRule(w, v.Rule)
	}
	if more := len(violations) - checkShown; more > 0 {
		fmt.Fprintf(w, "... %d more %s violations: codemap check --json\n", more, label)
	}
}

func renderCheck(w io.Writer, report checkReport) {
	label := "FAIL"
	if report.HasBaseline || report.DiffBase != "" {
		label = "NEW"
	}
	renderViolations(w, label, report.Violations)
	if report.ShowBaseline {
		renderViolations(w, "BASELINE", report.Baseline)
	}
	for _, line := range report.Unevaluated {
		fmt.Fprintf(w, "NOT EVALUATED %s\n", line)
	}

	found := fmt.Sprintf("%d violation(s)", len(report.Violations))
	if report.DiffBase != "" {
		found = fmt.Sprintf("%d new violation(s) since %s (%.12s), %d already there", len(report.Violations), report.DiffRef, report.DiffBase, len(report.Preexisting))
	}
	if report.HasBaseline {
		found = fmt.Sprintf("%d new violation(s), %d baseline", len(report.Violations), len(report.Baseline))
		if len(report.Baseline) > 0 && !report.ShowBaseline {
			found += " (codemap check --debt lists them)"
		}
	}
	fmt.Fprintf(w, "%s: %s. Rules: %d import (%d transitive), %d symbol. Checked %d files and %d imports; no rule covers %d source files.\n",
		strings.ToUpper(string(report.Status)), found, report.Rules-report.SymbolRules, report.Transitive, report.SymbolRules, report.Files, report.Edges, report.Outside)
	renderGaps(w, report)
	if report.BaselineStale > 0 {
		fmt.Fprintf(w, "Fixed since the baseline: %d; drop them with: codemap check --baseline prune\n", report.BaselineStale)
	}
	for _, line := range report.UnusedAllow {
		fmt.Fprintf(w, "Unused exception, safe to delete: %s\n", line)
	}
	for _, note := range report.Notes {
		fmt.Fprintf(w, "Note: %s\n", note)
	}
}

// renderGaps says what the answer above it did not see.
func renderGaps(w io.Writer, report checkReport) {
	if report.Rules > report.SymbolRules {
		renderCoverage(w, report.Coverage.Status, report.Coverage.Gaps)
	}
	if len(report.NotChecked) > 0 {
		fmt.Fprintf(w, "Not checked: %s\n", strings.Join(report.NotChecked, "; "))
	}
}

func renderRule(w io.Writer, rule boundaries.RuleRef) {
	fmt.Fprintf(w, "  rule: %s", rule.ID)
	if rule.Transitive {
		fmt.Fprint(w, ", transitive")
	}
	if rule.Reason != "" {
		fmt.Fprintf(w, " (%s)", rule.Reason)
	}
	fmt.Fprintln(w)
	if rule.Fix != "" {
		fmt.Fprintf(w, "  fix: %s\n", rule.Fix)
	}
}

// explainSchema versions the machine-readable output of --explain.
const explainSchema = "codemap.check.explain/v1"

type explainReport struct {
	Schema        string                  `json:"schema"`
	Config        string                  `json:"config"`
	File          string                  `json:"file,omitempty"`
	Layers        []boundaries.Layer      `json:"layers,omitempty"`
	Forbid        []boundaries.Rule       `json:"forbid"`
	ForbidSymbols []boundaries.SymbolRule `json:"forbid_symbols"`
}

// explainRules prints the rule named what, or every rule that covers the file
// named what.
func explainRules(stdout, stderr io.Writer, root, configPath string, rules *boundaries.Config, what string, jsonMode bool) int {
	report := explainReport{Schema: explainSchema, Config: configPath, Forbid: []boundaries.Rule{}, ForbidSymbols: []boundaries.SymbolRule{}}
	all := rules.IDs()
	ids := []string{what}
	if !slices.Contains(all, what) {
		file := filepath.ToSlash(what)
		if filepath.IsAbs(what) {
			if rel, err := filepath.Rel(root, what); err == nil {
				file = filepath.ToSlash(rel)
			}
		}
		file = path.Clean(file)
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil || info.IsDir() {
			fmt.Fprintf(stderr, "Error: %q is not a rule id or a file; rule ids: %s\n", what, strings.Join(all, ", "))
			return checkExitUnanswered
		}
		report.File, ids = file, rules.Covering(file)
		if rules.IgnoreTests && isTestPath(file) {
			ids = nil
		}
	}
	layers := map[string]bool{}
	for _, rule := range rules.Forbid {
		if slices.Contains(ids, rule.ID) {
			report.Forbid = append(report.Forbid, rule)
			layers[rule.From], layers[rule.To] = true, true
		}
	}
	for _, rule := range rules.ForbidSymbols {
		if slices.Contains(ids, rule.ID) {
			report.ForbidSymbols = append(report.ForbidSymbols, rule)
		}
	}
	paths := map[string]string{}
	for _, layer := range rules.Layers {
		paths[layer.Name] = strings.Join(layer.Paths, ", ")
		if layers[layer.Name] {
			report.Layers = append(report.Layers, layer)
		}
	}
	if jsonMode {
		if err := writeIndentedJSON(stdout, report); err != nil {
			fmt.Fprintf(stderr, "Error encoding JSON: %v\n", err)
			return checkExitUnanswered
		}
		return checkExitPass
	}
	if report.File != "" {
		fmt.Fprintf(stdout, "%s: %d of %d rules cover this file (%s)\n", printable(report.File), len(ids), len(all), configPath)
	}
	note := func(reason, fix string) {
		if reason != "" {
			fmt.Fprintf(stdout, "  reason: %s\n", reason)
		}
		if fix != "" {
			fmt.Fprintf(stdout, "  fix: %s\n", fix)
		}
		if report.File == "" {
			fmt.Fprintf(stdout, "  config: %s\n", configPath)
		}
	}
	for _, rule := range report.Forbid {
		kind := "directly"
		if rule.Transitive {
			kind = "directly or through files in neither layer"
		}
		fmt.Fprintf(stdout, "%s\n  %s (%s) must not import %s (%s), %s\n", rule.ID, rule.From, paths[rule.From], rule.To, paths[rule.To], kind)
		note(rule.Reason, rule.Fix)
	}
	for _, rule := range report.ForbidSymbols {
		except := ""
		if len(rule.Except) > 0 {
			except = " except " + strings.Join(rule.Except, ", ")
		}
		fmt.Fprintf(stdout, "%s\n  %s must not be used in %s%s\n", rule.ID, strings.Join(rule.Symbol, ", "), strings.Join(rule.In, ", "), except)
		note(rule.Reason, rule.Fix)
	}
	return checkExitPass
}
