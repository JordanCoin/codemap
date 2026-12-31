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
	"runtime"
	"sort"
	"strings"
	"time"

	"codemap/cmd"
	"codemap/config"
	"codemap/scanner"
	"codemap/session"
	"codemap/watch"
)

// sessionRows bounds each list of the text output: the map is meant for an
// agent's context, which rereads it on every later request.
const sessionRows = 8

const (
	// sessionProbes is how many transcripts to open while looking for one that
	// edited this repository, and sessionProbing when to stop looking.
	sessionProbes  = 30
	sessionProbing = 4 * time.Second
	// sessionSearching bounds the search of transcripts from parent directories
	// for the repository's path, and sessionListed the rows of --list.
	sessionSearching = 3 * time.Second
	sessionListed    = 20
)

type sessionReport struct {
	*session.Map
	Picked   string        `json:"picked"`
	Coverage checkCoverage `json:"coverage"`
}

func runSessionSubcommand(args []string, launchDir string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("session", flag.ContinueOnError)
	fs.SetOutput(stderr)
	id := fs.String("id", "", "Session id, or the start of one (see --list)")
	transcript := fs.String("transcript", "", "Read this transcript file")
	ref := fs.String("ref", "", "No transcript: map the changes since this git ref instead")
	list := fs.Bool("list", false, "List the sessions that touched this repository, newest first")
	all := fs.Bool("all", false, "Print every row instead of the first 8 of each list")
	jsonMode := fs.Bool("json", false, "Emit a single JSON object")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: codemap session [options]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Prototype. Map one agent session onto this repository: the files each agent and")
		fmt.Fprintln(stderr, "sub-agent edited, in which worktree, whose view of a file is out of date, and the")
		fmt.Fprintln(stderr, "files tied to those edits that the transcript does not show anyone opening.")
		fmt.Fprintln(stderr, "Reads Claude Code, Codex and Cursor transcripts on this machine and sends nothing.")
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
		fmt.Fprintf(stderr, "Error: unexpected argument %q; codemap session reads the current repository (use -C <repo> to change it)\n", fs.Arg(0))
		return 2
	}
	if strings.HasPrefix(*ref, "-") {
		fmt.Fprintf(stderr, "Error: invalid ref %q\n", *ref)
		return 2
	}
	root, err := resolveCheckRoot(launchDir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	ctx := context.Background()
	trees := session.Worktrees(ctx, root)

	if *list {
		return listSessions(stdout, launchDir, trees)
	}
	s, picked, err := pickSession(ctx, root, launchDir, trees, *id, *transcript, *ref)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	report := sessionReport{Map: session.Build(ctx, s, trees), Picked: picked}
	report.FindUnattributed(ctx)
	report.Coverage = findSessionChecks(ctx, root, report.Map)
	if *jsonMode {
		if err := writeIndentedJSON(stdout, report); err != nil {
			fmt.Fprintf(stderr, "Error encoding JSON: %v\n", err)
			return 1
		}
		return 0
	}
	rows := sessionRows
	if *all {
		rows = 1 << 30
	}
	renderSession(stdout, report, rows)
	return 0
}

func sessionCandidates(launchDir string, trees []session.Worktree) []session.Candidate {
	dirs := []string{launchDir}
	for _, tree := range trees {
		dirs = append(dirs, tree.Path)
		if resolved, err := filepath.EvalSymlinks(tree.Path); err == nil {
			dirs = append(dirs, resolved)
		}
	}
	return session.Find(session.DefaultHomes(os.Getenv), dirs)
}

func pickSession(ctx context.Context, root, launchDir string, trees []session.Worktree, id, transcript, ref string) (*session.Session, string, error) {
	if ref != "" {
		s, err := session.FromGit(ctx, root, ref)
		if err != nil {
			err = fmt.Errorf("git cannot compare with %q", ref)
		}
		return s, "--ref", err
	}
	if transcript != "" {
		s, err := session.Open(context.Background(), transcript)
		return s, "--transcript", err
	}
	candidates := sessionCandidates(launchDir, trees)
	picked := "--id"
	if id == "" {
		// Set by the agent whose command this is, so no guess is needed.
		for _, env := range []string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
			for _, c := range candidates {
				if value := os.Getenv(env); value != "" && c.ID == value {
					id, picked = value, env
				}
			}
		}
	}
	if value := os.Getenv("CURSOR_TRANSCRIPT_PATH"); id == "" && value != "" {
		for _, c := range candidates {
			if c.Source == session.SourceCursor && c.Path == value {
				id, picked = c.ID, "CURSOR_TRANSCRIPT_PATH"
			}
		}
	}
	if id != "" {
		var matches []session.Candidate
		for _, c := range candidates {
			if strings.HasPrefix(c.ID, id) {
				matches = append(matches, c)
			}
		}
		switch len(matches) {
		case 0:
			return nil, "", fmt.Errorf("no transcript started in this repository, its worktrees or a parent directory has id %q; codemap session --list shows them", id)
		case 1:
			s, err := matches[0].Load()
			return s, picked, err
		}
		return nil, "", fmt.Errorf("%d sessions start with %q; give more of the id", len(matches), id)
	}
	// A short session that only looked around is rarely the one meant.
	var edited, looked *session.Session
	opened, begun := 0, time.Now()
	eachLikely(candidates, trees, sessionSearching, func(c session.Candidate) bool {
		opened++
		if s, err := c.Load(); err == nil {
			if session.Edits(s, trees) {
				edited = s
			} else if looked == nil && session.Touches(s, trees) {
				looked = s
			}
		}
		return edited == nil && opened < sessionProbes && time.Since(begun) < sessionProbing
	})
	if edited != nil {
		return edited, "newest transcript with an edit in this repository", nil
	}
	if looked != nil {
		return looked, "newest transcript that touches this repository; none of those read has an edit here", nil
	}
	return nil, "", fmt.Errorf("no Claude Code, Codex or Cursor transcript touches this repository (%d for this directory and its parents, %d opened); codemap session --ref <ref> maps the git changes instead", len(candidates), opened)
}

