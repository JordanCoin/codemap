package scanner

import (
	"slices"
	"strings"

	ignore "github.com/sabhiram/go-gitignore"
)

// ignoreMatcher gives go-gitignore's answers without running every pattern's
// regular expression on every path. Large .gitignore files hold hundreds of
// patterns that fit almost no path, and a path that lacks a pattern's literal
// text cannot match it.
type ignoreMatcher struct{ rules []ignoreRule }

type ignoreRule struct {
	pattern  *ignore.GitIgnore
	literals []string // text every matching path contains, longest first
	negate   bool
}

// mayMatch reports whether path holds all of the rule's plain text.
func (r *ignoreRule) mayMatch(path string) bool {
	for _, literal := range r.literals {
		if !strings.Contains(path, literal) {
			return false
		}
	}
	return true
}

// compileIgnoreLines compiles gitignore patterns after escaping the regular
// expression characters that git reads literally. go-gitignore pastes them
// into its expression as they are, so "*+" and "*$", which hide editor and
// Jython leftovers, matched every path in the repo.
func compileIgnoreLines(lines ...string) *ignoreMatcher {
	m := &ignoreMatcher{}
	for _, line := range lines {
		line = strings.Trim(strings.TrimRight(escapeIgnoreLine(line), "\r"), " ")
		if line == "" || line[0] == '#' {
			continue
		}
		rule := ignoreRule{}
		if line[0] == '!' {
			// go-gitignore reports a negated pattern only as the lack of a
			// match, so the sign is kept here. It reads "!#x" as "!x".
			rule.negate = true
			if line = line[1:]; line != "" && (line[0] == '#' || line[0] == '!') {
				line = line[1:]
			}
			if line == "" {
				continue
			}
		}
		rule.pattern, rule.literals = ignore.CompileIgnoreLines(line), ignoreLiterals(line)
		m.rules = append(m.rules, rule)
	}
	return m
}

// MatchesPath reports whether the last rule that fits the slash-separated path
// ignores it.
func (m *ignoreMatcher) MatchesPath(path string) bool {
	for i := len(m.rules) - 1; i >= 0; i-- {
		rule := &m.rules[i]
		if rule.mayMatch(path) && rule.pattern.MatchesPath(path) {
			return !rule.negate
		}
	}
	return false
}

// ignoreLiterals returns the runs of plain characters in an escaped pattern:
// whatever the wildcards stand for, a matching path contains every one.
func ignoreLiterals(line string) []string {
	var runs []string
	start := 0
	keep := func(end int) {
		if end > start {
			runs = append(runs, line[start:end])
		}
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '_' || c == '-' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' {
			continue
		}
		keep(i)
		switch c {
		case '\\': // the next character may be a class, such as \d
			i++
		case '[':
			end := strings.IndexByte(line[i:], ']')
			if end < 0 {
				return nil // not a pattern this can read
			}
			i += end
		}
		start = i + 1
	}
	if start < len(line) {
		keep(len(line))
	}
	slices.SortStableFunc(runs, func(a, b string) int { return len(b) - len(a) })
	return runs
}
