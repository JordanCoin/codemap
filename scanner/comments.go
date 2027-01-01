package scanner

import (
	"bytes"
	"context"
	"fmt"
	goscanner "go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Comment is one comment, or a run of line comments with nothing between them.
type Comment struct {
	File  string
	Line  int // 1-based, first line
	Lines []string
	// Trailing is true when code comes before it on its first line.
	Trailing bool
}

// End is the last line of the comment.
func (c Comment) End() int { return c.Line + len(c.Lines) - 1 }

// CommentScan is every comment found, and the files left out.
type CommentScan struct {
	Comments  []Comment
	LongLines []string // generated or minified (#269)
}

// goDirective matches comments the Go toolchain reads.
var goDirective = regexp.MustCompile(`^//(?:go:|export |line |\s*\+build )`)

// FindComments lists the comments of the Go, JS and TS files among files.
// Go directives such as //go:build are code, not comments.
func FindComments(ctx context.Context, root string, files []string) (CommentScan, error) {
	var scan CommentScan
	var js []string
	sources := map[string][]byte{}
	languages := map[string]bool{}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return scan, err
		}
		if !SymbolLanguage(file) {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(file))
		source, err := os.ReadFile(full)
		if err != nil {
			return scan, fmt.Errorf("reading %s: %w", file, err)
		}
		if jsGrammar(file) == "" {
			scan.Comments = append(scan.Comments, goComments(file, source)...)
			continue
		}
		// Only these two spellings start a comment.
		if !bytes.Contains(source, []byte("//")) && !bytes.Contains(source, []byte("/*")) {
			continue
		}
		if hasLineLongerThan(full, astGrepMaxLineBytes) {
			scan.LongLines = append(scan.LongLines, file)
			continue
		}
		js = append(js, file)
		sources[file] = source
		languages[jsGrammar(file)] = true
	}
	if len(js) > 0 {
		var rules []string
		for _, language := range []string{"typescript", "tsx", "javascript"} {
			if languages[language] {
				rules = append(rules, fmt.Sprintf("id: %s-comment\nlanguage: %s\nrule: {kind: comment}", language, language))
			}
		}
		matches, err := runAstGrepRules(ctx, root, strings.Join(rules, "\n---\n"), js)
		if err != nil {
			return scan, err
		}
		for _, file := range js {
			var found []Comment
			for _, match := range matches[file] {
				found = append(found, Comment{File: file, Line: match.Range.Start.Line + 1, Lines: strings.Split(match.Text, "\n")})
			}
			sort.SliceStable(found, func(i, j int) bool { return found[i].Line < found[j].Line })
			scan.Comments = append(scan.Comments, joinLineComments(found, sources[file])...)
		}
	}
	sort.SliceStable(scan.Comments, func(i, j int) bool {
		a, b := scan.Comments[i], scan.Comments[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return scan, nil
}

func goComments(file string, source []byte) []Comment {
	fset := token.NewFileSet()
	handle := fset.AddFile(file, fset.Base(), len(source))
	var lexer goscanner.Scanner
	lexer.Init(handle, source, nil, goscanner.ScanComments)
	var found []Comment
	for {
		pos, tok, text := lexer.Scan()
		if tok == token.EOF {
			return joinLineComments(found, source)
		}
		if tok == token.COMMENT && !goDirective.MatchString(text) {
			found = append(found, Comment{File: file, Line: handle.PositionFor(pos, false).Line, Lines: strings.Split(text, "\n")})
		}
	}
}

// joinLineComments marks trailing comments and merges // comments that stand
// alone on consecutive lines.
func joinLineComments(found []Comment, source []byte) []Comment {
	lines := bytes.Split(source, []byte("\n"))
	for i := range found {
		c := &found[i]
		if c.Line <= len(lines) {
			before, _, _ := bytes.Cut(lines[c.Line-1], []byte(strings.TrimRight(c.Lines[0], "\r")))
			before = bytes.TrimSpace(before)
			c.Trailing = len(before) > 0 && string(before) != "{" // {/* JSX */}
		}
	}
	alone := func(c Comment) bool { return !c.Trailing && strings.HasPrefix(c.Lines[0], "//") }
	var joined []Comment
	for _, comment := range found {
		if last := len(joined) - 1; last >= 0 && joined[last].End()+1 == comment.Line && alone(joined[last]) && alone(comment) {
			joined[last].Lines = append(joined[last].Lines, comment.Lines...)
			continue
		}
		joined = append(joined, comment)
	}
	return joined
}
