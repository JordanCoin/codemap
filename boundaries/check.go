package boundaries

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"codemap/analysis"
	"codemap/scanner"
)

// Status is the verdict of a check.
type Status string

const (
	StatusPass Status = "pass"
	StatusFail Status = "fail"
	// StatusUnknown means no violation was found and part of the question went
	// unanswered: a missing edge or an empty layer could hide one.
	StatusUnknown Status = "unknown"
)

// Kinds of violation.
const (
	KindImport = "import"
	KindSymbol = "symbol"
)

// RuleRef is the part of a rule a violation repeats.
type RuleRef struct {
	ID         string `json:"id"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Transitive bool   `json:"transitive,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Fix        string `json:"fix,omitempty"`
}

// Violation is one import, or one use of a symbol, that breaks one rule.
type Violation struct {
	Kind string  `json:"kind"`
	Rule RuleRef `json:"rule"`
	From string  `json:"from_file"`
	Line int     `json:"line,omitempty"`

	// Direct is true when From itself imports To.
	Direct bool `json:"direct,omitempty"`
	// To is the imported file, or the directory of a multi-file Go package.
	To        string `json:"to,omitempty"`
	Package   string `json:"package,omitempty"`
	Specifier string `json:"specifier,omitempty"`
	TypeOnly  bool   `json:"type_only,omitempty"`
	Chain     []Step `json:"chain,omitempty"`

	Symbol string `json:"symbol,omitempty"`
	// Call is false when the symbol is passed or re-exported, not called.
	Call   bool   `json:"call,omitempty"`
	Source string `json:"source,omitempty"`
}

// Result is the answer over one graph.
type Result struct {
	Status     Status
	Violations []Violation
	// Unevaluated lists rules that could not be asked at all.
	Unevaluated []string
	Coverage    analysis.CoverageStatus
	// Gaps says which edges the rules needed and the graph does not have.
	Gaps []string
	// NotChecked lists files the rules cover and codemap did not read.
	NotChecked []string
	// SymbolError is set when no symbol rule could be evaluated.
	SymbolError error
	// ImportGaps are the languages whose imports could not be read, SymbolGaps
	// the files a symbol use can be missing from.
	ImportGaps, SymbolGaps map[string]bool
	FilesChecked           int
	EdgesChecked           int
	// OutsideRules counts source files no rule covers.
	OutsideRules int
	// UnusedAllow lists allow entries that exempted nothing.
	UnusedAllow []string
}

// Check evaluates every rule. isTest decides what ignore_tests leaves out. find
// is only called for symbol rules.
func Check(cfg *Config, fg *scanner.FileGraph, isTest func(string) bool, find FindFunc) Result {
	c := checker{cfg: cfg, fg: fg, isTest: isTest, allowUsed: make([]bool, len(cfg.Allow))}
	files := make([]string, 0, len(fg.KnownFiles))
	for file := range fg.KnownFiles {
		files = append(files, file)
	}
	sort.Strings(files)
	members := map[string]map[string]bool{}
	for i := range cfg.Layers {
		layer := &cfg.Layers[i]
		set := map[string]bool{}
		for _, file := range files {
			if layer.contains(file) {
				set[file] = true
			}
		}
		members[layer.Name] = set
	}

	var result Result
	checked, edges, needed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	unread := map[string]bool{}
	for _, rule := range cfg.Forbid {
		var from []string
		for _, file := range files {
			switch {
			case !members[rule.From][file]:
			case c.source(file):
				from = append(from, file)
			case c.unreadScript(file):
				unread[file] = true
			}
		}
		if len(from) == 0 {
			result.Unevaluated = append(result.Unevaluated, fmt.Sprintf("%s: layer %s matches no scanned source file", rule.ID, rule.From))
			continue
		}
		if len(members[rule.To]) == 0 {
			result.Unevaluated = append(result.Unevaluated, fmt.Sprintf("%s: layer %s matches no scanned file", rule.ID, rule.To))
			continue
		}
		result.Violations = append(result.Violations, c.rule(rule, from, members[rule.From], members[rule.To], edges, needed)...)
		for _, file := range from {
			checked[file], needed[file] = true, true
		}
	}
	for _, ext := range []string{".astro", ".svelte", ".vue"} {
		count := 0
		for file := range unread {
			if strings.EqualFold(path.Ext(file), ext) {
				count++
			}
		}
		if count > 0 {
			result.NotChecked = append(result.NotChecked, fmt.Sprintf("import rules in %d %s file(s)", count, ext))
		}
	}
	if len(cfg.ForbidSymbols) > 0 {
		c.symbols(files, find, checked, &result)
	}
	result.FilesChecked = len(checked)
	for _, file := range files {
		if c.source(file) && !checked[file] {
			result.OutsideRules++
		}
	}
	result.EdgesChecked, result.Coverage = len(edges), analysis.CoverageComplete
	if len(cfg.Forbid) > 0 {
		result.Coverage, result.Gaps, result.ImportGaps = c.coverage(needed)
	}
	for i, used := range c.allowUsed {
		if !used {
			result.UnusedAllow = append(result.UnusedAllow, fmt.Sprintf("allow[%d] %s -> %s", i, cfg.Allow[i].From, cfg.Allow[i].To))
		}
	}
	result.Status = result.WithoutViolations()
	if len(result.Violations) > 0 {
		result.Status = StatusFail
	}
	return result
}

