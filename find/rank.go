package find

import (
	"bytes"
	"context"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"codemap/scanner"
)

// Doc is one file to rank: its analysis, if its language has one, and its text.
type Doc struct {
	Analysis scanner.FileAnalysis
	Body     []byte
}

// unindexed are the extensions that hold code or markup a change touches but
// that the scanner does not parse, so only their path and text can match.
var unindexed = func() map[string]bool {
	set := map[string]bool{}
	for _, ext := range strings.Fields(`.vue .svelte .astro .heex .leex .eex .erb .haml .slim .hbs .ejs .pug .twig .liquid
		.html .htm .jsp .jelly .cshtml .razor .xaml .proto .graphql .gql .sql .prisma .css .scss .less .tf`) {
		set[ext] = true
	}
	return set
}()

// Load reads the text of every analyzed file, and of the code and markup files
// the scanner has no parser for.
func Load(ctx context.Context, root string, filters scanner.Filters, analyses []scanner.FileAnalysis) ([]Doc, error) {
	docs := make([]Doc, 0, len(analyses))
	seen := make(map[string]bool, len(analyses))
	for _, a := range analyses {
		docs = append(docs, Doc{Analysis: a})
		seen[a.Path] = true
	}
	// A scan that was refused for its size must not be replaced by a walk.
	if len(analyses) > 0 {
		files, err := scanner.ScanConfiguredFilesWithFilters(ctx, root, scanner.NewGitIgnoreCache(root), filters)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			p := filepath.ToSlash(f.Path)
			if !seen[p] && (unindexed[strings.ToLower(f.Ext)] || scanner.IsSourceExt(f.Ext)) {
				docs = append(docs, Doc{Analysis: scanner.FileAnalysis{Path: p}})
			}
		}
	}
	err := each(ctx, len(docs), func(i int) {
		p := docs[i].Analysis.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Size() <= maxBodySize {
			docs[i].Body, _ = os.ReadFile(p) // an unreadable file still has a name
		}
	})
	return slices.DeleteFunc(docs, func(d Doc) bool {
		return strings.HasSuffix(d.Analysis.Path, ".ts") && scanner.IsQtTranslation(d.Body)
	}), err
}

