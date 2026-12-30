package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	Unevaluated []string               `json:"unevaluated,omitempty"`
	UnusedAllow []string               `json:"unused_allow,omitempty"`
	Notes       []string               `json:"notes,omitempty"`
	Coverage    checkCoverage          `json:"coverage"`
	Rules       int                    `json:"rules"`
	Transitive  int                    `json:"transitive_rules"`
	Files       int                    `json:"files_checked"`
	Edges       int                    `json:"edges_checked"`
	Outside     int                    `json:"source_files_outside_rules"`
}

func runCheckSubcommand(args []string, launchDir string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	diff := fs.Bool("diff", false, "Fail only on violations that are not at the merge base with --ref")
	ref := fs.String("ref", "", "With --diff: branch or commit to compare against (default: main, else origin/main, master, origin/master)")
	strict := fs.Bool("strict", false, "Exit 2, not 0, when nothing is violated but an import edge is missing")
	jsonMode := fs.Bool("json", false, "Emit a single JSON object")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: codemap check [options]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Enforce the import rules in .codemap/boundaries.json over the resolved import graph.")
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

	report := checkReport{Schema: checkSchema, Status: boundaries.StatusUnknown, Violations: []boundaries.Violation{}, Preexisting: []boundaries.Violation{}, Coverage: checkCoverage{Status: string(analysis.CoverageUnavailable)}}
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
	report.Rules = len(rules.Forbid)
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
	graph, err := checkGraph(ctx, root, filters)
	if err != nil {
		return fail(err)
	}
	result := boundaries.Check(rules, graph, isTestPath)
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
			splitViolations(&report, before.Violations, renamed)
			if note := baseGapNote(base, before, result); note != "" && len(report.Violations) > 0 {
				report.Notes = append(report.Notes, note)
			}
			if len(report.Violations) == 0 {
				report.Status = boundaries.StatusPass
				if len(result.Unevaluated) > 0 || result.Coverage != analysis.CoverageComplete {
					report.Status = boundaries.StatusUnknown
				}
			}
		}
	}

	if *jsonMode {
		if err := writeIndentedJSON(stdout, report); err != nil {
			return fail(err)
		}
	} else {
		renderCheck(stdout, report)
	}
	switch {
	case len(report.Violations) > 0:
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
	graph, err := checkGraph(ctx, tree, filters)
	if err != nil {
		return none, nil, fmt.Errorf("at %s: %w", commit, err)
	}
	result := boundaries.Check(rules, graph, isTestPath)
	if result.Coverage == analysis.CoverageUnavailable && len(result.Unevaluated) == 0 {
		return none, nil, fmt.Errorf("no import could be read at %s, so old and new violations cannot be told apart: %s", commit, strings.Join(result.Gaps, "; "))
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
	for _, gap := range before.Gaps {
		if !slices.Contains(now.Gaps, gap) {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) == 0 {
		return ""
	}
	return fmt.Sprintf("not read at %s (%.12s), so violations there count as new: %s", base.ref, base.commit, strings.Join(gaps, "; "))
}

// splitViolations moves the violations that were already there to Preexisting.
// A renamed file is compared under its old name.
func splitViolations(report *checkReport, old []boundaries.Violation, renamed map[string]string) {
	before := map[string]bool{}
	for _, violation := range old {
		before[violation.Key()] = true
	}
	introduced := []boundaries.Violation{}
	for _, violation := range report.Violations {
		old := violation
		if from, ok := renamed[old.From]; ok {
			old.From = from
		}
		moved := old
		moved.To = boundaries.RenamedTarget(old.To, renamed)
		if before[old.Key()] || before[moved.Key()] {
			report.Preexisting = append(report.Preexisting, violation)
		} else {
			introduced = append(introduced, violation)
		}
	}
	report.Violations = introduced
}

func renderCheck(w io.Writer, report checkReport) {
	for _, v := range report.Violations[:min(len(report.Violations), checkShown)] {
		typeOnly := ""
		if v.TypeOnly {
			typeOnly = " (type-only)"
		}
		if v.Direct {
			fmt.Fprintf(w, "FAIL %s -> %s: %s imports %s%s\n", v.Rule.From, v.Rule.To, stepString(v.Chain[0]), printable(v.To), typeOnly)
		} else {
			steps := make([]string, len(v.Chain))
			for i, step := range v.Chain {
				steps[i] = stepString(step)
			}
			fmt.Fprintf(w, "FAIL %s -> %s: %s reaches %s through %d other file(s)%s\n", v.Rule.From, v.Rule.To, printable(v.From), printable(v.To), len(v.Chain)-2, typeOnly)
			fmt.Fprintf(w, "  chain: %s\n", strings.Join(steps, " -> "))
		}
		kind := "forbid"
		if v.Rule.Transitive {
			kind = "forbid transitive"
		}
		fmt.Fprintf(w, "  rule: %s %s -> %s", kind, v.Rule.From, v.Rule.To)
		if v.Rule.Reason != "" {
			fmt.Fprintf(w, " (%s)", v.Rule.Reason)
		}
		fmt.Fprintln(w)
	}
	if more := len(report.Violations) - checkShown; more > 0 {
		fmt.Fprintf(w, "... %d more violations: codemap check --json\n", more)
	}
	for _, line := range report.Unevaluated {
		fmt.Fprintf(w, "NOT EVALUATED %s\n", line)
	}

	found := fmt.Sprintf("%d violation(s)", len(report.Violations))
	if report.DiffBase != "" {
		found = fmt.Sprintf("%d new violation(s) since %s (%.12s), %d already there", len(report.Violations), report.DiffRef, report.DiffBase, len(report.Preexisting))
	}
	fmt.Fprintf(w, "%s: %s. %d rule(s), %d of them transitive; %d files and %d imports checked, %d source files in no rule's \"from\" layer.\n",
		strings.ToUpper(string(report.Status)), found, report.Rules, report.Transitive, report.Files, report.Edges, report.Outside)
	renderCoverage(w, report.Coverage.Status, report.Coverage.Gaps)
	for _, line := range report.UnusedAllow {
		fmt.Fprintf(w, "Unused exception, safe to delete: %s\n", line)
	}
	for _, note := range report.Notes {
		fmt.Fprintf(w, "Note: %s\n", note)
	}
}
