package boundaries

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"codemap/scanner"
)

// SymbolRule bans a function, component or other name in some files.
type SymbolRule struct {
	ID     string   `json:"id"`
	Symbol Symbols  `json:"symbol"`
	In     []string `json:"in"`
	Except []string `json:"except,omitempty"`
	Reason string   `json:"reason,omitempty"`
	Fix    string   `json:"fix,omitempty"`

	in, except []*regexp.Regexp
}

// Symbols is written as one string or a list.
type Symbols []string

func (s *Symbols) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*s = Symbols{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return errors.New(`"symbol" must be a string or a list of strings`)
	}
	*s = many
	return nil
}

// symbolName is a name, a dotted name, or a Go import path and a name.
var symbolName = regexp.MustCompile(`^(?:[\w.~-]+/)*(?:[\w$-]+\.)*[A-Za-z_$][\w$]*$`)

func (r *SymbolRule) compile() error {
	switch {
	case strings.TrimSpace(r.ID) == "":
		return errors.New("has no id")
	case len(r.Symbol) == 0:
		return fmt.Errorf("%q names no symbol", r.ID)
	case len(r.In) == 0:
		return fmt.Errorf(`%q has no "in" paths`, r.ID)
	}
	for _, symbol := range r.Symbol {
		if !symbolName.MatchString(symbol) {
			return fmt.Errorf("%q: %q is not a symbol; write a name (useEffect), a member (Date.now) or a Go package member (time.Sleep, math/rand.Intn)", r.ID, symbol)
		}
	}
	for _, list := range []struct {
		patterns []string
		into     *[]*regexp.Regexp
	}{{r.In, &r.in}, {r.Except, &r.except}} {
		for _, pattern := range list.patterns {
			re, err := compilePattern(pattern)
			if err != nil {
				return fmt.Errorf("%q: %w", r.ID, err)
			}
			*list.into = append(*list.into, re)
		}
	}
	return nil
}

// Covers reports whether the rule applies to file.
func (r *SymbolRule) Covers(file string) bool {
	return matchesAny(r.in, file) && !matchesAny(r.except, file)
}

func matchesAny(patterns []*regexp.Regexp, file string) bool {
	for _, re := range patterns {
		if re.MatchString(file) {
			return true
		}
	}
	return false
}

// FindFunc is scanner.FindSymbols over one tree.
type FindFunc func(files, symbols []string) (scanner.SymbolScan, error)

// symbols evaluates the forbid_symbols rules and adds what it learned to
// result. files is every scanned file, sorted.
func (c *checker) symbols(files []string, find FindFunc, checked map[string]bool, result *Result) {
	covered := make([]map[string]bool, len(c.cfg.ForbidSymbols))
	wanted, unread := map[string]bool{}, map[string]map[string]bool{}
	var symbols []string
	for i := range c.cfg.ForbidSymbols {
		rule := &c.cfg.ForbidSymbols[i]
		covered[i] = map[string]bool{}
		other := 0
		for _, file := range files {
			if !rule.Covers(file) || !c.source(file) && !c.unreadScript(file) {
				continue
			}
			if scanner.SymbolLanguage(file) {
				covered[i][file], wanted[file] = true, true
				continue
			}
			other++
			ext := path.Ext(file)
			if unread[ext] == nil {
				unread[ext] = map[string]bool{}
			}
			unread[ext][file] = true
		}
		if len(covered[i]) == 0 {
			why := "its paths match no scanned source file"
			if other > 0 {
				why = "its paths match only languages without symbol rules"
			}
			result.Unevaluated = append(result.Unevaluated, rule.ID+": "+why)
			continue
		}
		symbols = append(symbols, rule.Symbol...)
	}
	extensions := make([]string, 0, len(unread))
	for ext := range unread {
		extensions = append(extensions, ext)
	}
	sort.Strings(extensions)
	for _, ext := range extensions {
		result.NotChecked = append(result.NotChecked, fmt.Sprintf("symbol rules in %d %s file(s)", len(unread[ext]), ext))
	}
	if len(symbols) == 0 {
		return
	}
	list := make([]string, 0, len(wanted))
	for file := range wanted {
		list = append(list, file)
	}
	sort.Strings(list)
	scan, err := find(list, symbols)
	if err != nil {
		result.SymbolError = err
		result.Unevaluated = append(result.Unevaluated, fmt.Sprintf("symbol rules in %d file(s): %v", len(list), err))
		return
	}
	for _, file := range list {
		checked[file] = true
	}
	result.SymbolGaps = map[string]bool{}
	for _, gap := range []struct {
		files []string
		why   string
	}{{scan.Unparsed, "a syntax error"}, {scan.LongLines, "a line over 16 KiB"}, {scan.UnnamedImports, "an import whose package name the path does not show; give it an alias"}} {
		for _, file := range gap.files {
			result.SymbolGaps[file] = true
		}
		if len(gap.files) > 0 {
			result.NotChecked = append(result.NotChecked, fmt.Sprintf("symbol rules in %d file(s) with %s (first: %s)", len(gap.files), gap.why, gap.files[0]))
		}
	}
	for i := range c.cfg.ForbidSymbols {
		rule := &c.cfg.ForbidSymbols[i]
		// setTimeout and window.setTimeout in one rule are one violation.
		type place struct {
			file         string
			line, column int
		}
		seen := map[place]bool{}
		for _, use := range scan.Uses {
			at := place{use.File, use.Line, use.Column}
			for _, symbol := range rule.Symbol {
				if covered[i][use.File] && use.Symbol == symbol && !seen[at] {
					seen[at] = true
					result.Violations = append(result.Violations, Violation{
						Kind: KindSymbol, Rule: RuleRef{ID: rule.ID, Reason: rule.Reason, Fix: rule.Fix},
						From: use.File, Line: use.Line, Symbol: use.Symbol, Call: use.Call, Source: use.Source,
					})
					break
				}
			}
		}
	}
}