// WithoutViolations is the status when every violation is accounted for.
func (r Result) WithoutViolations() Status {
	if len(r.Unevaluated) > 0 || len(r.NotChecked) > 0 || r.Coverage != analysis.CoverageComplete {
		return StatusUnknown
	}
	return StatusPass
}

type checker struct {
	cfg       *Config
	fg        *scanner.FileGraph
	isTest    func(string) bool
	allowUsed []bool
}

// source reports whether file's own imports are subject to the rules.
func (c *checker) source(file string) bool {
	return scanner.IsSourceExt(path.Ext(file)) && !(c.cfg.IgnoreTests && c.isTest(file))
}

// unreadScript reports a file whose script the rules cover and nothing reads.
func (c *checker) unreadScript(file string) bool {
	return scanner.EmbedsScript(file) && !(c.cfg.IgnoreTests && c.isTest(file))
}

type edge struct {
	to   string
	site scanner.ImportSite
}

// edgesOf returns the imports of file that rule looks at. An allow entry is
// used only when it lifts an import that would otherwise break the rule, or
// one a transitive rule would have followed.
func (c *checker) edgesOf(file string, rule Rule, to map[string]bool) []edge {
	sites := c.fg.EdgeSites(file)
	var out []edge
	for _, target := range c.fg.Imports[file] {
		site := sites[target]
		if rule.IgnoreTypeImports && site.TypeOnly {
			continue
		}
		if rule.Transitive || to[target] {
			if c.allowed(file, target) {
				continue
			}
		}
		out = append(out, edge{target, site})
	}
	return out
}

func (c *checker) allowed(from, to string) bool {
	allowed := false
	for i, allow := range c.cfg.Allow {
		if allow.from.MatchString(from) && allow.to.MatchString(to) {
			c.allowUsed[i], allowed = true, true
		}
	}
	return allowed
}

// hop is the shortest way from a file in neither layer into the "to" layer.
type hop struct {
	next edge
	dist int
}

