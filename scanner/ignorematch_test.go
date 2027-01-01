package scanner

import (
	"testing"

	ignore "github.com/sabhiram/go-gitignore"
)

// The matcher skips expressions that cannot match. It must still answer as
// go-gitignore does when that runs every one of them.
func TestIgnoreMatcherAgreesWithGoGitignore(t *testing.T) {
	lines := []string{
		"*.log", "/build", "node_modules/", "[Dd]ebug/", "**/gen/**", "docs/**/*.tmp", "!keep.log", "*+", "*$py.class",
		`\#literal`, `\!bang`, "!#odd", "a?c", "foo/*.blah", "x{1,2}", "(p)", `esc\d`, "[", "*", "!*.go", "!*/", "", "#c", "  lib  ", "crlf\r", ".env.*",
	}
	paths := []string{
		"a.log", "keep.log", "x/keep.log", "build", "build/x", "src/build", "node_modules/a/b.js", "Debug/x", "debug/y.cs", "a/gen/b", "gen/b",
		"docs/a/b/c.tmp", "docs/c.tmp", "f+", "f$py.class", "#literal", "!bang", "#odd", "odd", "a?c", "abc", "foo/x.blah", "foo/y/x.blah", "x{1,2}", "xx",
		"(p)", "p", "esc5", "escd", "[", "main.go", "pkg/main.go", "lib", "lib/a", "crlf", ".env.local", "é.log",
	}
	for i := range lines {
		for _, set := range [][]string{{lines[i]}, lines[i:], append([]string{"*.log", "*"}, lines[i])} {
			escaped := make([]string, len(set))
			for j, line := range set {
				escaped[j] = escapeIgnoreLine(line)
			}
			want, got := ignore.CompileIgnoreLines(escaped...), compileIgnoreLines(set...)
			for _, p := range paths {
				if g, w := got.MatchesPath(p), want.MatchesPath(p); g != w {
					t.Errorf("patterns %q, path %q: ignored = %v, want %v", set, p, g, w)
				}
			}
		}
	}
}
