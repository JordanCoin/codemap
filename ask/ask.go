// Package ask is an EXPERIMENTAL bartender-inspired retrieval surface.
//
// It builds compact, deduplicated summary cards from codemap's existing
// dependency map and returns the smallest sufficient answer for a question,
// or an explicit NO_MATCH when nothing is reliable enough.
//
// Design credit: [bartender](https://github.com/everoo/bartender) by everoo
// (Alexandria cards, Adaptive Fuzzy Retrieval, smallest-sufficient / NO_MATCH).
// See docs/design/BARTENDER-ASK.md for the concept map and open questions.
package ask

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"codemap/analysis"
	"codemap/find"
	"codemap/scanner"
)

const (
	Schema        = "codemap.ask/v1-experimental"
	StatusMatch   = "MATCH"
	StatusNoMatch = "NO_MATCH"

	// DefaultLimit is how many find hits to consider before adaptive cut.
	DefaultLimit = 8
	// DefaultBudgetBytes caps the whole rendered answer (cards + framing).
	DefaultBudgetBytes = 1200
	// minScoreFloor rejects weak lexical matches as unreliable for a MATCH.
	minScoreFloor = 1.5
	// relativeKeep keeps a trailing hit only when it is within this fraction
	// of the best score (adaptive shortlist, not a fixed top-K dump).
	relativeKeep = 0.45
	maxSymbols   = 5
	maxLinks     = 3
	maxCards     = 5
	// maxQueryBytes is how much of a question is searched, maxEchoBytes how
	// much of it the answer repeats, counted as escaped JSON. An answer over
	// budget repeats only minEchoBytes.
	maxQueryBytes = 4096
	maxEchoBytes  = 200
	minEchoBytes  = 40

	// noMatchMessage says what was compared and where to look next. It does
	// not say the project has no answer: names are all ask judges by.
	noMatchMessage = StatusNoMatch + " — no file's path and names carry most of these words; codemap find also searches file contents"
)

// stopwords are question words that say nothing about code. They are dropped
// before ranking so shared grammar cannot make an off-topic question MATCH.
var stopwords = func() map[string]bool {
	words := make(map[string]bool)
	for _, w := range strings.Fields(`a about all am an and any are as at be been best but by can could
		declared defined definition did didn do does doesn doing don each every explain for from get had has have how if implemented in
		into is isn it its ll located many me more most much my new no not of off on or our out over please re set should so some
		tell than that the their them then there these they this those through to too up us ve very was
		we were what when where which while who whom whose why will with won work works would you your`) {
		words[w] = true
	}
	return words
}()

// Card is a compact routing card derived from the codemap map (Alexandria-inspired).
type Card struct {
	ID       string   `json:"id"`
	Revision string   `json:"revision"`
	Type     string   `json:"type"`
	Label    string   `json:"label"`
	Capsule  string   `json:"capsule"`
	Paths    []string `json:"paths"`
	Links    []string `json:"links,omitempty"`
	Score    float64  `json:"score,omitempty"`
}

// Answer is the smallest sufficient retrieval outcome for one question.
type Answer struct {
	Schema       string            `json:"schema"`
	Experimental bool              `json:"experimental"`
	Status       string            `json:"status"`
	Query        string            `json:"query"`
	Message      string            `json:"message"`
	Cards        []Card            `json:"cards,omitempty"`
	Coverage     analysis.Coverage `json:"coverage"`
	BudgetBytes  int               `json:"budget_bytes"`
	UsedBytes    int               `json:"used_bytes"`
}

// Options controls retrieval budgets for one ask call.
type Options struct {
	Limit       int
	BudgetBytes int
	// JSON holds RenderJSON to the budget too, not only RenderText.
	JSON bool
}