// each runs do for 0..n-1 on every core.
func each(ctx context.Context, n int, do func(int)) error {
	workers := min(runtime.GOMAXPROCS(0), n)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < n && ctx.Err() == nil; i += workers {
				do(i)
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// query is what a search looks for.
type query struct {
	words []string       // distinct stems
	index map[string]int // stem -> position in words
	first [256]bool      // first bytes of the stems, to skip other words fast
	exact []string       // whole identifiers, as written
	tests bool           // the question is about tests
	trust []float64      // per word, 0..1: how much it is about the code
}

// instructions are words that tell an agent how to work, not what the code is
// about. In a question they count like any other word: "where are commits
// pushed" is about commits.
var instructions = func() map[string]bool {
	words := make(map[string]bool)
	for _, w := range strings.Fields(`above actual add after agent agents answer any anyone anything ask assume avoid back bad before below branch brief bug
		careful change changed changelog check claim clear code codebase command commit complete concise confirm context convention correct cover create current
		describe detail directory doc documentation don edge edit end ensure every everything exact exactly exist existing explain explore extra
		fail feature figure file final find finish first fix focus follow following format full function generated git good guess help identify implement
		implementation important include instruction investigate issue keep know leave line lint linter list locate look make message minimal miss missing
		modify must name need never new newly note nothing number one open order output parallel pass paste path plan possible project provide pull push
		question read reading ready relative relevant remove repo report repository request requirement result return review risk root run
		sentence show short similar sort source start stay step stop structure style suite sum summary sure task tell test thorough thoroughly today touch under understand
		unit update verify way web word write yourself`) {
		words[stem(w)] = true
	}
	return words
}()

// stopwords are question words that say nothing about code.
var stopwords = func() map[string]bool {
	words := make(map[string]bool)
	for _, w := range strings.Fields(`a about all also am an and any are as at be been best but by can could
		declared defined definition did didn do does doesn doing don each every explain for from get had has have how if implemented in
		into instead is isn it its ll located many me more most much my new no not now of off on only or our out over please re same set should so some
		tell than that the their them then there these they this those through to too up us use used uses using ve very was
		we were what when where which while who whom whose why will with without won work works would you your`) {
		words[w] = true
	}
	return words
}()

func parseQuery(text string) query {
	q := query{index: map[string]int{}}
	raw := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' })
	for _, keepAll := range []bool{false, true} {
		for _, w := range raw {
			if !keepAll && len(raw) > 1 && stopwords[strings.ToLower(w)] {
				continue
			}
			shaped := strings.ContainsFunc(w[1:], func(r rune) bool { return r == '_' || unicode.IsUpper(r) })
			if (shaped || len(raw) == 1) && !slices.Contains(q.exact, w) {
				q.exact = append(q.exact, w)
			}
			eachWord([]byte(w), func(word []byte) {
				q.tests = q.tests || strings.HasPrefix(string(word), "test")
				s := stem(string(word))
				if _, dup := q.index[s]; !dup {
					q.index[s] = len(q.words)
					q.words = append(q.words, s)
					q.first[s[0]] = true
				}
			})
		}
		if len(q.words) > 0 {
			break // else every word was a stopword: take them all
		}
	}
	// A long text is a task, and "leave the tests alone" is part of many.
	if len(q.words) > maxQuestionWords {
		q.tests = false
		q.weigh(text)
	}
	return q
}

// weigh sets trust for a long text. A word counts as much as the sentence it
// is in is about the code, so "leave out tests and changelogs" adds little.
func (q *query) weigh(text string) {
	q.trust = make([]float64, len(q.words))
	for _, sentence := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("\n.;:!?", r) }) {
		var words []int
		chores := 0
		eachWord([]byte(sentence), func(word []byte) {
			if i, ok := q.index[stem(string(word))]; ok {
				words = append(words, i)
				if instructions[q.words[i]] {
					chores++
				}
			}
		})
		if len(words) == 0 {
			continue
		}
		about := 1 - float64(chores)/float64(len(words))
		for _, i := range words {
			trust := about * about
			if instructions[q.words[i]] {
				trust *= 0.25
			}
			q.trust[i] = max(q.trust[i], trust)
		}
	}
}

// maxQuestionWords is the most words a question has; above it text is a task.
const maxQuestionWords = 12

// field counts the query's words in text and adds them, weighted, to counts.
// It returns how many words the text has.
func (q *query) field(text []byte, weight float64, counts []float64) int {
	total := 0
	eachWord(text, func(word []byte) {
		total++
		if !q.first[word[0]] {
			return
		}
		if i, ok := q.index[stem(string(word))]; ok {
			counts[i] += weight
		}
	})
	return total
}

