package ask

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"codemap/analysis"
	"codemap/find"
	"codemap/scanner"
)

func TestRunReturnsMatchWithCompactCards(t *testing.T) {
	root := writeAskFixture(t)
	answer, err := Run(context.Background(), root, scanner.Filters{}, "UseTheme SaveTheme", Options{Limit: 5, BudgetBytes: 900})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Status != StatusMatch {
		t.Fatalf("status = %s message = %q", answer.Status, answer.Message)
	}
	if !answer.Experimental || answer.Schema != Schema {
		t.Fatalf("experimental markers missing: %+v", answer)
	}
	if len(answer.Cards) == 0 {
		t.Fatal("expected at least one card")
	}
	text := RenderText(answer)
	if !strings.Contains(text, "EXPERIMENTAL") || !strings.Contains(text, "MATCH") {
		t.Fatalf("render missing markers:\n%s", text)
	}
	if answer.UsedBytes <= 0 {
		t.Fatalf("used_bytes=%d", answer.UsedBytes)
	}
	for _, card := range answer.Cards {
		if card.ID == "" || card.Revision == "" || card.Capsule == "" || card.Label == "" {
			t.Fatalf("incomplete card: %+v", card)
		}
		if len(strings.Fields(card.Label)) > 15 {
			t.Fatalf("label too long: %q", card.Label)
		}
	}
}