// Run answers query from root's existing codemap scan: find ranks candidates,
// cards summarize them, and adaptive early-stop keeps only what fits the budget.
func Run(ctx context.Context, root string, filters scanner.Filters, query string, opts Options) (Answer, error) {
	query = strings.TrimSpace(clip(query, maxQueryBytes))
	answer := Answer{
		Schema:       Schema,
		Experimental: true,
		Query:        clipEscaped(query, maxEchoBytes),
		BudgetBytes:  opts.BudgetBytes,
	}
	if answer.BudgetBytes <= 0 {
		answer.BudgetBytes = DefaultBudgetBytes
	}
	if query == "" {
		return noMatch(answer, StatusNoMatch+" — empty query", opts.JSON)
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}

	outcome, err := scanner.ScanForDeps(ctx, root, filters)
	if err != nil {
		return Answer{}, err
	}
	answer.Coverage = coverage(outcome.Sources)

	byPath := make(map[string]scanner.FileAnalysis, len(outcome.Analyses))
	for _, a := range outcome.Analyses {
		byPath[a.Path] = a
	}
	terms := contentTerms(query)
	names := lookups(terms)
	declared, revision, err := readSources(ctx, root, filters, names)
	if err != nil {
		return Answer{}, err
	}
	defs := mergeDefinitions(append(indexedDefinitions(outcome.Analyses, names), declared...))
	ranked, err := find.RankWithBody(ctx, root, outcome.Analyses, strings.Join(terms.terms, " "), stem)
	if err != nil {
		return Answer{}, err
	}
	hits, exact := selectHits(ranked, byPath, defs, terms, limit)

	var graph *scanner.FileGraph
	if fg, graphErr := scanner.BuildFileGraphFromOutcome(ctx, root, outcome, filters); graphErr == nil {
		graph = fg
		answer.Coverage = coverage(fg.Coverage.Sources)
		for i := range hits {
			importers := fg.Importers[hits[i].Path]
			hits[i].Importers = len(importers)
			hits[i].Hub = fg.IsFileHub(hits[i].Path)
			// A definition lives in one file, so its card must not collapse
			// into the package's.
			if pkg, shared := fg.SharedGoPackage(hits[i].Path); shared && !exact {
				hits[i].Package = pkg
			}
		}
	}
	if len(hits) == 0 {
		return noMatch(answer, noMatchMessage, opts.JSON)
	}

	cards := make([]Card, 0, len(hits))
	seen := make(map[string]struct{})
	for _, hit := range hits {
		card := buildCard(hit, byPath[hit.Path], graph, revision)
		if _, dup := seen[card.ID]; dup {
			continue
		}
		seen[card.ID] = struct{}{}
		cards = append(cards, card)
	}
	return fitBudget(answer, cards, opts.JSON)
}

// question is a query without its stopwords.
type question struct {
	terms []string
	// sentence is false when the query was a single word, a name to look up.
	sentence bool
	// first is the opening word of a sentence, capitalised whatever it means.
	first string
}

// selectHits returns the files defining the symbols q names (exact), else the
// reliable shortlist of ranked files. Source files come ahead of tests.
func selectHits(ranked []find.Hit, byPath map[string]scanner.FileAnalysis, defs map[string][]string, q question, limit int) (hits []find.Hit, exact bool) {
	if len(defs) > 0 {
		scores := make(map[string]float64, len(ranked))
		for _, hit := range ranked {
			scores[hit.Path] = hit.Score
		}
		for p, names := range defs {
			hits = append(hits, find.Hit{Path: p, Score: scores[p], Matched: uniqueStable(names)})
		}
		sort.Slice(hits, func(i, j int) bool {
			if hits[i].Score != hits[j].Score {
				return hits[i].Score > hits[j].Score
			}
			return hits[i].Path < hits[j].Path
		})
		hits = sourceFirst(hits, q)
	} else {
		hits = adaptiveShortlist(sourceFirst(filterReliableHits(ranked, byPath, q), q))
	}
	return hits[:min(len(hits), limit, maxCards)], len(defs) > 0
}

// stem cuts the common English endings, so that parse, parsed, parser and
// parsing compare equal. Its result is for comparing, not for printing.
func stem(w string) string {
	strip := func(endings ...string) {
		for _, end := range endings {
			if base, ok := strings.CutSuffix(w, end); ok && len(base) >= 3 {
				w = base
				return
			}
		}
	}
	if !strings.HasSuffix(w, "ss") {
		strip("s")
	}
	strip("ing", "ed", "ion")
	strip("er", "or")
	strip("e")
	return w
}

func contentTerms(query string) question {
	words := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	if len(words) <= 1 {
		return question{terms: words}
	}
	terms := make([]string, 0, len(words))
	for _, w := range words {
		if !stopwords[strings.ToLower(w)] {
			terms = append(terms, w)
		}
	}
	return question{terms: terms, sentence: true, first: words[0]}
}