// eachLikely calls fn, newest first, for the transcripts that were started in
// the repository or hold its path, until fn returns false. A session of a
// parent directory is searched for the path, which is much cheaper than
// parsing it: many at once, while the caller works on the ones already found.
// It returns how many were left unsearched when the time was up.
func eachLikely(candidates []session.Candidate, trees []session.Worktree, budget time.Duration, fn func(session.Candidate) bool) (unsearched int) {
	const (
		no = iota
		yes
		late
	)
	var paths []string
	for _, tree := range trees {
		paths = append(paths, tree.Path)
	}
	verdicts := make([]chan int, len(candidates))
	for i := range verdicts {
		verdicts[i] = make(chan int, 1)
	}
	deadline := time.Now().Add(budget)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		slots := make(chan struct{}, runtime.GOMAXPROCS(0))
		for i, c := range candidates {
			if c.Own {
				verdicts[i] <- yes
				continue
			}
			select {
			case <-stop:
				return
			case slots <- struct{}{}:
			}
			if time.Now().After(deadline) {
				verdicts[i] <- late
				<-slots
				continue
			}
			go func() {
				defer func() { <-slots }()
				if c.Mentions(paths) {
					verdicts[i] <- yes
				} else {
					verdicts[i] <- no
				}
			}()
		}
	}()
	for i, c := range candidates {
		switch <-verdicts[i] {
		case late:
			unsearched++
		case yes:
			if !fn(c) {
				return unsearched
			}
		}
	}
	return unsearched
}

func listSessions(w io.Writer, launchDir string, trees []session.Worktree) int {
	fmt.Fprintln(w, "=== Sessions started in this repository, or in a parent directory and naming its path ===")
	shown := 0
	unsearched := eachLikely(sessionCandidates(launchDir, trees), trees, sessionSearching, func(c session.Candidate) bool {
		where := "started here"
		if !c.Own {
			where = "started in a parent directory"
		}
		fmt.Fprintf(w, "  %s  %-6s  last written %s  %s\n", printable(c.ID), c.Source, cmd.Clock(c.ModTime, time.Time{}), where)
		shown++
		return shown < sessionListed
	})
	if shown == 0 {
		fmt.Fprintln(w, "  none found")
	}
	if shown == sessionListed {
		fmt.Fprintf(w, "Newest %d only; an older one still opens with --id\n", sessionListed)
	}
	if unsearched > 0 {
		fmt.Fprintf(w, "Not searched in time: %s from parent directories; each still opens with --id\n", cmd.Count(unsearched, "older session"))
	}
	fmt.Fprintln(w, "Next: codemap session --id <id>")
	return 0
}

// findSessionChecks fills in the files tied to the edits. The names need only
// the source text, so they are still found when there is no import graph.
func findSessionChecks(ctx context.Context, root string, m *session.Map) checkCoverage {
	if len(m.Edits) == 0 {
		return checkCoverage{}
	}
	cfg := config.Load(root)
	var inventory []string
	out, err := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return checkCoverage{Status: "unavailable", Gaps: []string{"git ls-files failed"}}
	}
	for _, path := range strings.Split(string(out), "\x00") {
		if ext := filepath.Ext(path); scanner.IsSourceExt(ext) && scanner.MatchesFilters(path, ext, cfg.Only, cfg.Exclude) {
			inventory = append(inventory, path)
		}
	}
	graph, _ := watch.ValidateCachedGraph(watch.ReadState(root), root, cfg)
	if graph == nil {
		if graph, err = checkGraph(ctx, root, scanner.ConfiguredFilters(root)); err != nil {
			m.FindChecks(ctx, inventory, func(string) []string { return nil })
			return checkCoverage{Status: "unavailable", Gaps: []string{"no import graph, names only: " + err.Error()}}
		}
	}
	m.FindChecks(ctx, inventory, func(path string) []string { return graph.Importers[path] })
	return checkCoverage{Status: string(graph.Coverage.EffectiveStatus()), Gaps: graph.Coverage.Notes}
}