func TestRunReturnsExplicitNoMatch(t *testing.T) {
	root := writeAskFixture(t)
	answer, err := Run(context.Background(), root, scanner.Filters{}, "quantum flux capacitor zucchini", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Status != StatusNoMatch {
		t.Fatalf("status = %s cards=%+v", answer.Status, answer.Cards)
	}
	if !strings.Contains(answer.Message, StatusNoMatch) {
		t.Fatalf("message = %q", answer.Message)
	}
	if len(answer.Cards) != 0 {
		t.Fatalf("NO_MATCH must not return cards, got %+v", answer.Cards)
	}
}

func TestRunEmptyQueryIsNoMatch(t *testing.T) {
	answer, err := Run(context.Background(), t.TempDir(), scanner.Filters{}, "  ", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Status != StatusNoMatch || !strings.Contains(answer.Message, "empty query") {
		t.Fatalf("got %+v", answer)
	}
}

func TestAdaptiveShortlistStopsOnWeakTrail(t *testing.T) {
	hits := []find.Hit{
		{Path: "a.go", Score: 8.0},
		{Path: "b.go", Score: 6.0},
		{Path: "c.go", Score: 2.0}, // below relativeKeep of best
		{Path: "d.go", Score: 0.1}, // below floor
	}
	got := adaptiveShortlist(hits)
	if len(got) != 2 || got[0].Path != "a.go" || got[1].Path != "b.go" {
		t.Fatalf("shortlist = %+v", got)
	}
}

func TestFilterReliableHitsRequiresOverlap(t *testing.T) {
	hits := []find.Hit{
		{Path: "main_test.go", Score: 5.5, Matched: []string{"TestNonexistentPath"}},
		{Path: "theme/use_theme.go", Score: 9.0, Matched: []string{"UseTheme", "SaveTheme"}},
	}
	byPath := map[string]scanner.FileAnalysis{
		"main_test.go":       {Path: "main_test.go", Functions: []string{"TestNonexistentPath"}},
		"theme/use_theme.go": {Path: "theme/use_theme.go", Functions: []string{"UseTheme", "SaveTheme"}},
	}
	if got := filterReliableHits(hits, byPath, contentTerms("quantum flux capacitor zucchini")); len(got) != 0 {
		t.Fatalf("expected NO reliable hits for nonsense, got %+v", got)
	}
	if got := filterReliableHits(hits, byPath, contentTerms("nonexistent flibbertigibbet xyzzy")); len(got) != 0 {
		t.Fatalf("single accidental token among many should NO_MATCH, got %+v", got)
	}
	got := filterReliableHits(hits, byPath, contentTerms("UseTheme SaveTheme"))
	if len(got) != 1 || got[0].Path != "theme/use_theme.go" {
		t.Fatalf("UseTheme SaveTheme filter = %+v", got)
	}
	if got := filterReliableHits(hits, byPath, contentTerms("theme persistence")); len(got) != 0 {
		// Lexical only: "persistence" does not stem to Persist/Preference.
		t.Fatalf("synonym-only second token should stay NO_MATCH in this slice, got %+v", got)
	}
}

func TestRunAnswersTable(t *testing.T) {
	root := writeAskFixture(t)
	tests := []struct {
		query string
		want  []string // files that must be the whole answer; none means NO_MATCH
	}{
		{"what is the best pizza topping for a party", nil},
		{"how do I file my taxes", nil},
		{"what is the weather in Paris today", nil},
		{"who won the world cup in 2018", nil},
		{"how do I start a small business", nil},
		{"what is the best time to run a marathon", nil},
		{"how do I train my dog to sit", nil},
		{"what is the capital of France", nil},
		{"how do I change a flat tire", nil},
		{"write me a poem about the sea", nil},
		{"when does the next train leave for Boston", nil},
		{"what time is it", nil},
		{"is it safe to eat raw salmon", nil},
		{"what should I name my new cat", nil},
		{"how do I set up a home network", nil},
		{"what is it for", nil},
		{"Session timed out while booking my flight", nil}, // capital only opens the sentence
		{strings.Repeat(`"\<>&`, 2000), nil},
		{"theme retry invoice", nil}, // known words, one per file

		{"UseTheme", []string{"theme/use_theme.go"}},
		{"usetheme", []string{"theme/use_theme.go"}},
		{"persistPreference", []string{"storage/preferences.go"}},
		{"where is FetchJSON defined?", []string{"net/client.go"}},
		{"net.FetchJSON", []string{"net/client.go"}},
		{"Session", []string{"store/session.go"}},       // Go type, not indexed
		{"SessionStore", []string{"store/types.go"}},    // file holding only types
		{"ExpireSession", []string{"store/session.go"}}, // Go method, not indexed
		{"WaitForState", []string{"store/session.go"}},  // stopword inside a name
		{"TestUseTheme", []string{"theme/use_theme_test.go"}},
		{"FetchJSON and SaveTheme", []string{"net/client.go", "theme/use_theme.go"}},
		{"NoSuchSymbol", nil},

		{"MaxPages", []string{"limits/limits.go"}}, // grouped Go declarations
		{"where is MinPages defined?", []string{"limits/limits.go"}},
		{"ErrFull", []string{"limits/limits.go"}},
		{"Quota", []string{"limits/limits.go"}},
		{"ceiling", []string{"limits/limits.go"}},
		{"Widget", []string{"widget/widget.go"}}, // not the comments that mention it

		{"where is the Session type", []string{"store/session.go"}},
		{"what does the Quota struct hold", []string{"limits/limits.go"}},
		{"Session struct", []string{"store/session.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			answer, err := Run(context.Background(), root, scanner.Filters{}, tt.query, Options{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, card := range answer.Cards {
				got = append(got, card.Paths...)
			}
			sort.Strings(got)
			if !slices.Equal(got, tt.want) || (answer.Status == StatusMatch) != (len(tt.want) > 0) {
				t.Fatalf("status = %s files = %v, want %v", answer.Status, got, tt.want)
			}
		})
	}
}

func TestRunPrefersDeclarationsToMentions(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"src/types.ts":   "export default interface Account { id: number }\nexport type Ledger =\n  | string\nexport const useLedger = () => 1;\n",
		"src/glob.ts":    "const g = 'src/*';\nexport enum Tier { A }\n/* end */\n",
		"src/z.h":        "struct Packet\n{\n  int id;\n};\n",
		"src/z.py":       "class Parcel:\n    pass\n",
		"src/prose.py":   "\"\"\"\nclass Parcel is described here\n\"\"\"\nx = 1\n",
		"src/prose.ts":   "/*\nclass Account is described here\n*/\nexport const a = `\nclass Account in a template\n`;\n",
		"src/member.kt":  "fun Account.close() {}\n",
		"src/alias.ts":   "import type Account = Types.Account;\n",
		"src/z_other.go": "package src\n",
	}
	for _, f := range []string{"a", "b", "c", "d", "e", "f"} {
		files["src/"+f+".ts"] = "import type Account from \"./types\";\nimport {\n  type Ledger,\n  type Account\n} from \"./types\";\n" +
			"export function " + f + "Page() {\n  const useLedger = 1;\n}\n"
		files["src/"+f+".c"] = "struct Packet;\nstruct Packet *" + f + "_packet;\nconst struct Packet " + f + "_first;\n"
	}
	writeFiles(t, root, files)
	for query, want := range map[string]string{
		"Account":   "src/types.ts",
		"Ledger":    "src/types.ts",
		"useLedger": "src/types.ts",
		"Tier":      "src/glob.ts",
		"Packet":    "src/z.h",
		"Parcel":    "src/z.py",
	} {
		answer, err := Run(context.Background(), root, scanner.Filters{}, query, Options{BudgetBytes: 4000})
		if err != nil {
			t.Fatal(err)
		}
		if len(answer.Cards) != 1 || answer.Cards[0].Paths[0] != want {
			t.Errorf("%s: cards = %+v, want only %s", query, answer.Cards, want)
		}
	}
}