// kindWords mark the capitalised word opening a sentence as a type name.
var kindWords = []string{"type", "struct", "class", "interface", "enum", "trait", "protocol", "record", "object"}

// lookup is one word of a question to resolve as a declared name.
type lookup struct {
	name     string
	fold     bool // the index may match it in another case
	typeOnly bool
	goOnly   bool // too common a word for the line patterns of other languages
}

// lookups picks the words of q that can be names. Inside a sentence a word must
// look like an identifier (inner capital, digit or underscore), so the verb
// "run" does not name func Run; a merely capitalised word can name a type.
func lookups(q question) []lookup {
	var out []lookup
	kindAsked := slices.ContainsFunc(q.terms, func(w string) bool { return slices.Contains(kindWords, w) })
	for _, term := range q.terms {
		shaped := strings.ContainsFunc(term[1:], func(r rune) bool {
			return r == '_' || unicode.IsUpper(r) || unicode.IsDigit(r)
		})
		plain := !shaped && strings.ToLower(term) == term
		switch {
		case shaped || len(q.terms) == 1:
			out = append(out, lookup{name: term, fold: shaped || !q.sentence, goOnly: plain})
		case !plain && (term != q.first || kindAsked):
			out = append(out, lookup{name: term, typeOnly: true})
		}
	}
	return out
}

// definition says path declares name, which answers the looked-up term. A weak
// one (other letter case, or a local variable) counts only when no file
// declares the term properly.
type definition struct {
	term, path, name string
	weak             bool
}

func mergeDefinitions(found []definition) map[string][]string {
	strong := make(map[string]bool)
	for _, d := range found {
		strong[d.term] = strong[d.term] || !d.weak
	}
	defs := make(map[string][]string)
	for _, d := range found {
		if !d.weak || !strong[d.term] {
			defs[d.path] = append(defs[d.path], d.name)
		}
	}
	return defs
}

func indexedDefinitions(analyses []scanner.FileAnalysis, names []lookup) []definition {
	var out []definition
	for _, a := range analyses {
		for _, l := range names {
			indexed := a.Types
			if !l.typeOnly {
				indexed = symbols(a)
			}
			for _, name := range indexed {
				if name == l.name || l.fold && strings.EqualFold(name, l.name) {
					out = append(out, definition{term: l.name, path: a.Path, name: name, weak: name != l.name})
				}
			}
		}
	}
	return out
}

// readSources reads every source file once. It returns the files that declare
// one of names, because the index holds functions but few types and no
// constants, and a hash of all paths and contents, which changes with the code
// and never with the question.
func readSources(ctx context.Context, root string, filters scanner.Filters, names []lookup) ([]definition, string, error) {
	files, err := scanner.ScanConfiguredFilesWithFilters(ctx, root, scanner.NewGitIgnoreCache(root), filters)
	if err != nil {
		return nil, "", err
	}
	patterns := newDeclPatterns(names)
	var out []definition
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	sum := sha1.New()
	for _, f := range files {
		lang := scanner.DetectLanguage(f.Path)
		if lang == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		data, err := os.ReadFile(filepath.Join(root, f.Path))
		fmt.Fprintf(sum, "%s\x00%d\x00", filepath.ToSlash(f.Path), len(data))
		if err != nil {
			continue
		}
		sum.Write(data)
		if !slices.ContainsFunc(names, func(l lookup) bool { return bytes.Contains(data, []byte(l.name)) }) {
			continue
		}
		declared := goDeclarations
		if lang != "go" {
			declared = func(data []byte) []declaration { return patterns.declarations(lang, data) }
		}
		for _, d := range declared(data) {
			for _, l := range names {
				if d.name == l.name && (d.isType || !l.typeOnly) && (lang == "go" || !l.goOnly) {
					out = append(out, definition{term: l.name, path: f.Path, name: d.name, weak: d.local})
				}
			}
		}
	}
	return out, hex.EncodeToString(sum.Sum(nil)[:6]), nil
}

type declaration struct {
	name          string
	isType, local bool
}

