package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"codemap/boundaries"
	"codemap/scanner"
)

// commentsSchema versions the machine-readable output of `codemap comments`.
const commentsSchema = "codemap.comments/v1"

const (
	// commentsShown bounds each list printed as text; --json lists all.
	commentsShown = 20
	// commentExcerpt bounds the quoted comment, in characters.
	commentExcerpt = 80
	// pairDistance is how many lines below a comment a banned symbol still
	// counts as what the comment is about.
	pairDistance = 2
)

type commentsReport struct {
	Schema   string        `json:"schema"`
	Root     string        `json:"root"`
	DiffRef  string        `json:"diff_ref,omitempty"`
	DiffBase string        `json:"diff_base,omitempty"`
	Lines    int           `json:"comment_lines"`
	NoURL    int           `json:"comment_lines_without_url"`
	Files    []commentFile `json:"files"`
	// Paired comments sit next to a use of a symbol forbid_symbols bans.
	Paired     []pairedComment `json:"paired"`
	Marked     []markedComment `json:"marked"`
	NotChecked []string        `json:"not_checked,omitempty"`
}

type commentFile struct {
	File  string `json:"file"`
	Lines int    `json:"comment_lines"`
	NoURL int    `json:"comment_lines_without_url"`
}

type markedComment struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Marker string `json:"marker"`
	Text   string `json:"text"`
}

type pairedComment struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Text   string `json:"text"`
	Marker string `json:"marker,omitempty"`
	Rule   string `json:"rule"`
	Symbol string `json:"symbol"`
	// SymbolLine is where the file uses Symbol.
	SymbolLine int `json:"symbol_line"`
}

var (
	// commentMarker is a word people use to say the code is not the real fix.
	commentMarker = regexp.MustCompile(`\b(?:TODO|FIXME|HACK|XXX)\b|(?i:\b(?:hack|hacky|work-?around|for now|temporary (?:fix|solution|patch|measure)|quick fix)\b)`)
	commentURL    = regexp.MustCompile(`https?://`)
)

func runCommentsSubcommand(args []string, launchDir string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("comments", flag.ContinueOnError)
	fs.SetOutput(stderr)
	diff := fs.Bool("diff", false, "Only comments added since the merge base with --ref")
	ref := fs.String("ref", "", "With --diff: branch or commit to compare against (default: main, else origin/main, master, origin/master)")
	jsonMode := fs.Bool("json", false, "Emit a single JSON object")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: codemap comments [options]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Count comments in Go, JS and TS files, and list the ones that name a workaround or sit")
		fmt.Fprintln(stderr, "next to a symbol .codemap/boundaries.json bans. It reports; it never fails a build.")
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
	fail := func(err error) int {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		return fail(fmt.Errorf("unexpected argument %q; codemap comments reads the current repository (use -C <repo> to change it)", fs.Arg(0)))
	}
	if *ref != "" && !*diff {
		return fail(errors.New("--ref needs --diff"))
	}
	root, err := resolveCheckRoot(launchDir)
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	report := commentsReport{Schema: commentsSchema, Root: root, Files: []commentFile{}, Paired: []pairedComment{}, Marked: []markedComment{}}
	scanned, total, err := scanner.ScanFilesBounded(ctx, root, scanner.NewGitIgnoreCache(root), checkFilters(root))
	if err != nil {
		return fail(err)
	}
	var added map[string]map[int]bool // nil line set: every line
	if *diff {
		base, err := resolveDiffBase(ctx, root, *ref)
		if err != nil {
			return fail(err)
		}
		report.DiffRef, report.DiffBase = base.ref, base.commit
		if added, err = addedLines(ctx, root, base.commit); err != nil {
			return fail(err)
		}
	}
	var files []string
	other := map[string]int{}
	for _, file := range scanned {
		path := filepath.ToSlash(file.Path)
		if _, ok := added[path]; *diff && !ok {
			continue
		}
		if scanner.SymbolLanguage(path) {
			files = append(files, path)
		} else if scanner.IsSourceExt(file.Ext) || scanner.EmbedsScript(path) {
			other[file.Ext]++
		}
	}
	scan, err := scanner.FindComments(ctx, root, files)
	if err != nil {
		return fail(err)
	}
	extensions := make([]string, 0, len(other))
	for ext := range other {
		extensions = append(extensions, ext)
	}
	sort.Strings(extensions)
	for _, ext := range extensions {
		report.NotChecked = append(report.NotChecked, fmt.Sprintf("%d %s file(s)", other[ext], ext))
	}
	if total > len(scanned) {
		report.NotChecked = append(report.NotChecked, fmt.Sprintf("%d of %d files, past max_files", total-len(scanned), total))
	}
	if len(scan.LongLines) > 0 {
		report.NotChecked = append(report.NotChecked, fmt.Sprintf("%d file(s) with a line over 16 KiB (first: %s)", len(scan.LongLines), scan.LongLines[0]))
	}

	comments := scan.Comments
	if *diff {
		comments = nil
		for _, comment := range scan.Comments {
			if part, ok := addedPart(comment, added[comment.File]); ok {
				comments = append(comments, part)
			}
		}
	}
	uses, gaps, err := bannedUses(ctx, root, comments)
	if err != nil {
		return fail(err)
	}
	report.NotChecked = append(report.NotChecked, gaps...)
	report.collect(comments, uses)

	if *jsonMode {
		if err := writeIndentedJSON(stdout, report); err != nil {
			return fail(err)
		}
		return 0
	}
	renderComments(stdout, report)
	return 0
}