// RankDocs returns every doc that matches text, best first.
//
// The score is BM25F: a word's occurrences in the name, directory, symbols and
// body are weighted and added before they saturate, so a word repeated in one
// field cannot outweigh a second word of the query.
func RankDocs(docs []Doc, text string, w Weights) []Hit {
	q := parseQuery(text)
	if len(q.words) == 0 || len(docs) == 0 {
		return nil
	}
	n := len(q.words)
	counts := make([]float64, len(docs)*n)
	lengths := make([]float64, len(docs))
	named := make([]bool, len(docs)) // matched by more than its body
	_ = each(context.Background(), len(docs), func(i int) {
		a, row := docs[i].Analysis, counts[i*n:(i+1)*n]
		q.field([]byte(strings.TrimSuffix(path.Base(a.Path), path.Ext(a.Path))), w.Name, row)
		q.field([]byte(path.Dir(a.Path)), w.Dir, row)
		for _, names := range [][]string{a.Functions, a.Types} {
			for _, name := range names {
				q.field([]byte(name), w.Symbol, row)
			}
		}
		named[i] = slices.ContainsFunc(row, func(c float64) bool { return c > 0 })
		lengths[i] = float64(q.field(docs[i].Body, w.Body, row))
	})

	average := 1.0
	for _, l := range lengths {
		average += l / float64(len(docs))
	}
	rarity := make([]float64, n)
	for word := range rarity {
		df := 0.0
		for i := range docs {
			if counts[i*n+word] > 0 {
				df++
			}
		}
		rarity[word] = math.Log((float64(len(docs))-df+0.5)/(df+0.5) + 1)
		if q.trust != nil {
			rarity[word] *= q.trust[word]
		}
	}

	var hits []Hit
	for i, d := range docs {
		score, carried := 0.0, 0
		norm := w.Saturation * (1 - w.Length + w.Length*lengths[i]/average)
		for word, c := range counts[i*n : (i+1)*n] {
			if c > 0 {
				score += rarity[word] * c * (w.Saturation + 1) / (c + norm)
				carried++
			}
		}
		// One shared word in a body is chance, unless it is all there is.
		if carried == 0 || !named[i] && carried < min(2, n) {
			continue
		}
		if w.Pair > 0 && carried > 1 {
			for _, second := range q.pairs(d.Analysis) {
				score += w.Pair * (rarity[second-1] + rarity[second]) / 2
			}
		}
		if !q.tests && (supporting(d.Analysis.Path) || generated(d)) {
			score *= w.Support
		}
		if q.defines(d.Analysis) {
			score += w.Defines
		}
		hit := Hit{Path: d.Analysis.Path, Score: round(score), Matched: q.matched(d.Analysis)}
		if len(hit.Matched) == 0 {
			hit.Matched = []string{bodyTag}
		}
		hits = append(hits, hit)
	}
	sortHits(hits)
	return hits
}

// maxLineText bounds the quoted line, in bytes.
const maxLineText = 110

// locate fills in, for each hit, the line that carries the most words of the
// query. Between lines with as many, the one with words rarer in that file wins.
func locate(hits []Hit, docs []Doc, text string) {
	q := parseQuery(text)
	bodies := make(map[string][]byte, len(hits))
	for _, h := range hits {
		bodies[h.Path] = nil
	}
	for _, d := range docs {
		if _, shown := bodies[d.Analysis.Path]; shown {
			bodies[d.Analysis.Path] = d.Body
		}
	}
	if len(q.words) == 0 {
		return
	}
	row := make([]float64, len(q.words))
	for i, h := range hits {
		lines := bytes.Split(bodies[h.Path], []byte("\n"))
		seen := make([]float64, len(q.words))
		for _, line := range lines {
			clear(row)
			q.field(line, 1, row)
			for w, c := range row {
				if c > 0 {
					seen[w]++
				}
			}
		}
		best := 0.0
		for n, line := range lines {
			clear(row)
			q.field(line, 1, row)
			score := 0.0
			for w, c := range row {
				if c > 0 {
					weight := 1 + 1/seen[w]
					if q.trust != nil {
						weight *= q.trust[w]
					}
					score += weight
				}
			}
			if score > best {
				best, hits[i].Line, hits[i].Text = score, n+1, clip(string(bytes.TrimSpace(line)))
			}
		}
	}
}