func TestExactNameOutranksOtherCase(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"a.go": "package a\n\nfunc ledger() {}\n",
		"b.go": "package a\n\ntype Ledger struct{}\n",
	})
	answer, err := Run(context.Background(), root, scanner.Filters{}, "Ledger", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Cards) != 1 || answer.Cards[0].Paths[0] != "b.go" {
		t.Fatalf("cards = %+v", answer.Cards)
	}
}

func TestFitBudgetTrimsFramingBeforeCards(t *testing.T) {
	card := Card{ID: "file:web/a.ts", Revision: "0123456789ab", Type: "file", Label: "a.ts", Capsule: strings.Repeat("s", 200), Paths: []string{"web/a.ts"}}
	answer := Answer{Schema: Schema, Query: strings.Repeat("q", maxEchoBytes), BudgetBytes: DefaultBudgetBytes}
	answer.Coverage.Status = "partial"
	for range 4 {
		answer.Coverage.Sources = append(answer.Coverage.Sources, analysis.Source{Name: "source", Status: "partial", Detail: strings.Repeat("d", 120)})
	}
	for _, asJSON := range []bool{false, true} {
		for _, budget := range []int{DefaultBudgetBytes, 700} {
			answer.BudgetBytes = budget
			got, err := fitBudget(answer, []Card{card, card}, asJSON)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != StatusMatch || len(got.Cards) == 0 || budget == DefaultBudgetBytes && len(got.Cards) != 2 || got.Coverage.Status != "partial" || got.UsedBytes > budget {
				t.Fatalf("json=%v budget %d: %+v", asJSON, budget, got)
			}
			if text := RenderText(got); len(got.Coverage.Sources) == 0 && !strings.Contains(text, "notes omitted") {
				t.Fatalf("dropped coverage notes without saying so:\n%s", text)
			}
		}
	}
	if len(answer.Coverage.Sources) != 4 {
		t.Fatal("fitBudget changed its input")
	}
}

func TestRunRanksSourceAboveTests(t *testing.T) {
	root := writeAskFixture(t)
	first := func(query string) string {
		answer, err := Run(context.Background(), root, scanner.Filters{}, query, Options{BudgetBytes: 4000})
		if err != nil {
			t.Fatal(err)
		}
		if len(answer.Cards) == 0 {
			t.Fatalf("%q: %s", query, answer.Message)
		}
		return answer.Cards[0].Paths[0]
	}
	if got := first("how does retry backoff work"); got != "retry/policy.go" {
		t.Fatalf("source question answered with %s", got)
	}
	if got := first("tests for retry backoff"); got != "retry/backoff_test.go" {
		t.Fatalf("test question answered with %s", got)
	}
}

func TestRunMatchesWordForms(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"app/blueprints.py":  "def register():\n    pass\n",
		"app/templating.py":  "def render():\n    pass\n",
		"app/skills.py":      "def load():\n    pass\n",
		"tests/rendering.py": "def rendered_templates():\n    pass\n\ndef render_template():\n    pass\n",
	})
	for query, want := range map[string]string{
		"how are blueprints registered": "app/blueprints.py",
		"how are templates rendered":    "app/templating.py", // tests/ directory ranks behind
		"where are skills loaded":       "app/skills.py",
		"where are invoices registered": "",
	} {
		answer, err := Run(context.Background(), root, scanner.Filters{}, query, Options{})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if len(answer.Cards) > 0 {
			got = answer.Cards[0].Paths[0]
		}
		if got != want {
			t.Errorf("%q: first card %q, want %q", query, got, want)
		}
	}
}

// find lists at most five matched names, which must not hide a sixth that
// carries the question's other word.
func TestReliabilityReadsEveryName(t *testing.T) {
	a := scanner.FileAnalysis{Path: "core/app.go", Functions: []string{"OpenA", "OpenB", "OpenC", "OpenD", "OpenE", "CloseTicket"}}
	hit := find.Hit{Path: a.Path, Score: 9, Matched: a.Functions[:5]}
	byPath := map[string]scanner.FileAnalysis{a.Path: a}
	if got := filterReliableHits([]find.Hit{hit}, byPath, contentTerms("open ticket")); len(got) != 1 {
		t.Fatalf("hit dropped: %+v", got)
	}
}