func (c *checker) rule(rule Rule, from []string, inFrom, inTo map[string]bool, edges, needed map[string]bool) []Violation {
	var hops map[string]hop
	if rule.Transitive {
		hops = c.hops(rule, from, inFrom, inTo, needed)
	}
	var found []Violation
	for _, file := range from {
		best := map[string]Violation{}
		for _, e := range c.edgesOf(file, rule, inTo) {
			edges[file+"\x00"+c.unit(e.to)] = true
			// A file in both layers may import its own layer.
			if inFrom[e.to] {
				continue
			}
			v := Violation{Kind: KindImport, Rule: RuleRef{ID: rule.ID, From: rule.From, To: rule.To, Transitive: rule.Transitive, Reason: rule.Reason, Fix: rule.Fix}, From: file, Line: e.site.Line, Specifier: e.site.Specifier, TypeOnly: e.site.TypeOnly}
			end := e.to
			if inTo[e.to] {
				v.Direct = true
				v.Chain = []Step{{file, e.site.Line}, {File: e.to}}
			} else if _, ok := hops[e.to]; ok {
				v.Chain = []Step{{file, e.site.Line}}
				at := e.to
				for !inTo[at] {
					next := hops[at].next
					v.Chain = append(v.Chain, Step{at, next.site.Line})
					at = next.to
				}
				v.Chain = append(v.Chain, Step{File: at})
				end = at
			} else {
				continue
			}
			v.To = c.unit(end)
			if v.To != end {
				v.Package, _, _ = c.fg.GoPackage(end)
				v.Chain[len(v.Chain)-1].File = v.To
			}
			// One file of a Go package stands for all of them, and one chain
			// for every route to the same place: the shortest, then the first.
			if old, ok := best[v.To]; !ok || len(v.Chain) < len(old.Chain) {
				best[v.To] = v
			}
		}
		targets := make([]string, 0, len(best))
		for target := range best {
			targets = append(targets, target)
		}
		sort.Strings(targets)
		for _, target := range targets {
			found = append(found, best[target])
		}
	}
	return found
}

// hops walks the imports back from the "to" layer, through files in neither
// layer, so each file's shortest way in is found once for the whole rule. It
// adds the files the "from" layer reaches to needed: a missing edge in any of
// them could hide a chain.
func (c *checker) hops(rule Rule, from []string, inFrom, inTo map[string]bool, needed map[string]bool) map[string]hop {
	between := map[string][]edge{}
	queue := slices.Clone(from)
	for seen := map[string]bool{}; len(queue) > 0; queue = queue[1:] {
		file := queue[0]
		if seen[file] {
			continue
		}
		seen[file] = true
		edges := c.edgesOf(file, rule, inTo)
		if !inFrom[file] {
			between[file] = edges
			needed[file] = true
		}
		for _, e := range edges {
			if !inFrom[e.to] && !inTo[e.to] && !seen[e.to] {
				queue = append(queue, e.to)
			}
		}
	}
	files := make([]string, 0, len(between))
	for file := range between {
		files = append(files, file)
	}
	sort.Strings(files)

	hops := map[string]hop{}
	importers := map[string][]string{}
	var frontier []string
	for _, file := range files {
		for _, e := range between[file] {
			if inTo[e.to] {
				if _, ok := hops[file]; !ok {
					hops[file] = hop{e, 1}
					frontier = append(frontier, file)
				}
			} else if _, ok := between[e.to]; ok {
				importers[e.to] = append(importers[e.to], file)
			}
		}
	}
	for ; len(frontier) > 0; frontier = frontier[1:] {
		at := frontier[0]
		for _, file := range importers[at] {
			if _, ok := hops[file]; ok {
				continue
			}
			for _, e := range between[file] {
				if e.to == at {
					hops[file] = hop{e, hops[at].dist + 1}
					break
				}
			}
			frontier = append(frontier, file)
		}
	}
	return hops
}

// unit is what an import names: a file, or for Go a package, whose files the
// graph lists one edge each.
func (c *checker) unit(file string) string { return Unit(c.fg, file) }