// addedPart keeps the lines of comment that the diff added.
func addedPart(comment scanner.Comment, added map[int]bool) (scanner.Comment, bool) {
	if added == nil {
		return comment, true
	}
	part := scanner.Comment{File: comment.File, Trailing: comment.Trailing}
	for i, text := range comment.Lines {
		if added[comment.Line+i] {
			if part.Line == 0 {
				part.Line = comment.Line + i
			}
			part.Lines = append(part.Lines, text)
		}
	}
	return part, part.Line > 0
}

// bannedUses runs the symbol rules on the files that have a comment. A
// repository without rules has none.
func bannedUses(ctx context.Context, root string, comments []scanner.Comment) (map[string][]boundaries.Violation, []string, error) {
	if _, err := os.Stat(boundariesPath(root)); errors.Is(err, os.ErrNotExist) || len(comments) == 0 {
		return nil, nil, nil
	}
	rules, _, err := loadBoundaries(root)
	if err != nil {
		return nil, nil, err
	}
	files := map[string]bool{}
	for _, comment := range comments {
		files[comment.File] = true
	}
	only := *rules
	only.Forbid, only.ForbidSymbols = nil, nil
	for _, rule := range rules.ForbidSymbols {
		for file := range files {
			if rule.Covers(file) {
				only.ForbidSymbols = append(only.ForbidSymbols, rule)
				break
			}
		}
	}
	if len(only.ForbidSymbols) == 0 {
		return nil, nil, nil
	}
	result := boundaries.Check(&only, &scanner.FileGraph{Root: root, KnownFiles: files}, isTestPath, symbolFinder(ctx, root))
	uses := map[string][]boundaries.Violation{}
	for _, v := range result.Violations {
		uses[v.From] = append(uses[v.From], v)
	}
	return uses, append(result.NotChecked, result.Unevaluated...), nil
}

func (report *commentsReport) collect(comments []scanner.Comment, uses map[string][]boundaries.Violation) {
	for _, comment := range comments {
		if n := len(report.Files); n == 0 || report.Files[n-1].File != comment.File {
			report.Files = append(report.Files, commentFile{File: comment.File})
		}
		file := &report.Files[len(report.Files)-1]
		file.Lines += len(comment.Lines)
		report.Lines += len(comment.Lines)
		if !commentURL.MatchString(strings.Join(comment.Lines, "\n")) {
			file.NoURL += len(comment.Lines)
			report.NoURL += len(comment.Lines)
		}

		// The line to quote: the one with the marker, else the first with words.
		at, marker := -1, ""
		for i, line := range comment.Lines {
			if found := commentMarker.FindString(line); found != "" {
				at, marker = i, found
				break
			}
			if at < 0 && commentText(line) != "" {
				at = i
			}
		}
		at = max(at, 0)
		line, text := comment.Line+at, commentText(comment.Lines[at])

		// A comment explains the code beside it or just below it. Pairing across
		// a whole file is noise: in excalidraw's App.tsx the two can be thousands
		// of lines apart.
		paired, last := false, comment.End()
		if !comment.Trailing {
			last += pairDistance
		}
		for _, use := range uses[comment.File] {
			if use.Line >= comment.Line && use.Line <= last {
				report.Paired = append(report.Paired, pairedComment{File: comment.File, Line: line, Text: text, Marker: marker, Rule: use.Rule.ID, Symbol: use.Symbol, SymbolLine: use.Line})
				paired = true
				break
			}
		}
		if marker != "" && !paired {
			report.Marked = append(report.Marked, markedComment{File: comment.File, Line: line, Marker: marker, Text: text})
		}
	}
	sort.SliceStable(report.Files, func(i, j int) bool { return report.Files[i].Lines > report.Files[j].Lines })
}