// goDeclarations lists the top-level names and methods of a Go file, or those
// the parser could recover when it has syntax errors.
func goDeclarations(data []byte) []declaration {
	file, _ := parser.ParseFile(token.NewFileSet(), "", data, parser.SkipObjectResolution)
	if file == nil {
		return nil
	}
	var out []declaration
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			out = append(out, declaration{name: decl.Name.Name})
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					out = append(out, declaration{name: spec.Name.Name, isType: true})
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						if name.Name != "_" {
							out = append(out, declaration{name: name.Name})
						}
					}
				}
			}
		}
	}
	return out
}

// declPatterns find declarations in languages other than Go.
//
// ponytail: line patterns, not parsers; they miss names declared without a
// keyword, such as Python module constants and C #defines.
type declPatterns struct{ c, other *regexp.Regexp }

func newDeclPatterns(names []lookup) declPatterns {
	var words []string
	for _, l := range names {
		if !l.goOnly {
			words = append(words, l.name)
		}
	}
	if len(words) == 0 {
		return declPatterns{}
	}
	name := `[ \t]+(` + strings.Join(words, "|") + `)`
	// What follows the name tells a declaration from a mention: an import
	// specifier (type X,), a C variable (struct X *p, const X &r), or a member
	// of X (fun X.f, class X::Y).
	compile := func(afterType string) *regexp.Regexp {
		return regexp.MustCompile(`(?m)^([ \t]*)(?:[\w@()]+[ \t]+)*?(?:` +
			`(?:func|function|fun|fn|def)` + name + `(?:[^\w.:]|$)|` +
			`(?:const|let|var|val)` + name + `[ \t]*(?:[=,;\r]|:[^:]|by\b|$)|` +
			`type` + name + `\s*[=<({:;\[]|` +
			`(?:class|struct|union|interface|enum|trait|protocol|object|module|mod|record)` + name + afterType + `)`)
	}
	return declPatterns{
		c:     compile(`\s*(?:\{|:[^:]|final\b)`),
		other: compile(`(?:[^\w.:,*&)}]|:[^:]|:?$)`),
	}
}

func (p declPatterns) declarations(lang string, data []byte) []declaration {
	pattern := p.other
	if lang == "c" || lang == "cpp" {
		pattern = p.c
	}
	if pattern == nil {
		return nil
	}
	var out []declaration
	for _, m := range pattern.FindAllSubmatch(blankProse(lang, data), -1) {
		if slices.ContainsFunc(bytes.Fields(m[0]), func(w []byte) bool { return string(w) == "import" }) {
			continue
		}
		out = append(out, declaration{
			name:   string(slices.Concat(m[2:]...)),
			isType: len(m[4])+len(m[5]) > 0,
			local:  len(m[3]) > 0 && len(m[1]) > 0,
		})
	}
	return out
}

// The prose patterns also match one-line strings and comments, so that a
// comment opener inside one of those does not start a comment.
const (
	quoted      = `"""(?s:.*?)"""|'''(?s:.*?)'''|"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'`
	slashQuoted = quoted + `|//[^\n]*|/\*(?s:.*?)\*/|--\[\[(?s:.*?)\]\]`
)

var (
	hashProse  = regexp.MustCompile(quoted + `|#[^\n]*|(?m:^=begin\b(?s:.*?)^=end\b)`)
	slashProse = regexp.MustCompile(slashQuoted)
	jsProse    = regexp.MustCompile(slashQuoted + "|`(?:\\\\(?s:.)|[^`\\\\])*`")
)

// blankProse removes the comments and strings of data that span lines, where a
// line of prose can read like a declaration.
func blankProse(lang string, data []byte) []byte {
	prose := slashProse
	switch lang {
	case "python", "ruby", "bash", "elixir":
		prose = hashProse
	case "javascript", "typescript":
		prose = jsProse
	}
	return prose.ReplaceAllFunc(data, func(m []byte) []byte {
		if bytes.HasPrefix(m, []byte("/*")) || bytes.ContainsRune(m, '\n') {
			return []byte(" ")
		}
		return m
	})
}

// sourceFirst moves test files behind source files, keeping rank order within
// each group, unless the question is about tests.
func sourceFirst(hits []find.Hit, q question) []find.Hit {
	for _, tok := range splitIdentTokens(strings.Join(q.terms, " ")) {
		switch tok {
		case "test", "tests", "testing":
			return hits
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		return !supporting(hits[i].Path) && supporting(hits[j].Path)
	})
	return hits
}