// coverage reports whether the graph has every edge the rules needed. It is
// narrower than the scan's own status: an unresolved import in a file no rule
// looks at cannot hide a violation.
func (c *checker) coverage(needed map[string]bool) (analysis.CoverageStatus, []string, map[string]bool) {
	byLanguage := map[string]string{}
	for file := range needed {
		if language := scanner.DetectLanguage(file); language != "" {
			if first, ok := byLanguage[language]; !ok || file < first {
				byLanguage[language] = file
			}
		}
	}
	languages := make([]string, 0, len(byLanguage))
	for language := range byLanguage {
		languages = append(languages, language)
	}
	sort.Strings(languages)

	status := analysis.CoverageComplete
	var gaps []string
	add := func(gap string) {
		if gap != "" && !slices.Contains(gaps, gap) {
			gaps = append(gaps, gap)
		}
	}
	explained := map[string]bool{}
	for _, source := range c.fg.Coverage.Sources {
		explained[source.Detail] = true
	}
	unavailable := map[string]bool{}
	for _, language := range languages {
		scoped := c.fg.Coverage.ForFile(byLanguage[language])
		if scoped.EffectiveStatus() == analysis.CoverageUnavailable {
			unavailable[language] = true
		}
		for _, source := range scoped.Sources {
			switch {
			case source.Status == analysis.SourceAuthoritative:
			case strings.HasSuffix(source.Name, "-unresolved-imports") || strings.HasSuffix(source.Name, "-imports-above-root"):
				// Counted per file below.
			case source.Detail == "":
				add(fmt.Sprintf("%s: %s", source.Name, source.Status))
			default:
				add(source.Detail)
			}
		}
	}
	// Resolver notes carry no source and no language.
	for _, note := range c.fg.Coverage.Notes {
		if !explained[note] {
			add(note)
		}
	}
	if _, ok := byLanguage["go"]; ok {
		for _, gap := range goModuleGaps(c.fg, needed) {
			add(gap)
		}
	}
	missing, first := 0, ""
	for _, issue := range c.fg.Coverage.Issues {
		if issue.Code == "unresolved-import" && needed[issue.Path] {
			missing++
			if line := issue.Path + ": " + issue.Message; first == "" || line < first {
				first = line
			}
		}
	}
	if missing > 0 {
		add(fmt.Sprintf("unresolved imports in checked files: %d (first: %s)", missing, first))
	}
	if len(gaps) > 0 {
		status = analysis.CoveragePartial
	}
	if len(unavailable) == len(languages) {
		status = analysis.CoverageUnavailable
	}
	return status, gaps, unavailable
}

var goModuleLine = regexp.MustCompile(`(?m)^\s*module\s+"?([^\s"]+)`)

// goModuleGaps reports Go imports of a module in this repository that have no
// edge. The graph resolves an import only under the root go.mod's module path,
// so without a root module, or with a nested one named anything else, edges are
// missing and the scan still reads complete.
func goModuleGaps(fg *scanner.FileGraph, needed map[string]bool) []string {
	modules := map[string]bool{}
	if fg.Module != "" {
		modules[fg.Module] = true
	}
	for file := range fg.KnownFiles {
		if path.Base(file) != "go.mod" || strings.Contains("/"+file, "/testdata/") || strings.Contains("/"+file, "/vendor/") {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(fg.Root, filepath.FromSlash(file))); err == nil {
			if match := goModuleLine.FindSubmatch(data); match != nil {
				modules[string(match[1])] = true
			}
		}
	}
	if len(modules) == 0 {
		return []string{"Go: no go.mod found, so no Go import resolves to a file"}
	}
	missing, first := 0, ""
	for file := range needed {
		if path.Ext(file) != ".go" {
			continue
		}
		for _, site := range fg.Sites[file] {
			if len(site.Targets) > 0 || !inModules(site.Specifier, modules) {
				continue
			}
			missing++
			if at := fmt.Sprintf("%s:%d -> %s", file, site.Line, site.Specifier); first == "" || at < first {
				first = at
			}
		}
	}
	if missing == 0 {
		return nil
	}
	return []string{fmt.Sprintf("Go: imports of this repository's modules with no edge: %d (first: %s); only packages under the root go.mod's module path resolve", missing, first)}
}

func inModules(specifier string, modules map[string]bool) bool {
	for at := specifier; at != "." && at != "/"; at = path.Dir(at) {
		if modules[at] {
			return true
		}
	}
	return false
}