func renderSession(w io.Writer, r sessionReport, rows int) {
	cmd.WriteSessionHeader(w, r.Map, r.Picked)
	cmd.WriteSessionFacts(w, r.Map, rows, rows)
	more := func(total int) {
		if total > rows {
			fmt.Fprintf(w, "  ... %d more: codemap session --all\n", total-rows)
		}
	}

	var checks []session.Check
	after := 0
	for _, check := range r.Checks {
		if check.Record == session.RecordOpenedAfter {
			after++
			continue
		}
		checks = append(checks, check)
	}
	edits := "the edits"
	if r.Focus > 0 {
		edits = fmt.Sprintf("the %d most recently edited files", r.Focus)
	}
	if len(checks) > 0 {
		fmt.Fprintf(w, "Not edited, but uses a name %s touched (rarest names first; a shared name is a place to look, not a proven break)\n", edits)
		for _, check := range checks[:min(len(checks), rows)] {
			var names []string
			for _, use := range check.Names {
				name := fmt.Sprintf("%s :%d", use.Name, use.Line)
				if use.Removed {
					name += " (gone from the edited files)"
				}
				names = append(names, name)
			}
			line := fmt.Sprintf("  %s  %s", printable(check.Path), strings.Join(names, ", "))
			if len(check.Imports) > 0 {
				line += " · imports " + printable(check.Imports[0])
				if n := len(check.Imports) - 1; n > 0 {
					line += fmt.Sprintf(" +%d", n)
				}
			}
			switch check.Record {
			case session.RecordNone:
				line += " · no record of anyone opening it"
			case session.RecordNamed:
				line += " · named in a command, no record of anyone opening it"
			case session.RecordOpened:
				line += fmt.Sprintf(" · %s opened it %s, no record of whether that was before the edit", printable(check.OpenedBy), cmd.SessionClock(r.Map, *check.OpenedAt))
			case session.RecordOpenedBefore:
				line += fmt.Sprintf(" · %s opened it %s, before the edit", printable(check.OpenedBy), cmd.SessionClock(r.Map, *check.OpenedAt))
			}
			fmt.Fprintln(w, line)
		}
		more(len(checks))
	}
	if after > 0 {
		fmt.Fprintf(w, "Left out: %s with a shared name, opened after the edit\n", cmd.Count(after, "file"))
	}
	if r.ImportOnly > 0 {
		fmt.Fprintf(w, "Left out: %s that import an edited file and share no rare name with the edits; codemap --importers <file>\n", cmd.Count(r.ImportOnly, "file"))
	}

	if r.Outside > 0 {
		fmt.Fprintf(w, "Not in this map: %s the session edited outside this repository\n", cmd.Count(r.Outside, "file"))
	}
	if len(r.Unread) > 0 {
		var tools []string
		for tool := range r.Unread {
			tools = append(tools, tool)
		}
		sort.Slice(tools, func(i, j int) bool {
			if a, b := r.Unread[tools[i]], r.Unread[tools[j]]; a != b {
				return a > b
			}
			return tools[i] < tools[j]
		})
		for i, tool := range tools {
			tools[i] = fmt.Sprintf("%s x%d", printable(tool), r.Unread[tool])
		}
		shown := strings.Join(tools[:min(len(tools), 5)], ", ")
		if n := len(tools) - 5; n > 0 {
			shown += fmt.Sprintf(" +%d more", n)
		}
		fmt.Fprintf(w, "Not seen: files used through %s\n", shown)
	}
	if r.Scripts > 0 {
		fmt.Fprintf(w, "Not seen: files written by %s whose target codemap could not read, and by formatters, git apply or git merge\n", cmd.Count(r.Scripts, "inline script"))
	}
	if r.Unconfirmed {
		fmt.Fprintln(w, "Not known: which of these edits failed, and exact times; Cursor records neither, so ~ is the time of the message the agent was working on")
	}
	if r.Missing > 0 {
		fmt.Fprintf(w, "Not seen: anything done by %s the transcript says started, with no transcript on this machine\n", cmd.Count(r.Missing, "sub-agent"))
	}
	if r.Skipped > 0 {
		fmt.Fprintf(w, "Not read: %s of the transcript\n", cmd.Count(r.Skipped, "record"))
	}
	for _, edit := range r.Edits {
		if edit.Worktree != "" {
			fmt.Fprintf(w, "Names and imports were looked up in %s, not in the other worktrees\n", printable(r.Root))
			break
		}
	}
	renderCoverage(w, r.Coverage.Status, r.Coverage.Gaps)
}
