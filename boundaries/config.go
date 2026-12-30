package boundaries

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// FileName is the rules file under .codemap/.
const FileName = "boundaries.json"

// Config is .codemap/boundaries.json.
type Config struct {
	Layers []Layer `json:"layers"`
	Forbid []Rule  `json:"forbid"`
	Allow  []Allow `json:"allow,omitempty"`
	// IgnoreTests leaves imports written in test files unchecked.
	IgnoreTests bool `json:"ignore_tests,omitempty"`
}

// Layer is a named set of files. A file can be in more than one layer.
type Layer struct {
	Name  string   `json:"name"`
	Paths []string `json:"paths"`

	match []*regexp.Regexp
}

// Rule forbids files of layer From from importing files of layer To. A rule is
// about direct imports unless Transitive is set: "ui must not import db" is
// usually written in a repo where ui reaches db through a service on purpose.
type Rule struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason,omitempty"`
	// Transitive also forbids reaching To through files in neither layer.
	Transitive bool `json:"transitive,omitempty"`
	// IgnoreTypeImports skips TypeScript type-only imports, which are erased.
	IgnoreTypeImports bool `json:"ignore_type_imports,omitempty"`
}

// Allow exempts imports whose importing file matches From and whose imported
// file matches To. Both are path patterns, not layer names.
type Allow struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`

	from, to *regexp.Regexp
}

// Parse reads and validates a config. It rejects unknown fields: a misspelled
// key would otherwise turn a rule off in silence.
func Parse(data []byte) (*Config, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var cfg Config
	if err := decoder.Decode(&cfg); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected content after the JSON object")
	}
	if len(cfg.Forbid) == 0 {
		return nil, errors.New(`"forbid" is empty, so there is nothing to check`)
	}
	names := map[string]bool{}
	for i := range cfg.Layers {
		layer := &cfg.Layers[i]
		switch {
		case strings.TrimSpace(layer.Name) == "":
			return nil, fmt.Errorf("layers[%d] has no name", i)
		case names[layer.Name]:
			return nil, fmt.Errorf("layer %q is declared twice", layer.Name)
		case len(layer.Paths) == 0:
			return nil, fmt.Errorf("layer %q has no paths", layer.Name)
		}
		names[layer.Name] = true
		for _, pattern := range layer.Paths {
			re, err := compilePattern(pattern)
			if err != nil {
				return nil, fmt.Errorf("layer %q: %w", layer.Name, err)
			}
			layer.match = append(layer.match, re)
		}
	}
	for i, rule := range cfg.Forbid {
		for _, name := range []string{rule.From, rule.To} {
			if !names[name] {
				return nil, fmt.Errorf("forbid[%d] names layer %q, which is not in layers", i, name)
			}
		}
		if rule.From == rule.To {
			return nil, fmt.Errorf("forbid[%d] forbids %q from importing itself", i, rule.From)
		}
	}
	for i := range cfg.Allow {
		allow := &cfg.Allow[i]
		if strings.TrimSpace(allow.Reason) == "" {
			return nil, fmt.Errorf("allow[%d] has no reason", i)
		}
		var err error
		if allow.from, err = compilePattern(allow.From); err != nil {
			return nil, fmt.Errorf("allow[%d].from: %w", i, err)
		}
		if allow.to, err = compilePattern(allow.To); err != nil {
			return nil, fmt.Errorf("allow[%d].to: %w", i, err)
		}
	}
	return &cfg, nil
}

func (l *Layer) contains(path string) bool {
	for _, re := range l.match {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// compilePattern turns a root-relative path pattern into a regexp. "*" and "?"
// stay inside one path segment, "**" crosses segments, "{a,b}" is either, and
// a pattern with none of them names a file or a whole directory. Brackets are
// literal: app/[id]/page.tsx is a real path in a Next.js repository.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	switch {
	case trimmed == "" || trimmed == "/":
		return nil, errors.New("empty path pattern")
	case strings.Contains(trimmed, `\`):
		return nil, fmt.Errorf("pattern %q: use / between directories", pattern)
	case strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "../"):
		return nil, fmt.Errorf("pattern %q: paths are relative to the repository root", pattern)
	case strings.HasPrefix(trimmed, "!"):
		return nil, fmt.Errorf("pattern %q: negation is not supported; use an allow entry", pattern)
	}
	if !strings.ContainsAny(trimmed, "*?{}") {
		return regexp.Compile("^" + regexp.QuoteMeta(strings.TrimSuffix(trimmed, "/")) + "(?:/.*)?$")
	}
	if strings.HasSuffix(trimmed, "/") {
		trimmed += "**"
	}
	var b strings.Builder
	b.WriteString("^")
	inBraces := false
	// skip steps over the rest of a "**", so that a multi-byte character is
	// still read whole.
	skip := 0
	for i, c := range trimmed {
		if skip > 0 {
			skip--
			continue
		}
		switch {
		case strings.HasPrefix(trimmed[i:], "**/") && (i == 0 || trimmed[i-1] == '/'):
			b.WriteString("(?:.*/)?")
			skip = 2
		case strings.HasPrefix(trimmed[i:], "**"):
			b.WriteString(".*")
			skip = 1
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{' && !inBraces:
			b.WriteString("(?:")
			inBraces = true
		case c == '}' && inBraces:
			b.WriteString(")")
			inBraces = false
		case c == '{' || c == '}':
			return nil, fmt.Errorf("pattern %q: unbalanced or nested braces", pattern)
		case c == ',' && inBraces:
			b.WriteString("|")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if inBraces {
		return nil, fmt.Errorf("pattern %q: unbalanced or nested braces", pattern)
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