// supporting reports whether p is a test, or sits in a directory of tests,
// examples or benchmarks.
func supporting(p string) bool {
	dirs := strings.Split(path.Dir(filepath.ToSlash(p)), "/")
	return scanner.IsTestFile(p) || slices.ContainsFunc(dirs, func(d string) bool {
		switch d {
		case "test", "tests", "__tests__", "spec", "testdata", "fixtures", "example", "examples", "bench", "benches", "benchmarks":
			return true
		}
		return false
	})
}

// filterReliableHits keeps hits that carry most of the question's words. When
// the question has a word the project never uses, two of the others must also
// share one symbol or file name: "cargo metadata" from loadCargoMetadata is
// evidence, "time" and "run" from unrelated names are not.
func filterReliableHits(hits []find.Hit, byPath map[string]scanner.FileAnalysis, q question) []find.Hit {
	qtokens := splitIdentTokens(strings.Join(q.terms, " "))
	if len(qtokens) == 0 {
		return nil
	}
	known := make(map[string]bool)
	for _, a := range byPath {
		addTokens(known, a.Path)
		for _, name := range symbols(a) {
			addTokens(known, name)
		}
	}
	foreign := carried(known, qtokens) < len(qtokens)
	out := make([]find.Hit, 0, len(hits))
	for _, hit := range hits {
		surface := make(map[string]bool)
		addTokens(surface, hit.Path)
		// One word left of a sentence ("what time is it") is too thin to
		// trust unless a file or directory carries it.
		// hit.Matched is capped, so it can miss the name that carries a word.
		if !q.sentence || len(qtokens) > 1 {
			for _, name := range symbols(byPath[hit.Path]) {
				addTokens(surface, name)
			}
		}
		if hit.Score < minScoreFloor || carried(surface, qtokens) <= len(qtokens)/2 {
			continue
		}
		if foreign && !shareName(byPath[hit.Path], qtokens) {
			continue
		}
		out = append(out, hit)
	}
	return out
}

// shareName reports whether one symbol or the file name carries two qtokens.
func shareName(a scanner.FileAnalysis, qtokens []string) bool {
	return slices.ContainsFunc(append(symbols(a), path.Base(a.Path)), func(name string) bool {
		have := make(map[string]bool)
		addTokens(have, name)
		return carried(have, qtokens) >= 2
	})
}

func symbols(a scanner.FileAnalysis) []string {
	return append(append([]string{}, a.Functions...), a.Types...)
}

func addTokens(set map[string]bool, s string) {
	for _, tok := range splitIdentTokens(s) {
		set[stem(tok)] = true
	}
}

func carried(have map[string]bool, qtokens []string) int {
	n := 0
	for _, q := range qtokens {
		if have[stem(q)] {
			n++
		}
	}
	return n
}

// splitIdentTokens mirrors find's identifier splitting: camelCase, snake_case,
// path separators, and punctuation all become lowercase words of length >= 2.
func splitIdentTokens(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) >= 2 {
			out = append(out, strings.ToLower(string(cur)))
		}
		cur = cur[:0]
	}
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && len(cur) > 0 && (!unicode.IsUpper(runes[i-1]) ||
			i+1 < len(runes) && unicode.IsLower(runes[i+1])):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	seen := make(map[string]struct{}, len(out))
	uniq := out[:0]
	for _, tok := range out {
		if _, ok := seen[tok]; ok {
			continue
		}
		seen[tok] = struct{}{}
		uniq = append(uniq, tok)
	}
	return uniq
}

func adaptiveShortlist(hits []find.Hit) []find.Hit {
	if len(hits) == 0 {
		return nil
	}
	best := hits[0].Score
	out := make([]find.Hit, 0, len(hits))
	for _, hit := range hits {
		if hit.Score < minScoreFloor {
			continue
		}
		if hit.Score < best*relativeKeep && len(out) > 0 {
			continue
		}
		out = append(out, hit)
		if len(out) >= maxCards {
			break
		}
	}
	return out
}