// commentText is one comment line without its delimiters, cut to
// commentExcerpt characters and without control or invisible characters, so a
// comment cannot add lines or hidden text to the output.
func commentText(line string) string {
	line = strings.TrimLeft(line, "/*! \t")
	line = strings.TrimSpace(strings.TrimSuffix(line, "*/"))
	line = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, line)
	if runes := []rune(line); len(runes) > commentExcerpt {
		line = string(runes[:commentExcerpt]) + "..."
	}
	return line
}

func renderComments(w io.Writer, report commentsReport) {
	scope := ""
	if report.DiffBase != "" {
		scope = fmt.Sprintf(" added since %s (%.12s)", report.DiffRef, report.DiffBase)
	}
	fmt.Fprintf(w, "=== Comments%s: %d line(s) in %d file(s), %d without a URL ===\n", scope, report.Lines, len(report.Files), report.NoURL)
	more := func(total int) {
		if total > commentsShown {
			fmt.Fprintf(w, "  ... %d more: codemap comments --json\n", total-commentsShown)
		}
	}
	if len(report.Paired) > 0 {
		fmt.Fprintln(w, "Next to a banned symbol (remove the cause, not only the comment):")
		for _, pair := range report.Paired[:min(len(report.Paired), commentsShown)] {
			fmt.Fprintf(w, "  %s:%d %q next to %s at line %d (rule %s)\n", printable(pair.File), pair.Line, pair.Text, pair.Symbol, pair.SymbolLine, pair.Rule)
		}
		more(len(report.Paired))
	}
	if len(report.Marked) > 0 {
		fmt.Fprintln(w, "Names a workaround:")
		for _, marked := range report.Marked[:min(len(report.Marked), commentsShown)] {
			fmt.Fprintf(w, "  %s:%d %q\n", printable(marked.File), marked.Line, marked.Text)
		}
		more(len(report.Marked))
	}
	if len(report.Files) > 0 {
		fmt.Fprintln(w, "Most comment lines:")
		for _, file := range report.Files[:min(len(report.Files), 5)] {
			fmt.Fprintf(w, "  %s  %d\n", printable(file.File), file.Lines)
		}
	}
	if len(report.NotChecked) > 0 {
		fmt.Fprintf(w, "Not checked: %s\n", strings.Join(report.NotChecked, "; "))
	}
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// addedLines returns the line numbers each changed file gained since commit,
// uncommitted changes included. An untracked file maps to nil: every line.
func addedLines(ctx context.Context, root, commit string) (map[string]map[int]bool, error) {
	info, err := scanner.GitDiffInfo(ctx, root, commit)
	if err != nil {
		return nil, err
	}
	patch, err := gitOutput(ctx, root, nil, "-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--unified=0", "--relative", "--src-prefix=a/", "--dst-prefix=b/", commit, "--")
	if err != nil {
		return nil, err
	}
	added := map[string]map[int]bool{}
	file, body := "", 0 // body counts the hunk lines still to skip
	for _, line := range strings.Split(patch, "\n") {
		if body > 0 && !strings.HasPrefix(line, `\`) {
			body--
			continue
		}
		if name, ok := strings.CutPrefix(line, "+++ "); ok {
			// Git ends a name that has a space with a tab, and quotes odd ones.
			name = strings.TrimSuffix(name, "\t")
			if unquoted, err := strconv.Unquote(name); err == nil {
				name = unquoted
			}
			file = strings.TrimPrefix(name, "b/")
			continue
		}
		match := hunkHeader.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		count := func(text string) int {
			if text == "" {
				return 1
			}
			n, _ := strconv.Atoi(text)
			return n
		}
		first, gained := count(match[2]), count(match[3])
		body = count(match[1]) + gained
		if added[file] == nil {
			added[file] = map[int]bool{}
		}
		for i := range gained {
			added[file][first+i] = true
		}
	}
	for file := range info.Untracked {
		added[file] = nil
	}
	return added, nil
}