func TestStem(t *testing.T) {
	for _, forms := range [][]string{
		{"parse", "parses", "parsed", "parser", "parsing"},
		{"load", "loads", "loaded", "loader", "loading"},
		{"detect", "detected", "detection", "detector"},
		{"register", "registered", "registers"},
	} {
		for _, w := range forms[1:] {
			if stem(w) != stem(forms[0]) {
				t.Errorf("stem(%q) = %q, stem(%q) = %q", w, stem(w), forms[0], stem(forms[0]))
			}
		}
	}
	for _, w := range []string{"process", "ring", "user"} {
		if got := stem(w); got == "" || len(got) < 3 {
			t.Errorf("stem(%q) = %q", w, got)
		}
	}
}

func TestRunDedupesFilesOfOnePackage(t *testing.T) {
	root := writeAskFixture(t)
	answer, err := Run(context.Background(), root, scanner.Filters{}, "parse invoice total", Options{BudgetBytes: 8000})
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Cards) != 1 || answer.Cards[0].ID != "package:fixture/invoice" {
		t.Fatalf("two files of one package must share a card, got %+v", answer.Cards)
	}
}

func TestRunBudgetIsAHardCap(t *testing.T) {
	root := writeAskFixture(t)
	for _, query := range []string{"FetchJSON and SaveTheme", "parse invoice total", "stripe billing webhook", strings.Repeat("é", 500)} {
		for budget := 1; budget <= 1500; budget += 37 {
			answer, err := Run(context.Background(), root, scanner.Filters{}, query, Options{BudgetBytes: budget})
			if err != nil {
				t.Fatal(err)
			}
			text := RenderText(answer)
			if len(text) > budget || len(text) != answer.UsedBytes || !utf8.ValidString(text) {
				t.Fatalf("%.20q budget %d: %d bytes, used_bytes %d", query, budget, len(text), answer.UsedBytes)
			}
			if budget > 900 && query == "FetchJSON and SaveTheme" && len(answer.Cards) != 2 {
				t.Fatalf("budget %d kept %d cards, want 2", budget, len(answer.Cards))
			}
			answer, err = Run(context.Background(), root, scanner.Filters{}, query, Options{BudgetBytes: budget, JSON: true})
			if err != nil {
				if !strings.Contains(err.Error(), "too small") || budget > 900 {
					t.Fatalf("budget %d: %v", budget, err)
				}
				continue
			}
			data, err := RenderJSON(answer)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) > budget || len(RenderText(answer)) > budget {
				t.Fatalf("%.20q budget %d: JSON %d bytes, text %d", query, budget, len(data), len(RenderText(answer)))
			}
		}
	}
}