func buildCard(hit find.Hit, analysis scanner.FileAnalysis, graph *scanner.FileGraph, revision string) Card {
	cardType := "file"
	if hit.Hub {
		cardType = "hub"
	}
	if hit.Package != "" {
		cardType = "package"
	}

	base := path.Base(hit.Path)
	label := base
	if hit.Hub {
		label += " hub"
	}
	if hit.Package != "" {
		label = hit.Package + " package"
	}
	label = trimTokens(label, 15)

	symbols := symbols(analysis)
	if len(symbols) > maxSymbols {
		symbols = symbols[:maxSymbols]
	}

	var links []string
	importers, imports := 0, len(analysis.Imports)
	if graph != nil {
		importers = len(graph.Importers[hit.Path])
		if list := graph.Importers[hit.Path]; len(list) > 0 {
			links = append(links, takeBasenames(list, maxLinks)...)
		}
		if list := graph.Imports[hit.Path]; len(list) > 0 {
			links = append(links, takeBasenames(list, maxLinks)...)
		}
		if imports == 0 {
			imports = len(graph.Imports[hit.Path])
		}
	}
	links = uniqueStable(links)

	lang := analysis.Language
	if lang == "" {
		lang = strings.TrimPrefix(path.Ext(hit.Path), ".")
	}

	parts := []string{lang}
	if importers > 0 || hit.Importers > 0 {
		n := importers
		if n == 0 {
			n = hit.Importers
		}
		parts = append(parts, fmt.Sprintf("←%d", n))
	}
	if imports > 0 {
		parts = append(parts, fmt.Sprintf("→%d", imports))
	}
	if len(symbols) > 0 {
		parts = append(parts, "symbols: "+strings.Join(symbols, ", "))
	}
	if len(hit.Matched) > 0 {
		parts = append(parts, "matched: "+strings.Join(hit.Matched, ", "))
	}
	capsule := trimTokens(strings.Join(parts, " · "), 55)

	id := "file:" + hit.Path
	if hit.Package != "" {
		id = "package:" + hit.Package
	}

	return Card{
		ID:       id,
		Revision: revision,
		Type:     cardType,
		Label:    label,
		Capsule:  capsule,
		Paths:    []string{hit.Path},
		Links:    links,
		Score:    hit.Score,
	}
}

// fitBudget returns answer with the longest prefix of cards whose rendering
// stays within the budget. Cards outlive the echo and the coverage notes, which
// can be longer than all of them together.
func fitBudget(answer Answer, cards []Card, asJSON bool) (Answer, error) {
	answer.Status = StatusMatch
	for n := len(cards); n > 0; n-- {
		answer.Cards = cards[:n]
		answer.Message = matchMessage(answer.Cards)
		fitted, used, err := trimFraming(answer, asJSON)
		if err != nil {
			return Answer{}, err
		}
		if used <= answer.BudgetBytes {
			fitted.UsedBytes = used
			return fitted, nil
		}
	}
	answer.Cards = nil
	return noMatch(answer, StatusNoMatch+" — found candidates, but none fits the budget; raise it", asJSON)
}

// trimFraming shortens the echoed query, then drops the coverage sources (the
// status stays), then the echo, until answer fits its budget. It returns the
// size it reached, which can still be over.
func trimFraming(answer Answer, asJSON bool) (Answer, int, error) {
	used, err := measure(answer, asJSON)
	for _, trim := range []func(){
		func() { answer.Query = clipEscaped(answer.Query, minEchoBytes) },
		func() { answer.Coverage.Sources = []analysis.Source{} },
		func() { answer.Query = "" },
	} {
		if err != nil || used <= answer.BudgetBytes {
			break
		}
		trim()
		used, err = measure(answer, asJSON)
	}
	return answer, used, err
}

// noMatch finishes a NO_MATCH answer. Text is cut to the budget, but cut JSON
// would not parse, so a budget below its framing is an error.
func noMatch(answer Answer, message string, asJSON bool) (Answer, error) {
	answer.Status = StatusNoMatch
	answer.Message = message
	answer, used, err := trimFraming(answer, asJSON)
	if err != nil {
		return Answer{}, err
	}
	if asJSON && used > answer.BudgetBytes {
		return Answer{}, fmt.Errorf("budget of %d bytes is too small for a JSON answer; use at least %d", answer.BudgetBytes, used)
	}
	if !asJSON {
		used = len(RenderText(answer))
	}
	answer.UsedBytes = used
	return answer, nil
}