func clip(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= maxLineText {
		return s
	}
	end := maxLineText
	for !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

// pairs lists the words of the query that follow the one before them in a's
// path or in one of its symbols, as "follow point" does in FollowPointLine.
func (q *query) pairs(a scanner.FileAnalysis) []int {
	found := make([]bool, len(q.words))
	look := func(text string) {
		last := -2
		eachWord([]byte(text), func(word []byte) {
			i, ok := q.index[stem(string(word))]
			if !ok {
				last = -2
				return
			}
			if i == last+1 {
				found[i] = true
			}
			last = i
		})
	}
	look(strings.TrimSuffix(a.Path, path.Ext(a.Path)))
	for _, names := range [][]string{a.Functions, a.Types} {
		for _, name := range names {
			look(name)
		}
	}
	var out []int
	for i, yes := range found {
		if yes {
			out = append(out, i)
		}
	}
	return out
}

func (q *query) defines(a scanner.FileAnalysis) bool {
	return slices.ContainsFunc(q.exact, func(name string) bool {
		return slices.Contains(a.Functions, name) || slices.Contains(a.Types, name)
	})
}

// matched lists the file name and symbols that carry a word of the query,
// those that carry the most first.
func (q *query) matched(a scanner.FileAnalysis) []string {
	type match struct {
		name    string
		carried int
	}
	var found []match
	row := make([]float64, len(q.words))
	for _, name := range slices.Concat([]string{path.Base(a.Path)}, a.Functions, a.Types) {
		clear(row)
		q.field([]byte(name), 1, row)
		carried := 0
		for _, c := range row {
			if c > 0 {
				carried++
			}
		}
		if carried > 0 && !slices.ContainsFunc(found, func(m match) bool { return m.name == name }) {
			found = append(found, match{name, carried})
		}
	}
	slices.SortStableFunc(found, func(a, b match) int { return b.carried - a.carried })
	var out []string
	for _, m := range found[:min(len(found), maxMatched)] {
		out = append(out, m.name)
	}
	return out
}

// supporting reports whether p is a test, or sits in a directory of tests,
// examples or benchmarks.
func supporting(p string) bool {
	return scanner.IsTestFile(p) || slices.ContainsFunc(strings.Split(strings.ToLower(path.Dir(p)), "/"), func(d string) bool {
		switch d {
		case "t", "test", "tests", "__tests__", "__mocks__", "spec", "specs", "testdata", "fixtures", "e2e",
			"example", "examples", "bench", "benches", "benchmarks", "playground":
			return true
		}
		return false
	})
}

// generated reports whether a tool wrote d: it sits in a directory of
// generated code, or says so near its top.
func generated(d Doc) bool {
	dir := "/" + strings.ToLower(path.Dir(d.Analysis.Path)) + "/"
	if strings.Contains(dir, "/generated/") || strings.Contains(dir, "/__generated__/") {
		return true
	}
	head := d.Body[:min(len(d.Body), 1024)]
	return bytes.Contains(head, []byte("DO NOT EDIT")) || bytes.Contains(head, []byte("@generated"))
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

// eachWord calls do with every word of two letters or more in text, in lower
// case: camelCase, snake_case, kebab-case, dots and slashes are all
// boundaries, and an acronym run ends before its last capital (HTTPServer is
// http, server). do must not keep the slice.
func eachWord(text []byte, do func([]byte)) {
	var buf [64]byte
	word := buf[:0]
	letters := 0
	flush := func() {
		if letters >= 2 {
			do(word)
		}
		word, letters = word[:0], 0
	}
	wasUpper := false
	for i := 0; i < len(text); {
		r, size := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, size = utf8.DecodeRune(text[i:])
		}
		i += size
		switch {
		case 'a' <= r && r <= 'z' || '0' <= r && r <= '9':
			word = append(word, byte(r))
			wasUpper = false
		case 'A' <= r && r <= 'Z' || r >= utf8.RuneSelf && unicode.IsUpper(r):
			next := rune(0)
			if i < len(text) {
				next, _ = utf8.DecodeRune(text[i:])
			}
			if letters > 0 && (!wasUpper || unicode.IsLower(next)) {
				flush()
			}
			word = utf8.AppendRune(word, unicode.ToLower(r))
			wasUpper = true
		case r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			word = utf8.AppendRune(word, r)
			wasUpper = false
		default:
			flush()
			continue
		}
		letters++
	}
	flush()
}