func TestRevisionIdentifiesRepoState(t *testing.T) {
	root := writeAskFixture(t)
	revision := func(query string) string {
		answer, err := Run(context.Background(), root, scanner.Filters{}, query, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(answer.Cards) == 0 {
			t.Fatalf("%q: %s", query, answer.Message)
		}
		return answer.Cards[0].Revision
	}
	before := revision("UseTheme")
	if got := revision("where is FetchJSON defined?"); got != before {
		t.Fatalf("revision depends on the query: %s vs %s", got, before)
	}
	if err := os.WriteFile(filepath.Join(root, "store/types.go"), []byte("package store\n\ntype SessionStore struct{ n int }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := revision("UseTheme"); got == before {
		t.Fatal("revision did not change with the code")
	}
}

func TestRunBoundsTheEchoedQuery(t *testing.T) {
	root := writeAskFixture(t)
	answer, err := Run(context.Background(), root, scanner.Filters{}, "UseTheme "+strings.Repeat("é", 1<<19), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Query) > maxEchoBytes || !utf8.ValidString(answer.Query) || !strings.HasPrefix(answer.Query, "UseTheme ") {
		t.Fatalf("echoed query is %d bytes", len(answer.Query))
	}
	if answer.Status != StatusMatch {
		t.Fatalf("status = %s", answer.Status)
	}
}

func TestRunBoundsTheEscapedEcho(t *testing.T) {
	root := writeAskFixture(t)
	for _, tail := range []string{`"\\<>&`, "\x01", "\xff", "é"} {
		answer, err := Run(context.Background(), root, scanner.Filters{}, "UseTheme "+strings.Repeat(tail, 2000), Options{JSON: true})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(answer.Query)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(data) - 2; answer.Status != StatusMatch || n > maxEchoBytes || n < maxEchoBytes-6 {
			t.Fatalf("%q: %s, echo takes %d bytes", tail, answer.Status, n)
		}
	}
}

func TestRunSearchesABoundedQuery(t *testing.T) {
	answer, err := Run(context.Background(), writeAskFixture(t), scanner.Filters{}, strings.Repeat("the ", 1100)+"UseTheme", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Status != StatusNoMatch {
		t.Fatalf("a name past %d bytes was searched: %+v", 4096, answer.Cards)
	}
}

func TestDedupPackageCardsShareLogicalID(t *testing.T) {
	hit := find.Hit{Path: "pkg/a.go", Package: "example.com/pkg", Score: 1.2, Importers: 3, Hub: true, Matched: []string{"Load"}}
	analysis := scanner.FileAnalysis{
		Path:      "pkg/a.go",
		Functions: []string{"Load", "Save", "Parse", "Validate", "Reset", "Extra"},
		Types:     []string{"Config"},
		Imports:   []string{"os"},
	}
	graph := &scanner.FileGraph{
		Importers: map[string][]string{"pkg/a.go": {"b/one.go", "b/two.go", "b/three.go", "b/four.go"}},
		Imports:   map[string][]string{"pkg/a.go": {"c/dep.go", "c/other.go"}},
	}
	first := buildCard(hit, analysis, graph, "rev")
	second := buildCard(hit, analysis, graph, "rev")
	if first.ID != second.ID || first.ID != "package:example.com/pkg" {
		t.Fatalf("ids = %q %q", first.ID, second.ID)
	}
	if len(first.Links) == 0 || !strings.Contains(first.Capsule, "symbols:") {
		t.Fatalf("card should include graph links and symbols: %+v", first)
	}
	if got := trimTokens(strings.Repeat("word ", 20), 5); len(strings.Fields(got)) != 5 {
		t.Fatalf("trimTokens = %q", got)
	}
	if got := uniqueStable([]string{"", "b", "a", "b"}); strings.Join(got, ",") != "a,b" {
		t.Fatalf("uniqueStable = %v", got)
	}
	var buf strings.Builder
	Render(&buf, Answer{Schema: Schema, Status: StatusMatch, Message: matchMessage(nil), Cards: []Card{first}, BudgetBytes: 900})
	if !strings.Contains(buf.String(), first.Paths[0]) {
		t.Fatalf("Render missing path:\n%s", buf.String())
	}
}

func writeAskFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.mod":                  "module fixture\n\ngo 1.24\n",
		"theme/use_theme.go":      "package theme\n\nfunc UseTheme() {}\nfunc SaveTheme() {}\n",
		"storage/preferences.go":  "package storage\n\nfunc LoadTheme() {}\nfunc PersistPreference() {}\n",
		"net/client.go":           "package net\n\nfunc FetchJSON() {}\nfunc Retry() {}\n",
		"theme/use_theme_test.go": "package theme\n\nfunc TestUseTheme() {}\n",
		"store/session.go": "package store\n\ntype Session struct{}\n\nfunc (s *Session) ExpireSession() {}\n" +
			"func WaitForState() {}\nfunc IsTheFileInCache() {}\nfunc newName() {}\nfunc RunTimeout() {}\nfunc modTime() {}\nfunc run() {}\n",
		"store/types.go":        "package store\n\ntype SessionStore struct{}\n",
		"store/home_test.go":    "package store\n\nfunc setHome() {}\nfunc TestWhatIsTheBestStateForAStart() {}\nfunc TestHowToWriteAFile() {}\n",
		"retry/policy.go":       "package retry\n\nfunc RetryBackoff() {}\nfunc A1() {}\nfunc B1() {}\nfunc C1() {}\nfunc D1() {}\nfunc E1() {}\n",
		"retry/backoff_test.go": "package retry\n\nfunc TestRetryBackoff() {}\nfunc TestBackoffRetry() {}\n",
		"invoice/parse.go":      "package invoice\n\nfunc ParseInvoiceTotal() {}\n",
		"invoice/total.go":      "package invoice\n\nfunc InvoiceTotal() {}\nfunc parseTotal() {}\n",
		"unrelated/math.go":     "package unrelated\n\nfunc Add(a, b int) int { return a + b }\n",
		"limits/limits.go": "package limits\n\nimport \"errors\"\n\nconst (\n\tMinPages, ceiling = 1, 2\n\tMaxPages = 9\n)\n\n" +
			"var (\n\tErrFull = errors.New(\"full\")\n)\n\ntype (\n\tQuota struct{ Pages int }\n)\n",
		"widget/widget.go": "package widget\n\ntype Widget struct{}\n",
		"widget/a.go":      "package widget\n\n/*\nthe type Widget is only described\n*/\nfunc draw() {\n\tconst Widget = 1\n}\n",
	})
	return root
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