// measure is the size of answer's largest requested rendering, taken with
// used_bytes at its widest so filling it in cannot grow the JSON.
func measure(answer Answer, asJSON bool) (int, error) {
	text := len(renderText(answer))
	if !asJSON {
		return text, nil
	}
	answer.UsedBytes = answer.BudgetBytes
	data, err := RenderJSON(answer)
	if err != nil {
		return 0, err
	}
	// Text is cut to the budget when there are no cards to protect.
	if len(answer.Cards) == 0 {
		return len(data), nil
	}
	return max(text, len(data)), nil
}

func matchMessage(cards []Card) string {
	files := "1 file"
	if len(cards) != 1 {
		files = fmt.Sprintf("%d files", len(cards))
	}
	return StatusMatch + " — " + files + " matched by path and names"
}

// RenderText writes the agent-facing compact answer, never longer than its
// budget.
func RenderText(a Answer) string {
	return cut(renderText(a), a.BudgetBytes)
}

// RenderJSON writes the answer as one compact JSON line.
func RenderJSON(a Answer) ([]byte, error) {
	data, err := json.Marshal(a)
	return append(data, '\n'), err
}

func renderText(a Answer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "EXPERIMENTAL codemap ask (%s)\n", a.Schema)
	fmt.Fprintf(&b, "%s\n", a.Message)
	if a.Query != "" {
		fmt.Fprintf(&b, "query: %s\n", a.Query)
	}
	for i, card := range a.Cards {
		fmt.Fprintf(&b, "%d. %s [%s] %s\n", i+1, card.Paths[0], card.Type, card.Label)
		fmt.Fprintf(&b, "   %s\n", card.Capsule)
		if len(card.Links) > 0 {
			fmt.Fprintf(&b, "   links: %s\n", strings.Join(card.Links, ", "))
		}
		fmt.Fprintf(&b, "   id=%s rev=%s score=%.3f\n", card.ID, card.Revision, card.Score)
	}
	notes := make([]string, 0, len(a.Coverage.Sources))
	for _, s := range a.Coverage.Sources {
		if s.Detail != "" {
			notes = append(notes, s.Detail)
		}
	}
	if a.Coverage.Status != "" {
		if len(notes) == 0 {
			omitted := ""
			if a.Coverage.Status != analysis.CoverageComplete && len(a.Coverage.Sources) == 0 {
				omitted = " (notes omitted to fit the budget; raise it to read them)"
			}
			fmt.Fprintf(&b, "Coverage: %s%s\n", a.Coverage.Status, omitted)
		} else {
			fmt.Fprintf(&b, "Coverage: %s — %s\n", a.Coverage.Status, strings.Join(notes, "; "))
		}
	}
	fmt.Fprintf(&b, "budget_cap: %d bytes\n", a.BudgetBytes)
	return b.String()
}

// Render writes RenderText to w.
func Render(w io.Writer, a Answer) {
	_, _ = io.WriteString(w, RenderText(a))
}

func takeBasenames(paths []string, n int) []string {
	out := make([]string, 0, n)
	for _, p := range paths {
		out = append(out, path.Base(p))
		if len(out) >= n {
			break
		}
	}
	return out
}

func uniqueStable(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func trimTokens(s string, max int) string {
	fields := strings.Fields(s)
	if len(fields) <= max {
		return strings.Join(fields, " ")
	}
	return strings.Join(fields[:max], " ")
}

// coverage drops the per-source language list: it is the same for every
// answer and would take a fifth of the default budget.
func coverage(sources []analysis.Source) analysis.Coverage {
	c := scanner.CoverageFromSources(sources)
	for i := range c.Sources {
		c.Sources[i].Languages = nil
	}
	return c
}

// clip shortens s to max bytes, marking the cut.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return cut(s, max-len("…")) + "…"
}

// clipEscaped is clip with max counted in the bytes s takes as a JSON string.
func clipEscaped(s string, max int) string {
	size := func(s string) int {
		data, _ := json.Marshal(s) // a string always encodes
		return len(data) - len(`""`)
	}
	if size(s) <= max {
		return s
	}
	end := 0
	for left := max - len("…"); ; {
		_, width := utf8.DecodeRuneInString(s[end:])
		if left -= size(s[end : end+width]); left < 0 {
			return s[:end] + "…"
		}
		end += width
	}
}

// cut shortens s to max bytes without splitting a rune.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
