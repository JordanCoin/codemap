package boundaries

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/analysis"
	"codemap/scanner"
)

func mustParse(t *testing.T, body string) *Config {
	t.Helper()
	cfg, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

const uiDB = `"layers":[{"name":"ui","paths":["ui/**"]},{"name":"db","paths":["db/**"]}]`

func TestPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		yes, no []string
	}{
		{"src/café/**", []string{"src/café/a.ts"}, []string{"src/cafe/a.ts"}},
		{"src/{é,ü}?.ts", []string{"src/üß.ts"}, []string{"src/ü.ts"}},
		{"electron/main/**", []string{"electron/main/a.ts", "electron/main/x/a.ts"}, []string{"electron/mainly/a.ts", "x/electron/main/a.ts"}},
		{"**/*.hot.*", []string{"a.hot.ts", "x/y/a.hot.ts"}, []string{"x/hot.ts", "x.hot.d/a"}},
		{"src/db", []string{"src/db", "src/db/a.ts"}, []string{"src/db.ts", "src/dba/a.ts"}},
		{"src/db/", []string{"src/db/a.ts"}, []string{"src/dba.ts"}},
		{"src/*/api.{ts,tsx}", []string{"src/x/api.ts", "src/x/api.tsx"}, []string{"src/x/y/api.ts", "src/x/api.tsxx"}},
		{"app/[id]/**", []string{"app/[id]/page.tsx"}, []string{"app/i/page.tsx"}},
		{"*", []string{"main.go"}, []string{"cmd/main.go"}},
	} {
		re, err := compilePattern(tc.pattern)
		if err != nil {
			t.Fatalf("%s: %v", tc.pattern, err)
		}
		for _, path := range tc.yes {
			if !re.MatchString(path) {
				t.Errorf("%s should match %s", tc.pattern, path)
			}
		}
		for _, path := range tc.no {
			if re.MatchString(path) {
				t.Errorf("%s should not match %s", tc.pattern, path)
			}
		}
	}
}

func TestParseRejectsConfigsThatWouldCheckNothing(t *testing.T) {
	for name, body := range map[string]string{
		"empty":          `{}`,
		"trailing":       `{` + uiDB + `,"forbid":[{"from":"ui","to":"db"}]} {}`,
		"typo in key":    `{` + uiDB + `,"forbid":[{"from":"ui","to":"db","transitve":true}]}`,
		"unknown layer":  `{` + uiDB + `,"forbid":[{"from":"ui","to":"dbx"}]}`,
		"self":           `{` + uiDB + `,"forbid":[{"from":"ui","to":"ui"}]}`,
		"no paths":       `{"layers":[{"name":"ui","paths":[]},{"name":"db","paths":["db"]}],"forbid":[{"from":"ui","to":"db"}]}`,
		"duplicate":      `{"layers":[{"name":"ui","paths":["a"]},{"name":"ui","paths":["b"]}],"forbid":[{"from":"ui","to":"ui"}]}`,
		"absolute path":  `{"layers":[{"name":"ui","paths":["/ui"]},{"name":"db","paths":["db"]}],"forbid":[{"from":"ui","to":"db"}]}`,
		"bad braces":     `{"layers":[{"name":"ui","paths":["{ui"]},{"name":"db","paths":["db"]}],"forbid":[{"from":"ui","to":"db"}]}`,
		"negation":       `{"layers":[{"name":"ui","paths":["!ui"]},{"name":"db","paths":["db"]}],"forbid":[{"from":"ui","to":"db"}]}`,
		"same id twice":  `{` + uiDB + `,"forbid":[{"from":"ui","to":"db"},{"from":"ui","to":"db","transitive":true}]}`,
		"symbol no id":   `{"forbid_symbols":[{"symbol":"useEffect","in":["src"]}]}`,
		"symbol nowhere": `{"forbid_symbols":[{"id":"x","symbol":"useEffect"}]}`,
		"no symbol":      `{"forbid_symbols":[{"id":"x","symbol":[],"in":["src"]}]}`,
		"a call":         `{"forbid_symbols":[{"id":"x","symbol":"useEffect()","in":["src"]}]}`,
		"a Go method":    `{"forbid_symbols":[{"id":"x","symbol":"(*DB).Exec","in":["src"]}]}`,
		"allow no why":   `{` + uiDB + `,"forbid":[{"from":"ui","to":"db"}],"allow":[{"from":"ui/a.ts","to":"db/**"}]}`,
		"allow no match": `{` + uiDB + `,"forbid":[{"from":"ui","to":"db"}],"allow":[{"from":"","to":"db/**","reason":"x"}]}`,
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestDirectAndTransitiveRules(t *testing.T) {
	graph := func() *scanner.FileGraph {
		return graphOf(nil, map[string][]string{
			"ui/page.ts":    {"ui/widget.ts"},
			"ui/widget.ts":  {"shared/ipc.ts"},
			"shared/ipc.ts": {"shared/deep.ts", "db/git.ts"},
			// A longer way to the same file must not win, and a cycle must end.
			"shared/deep.ts": {"shared/ipc.ts", "db/git.ts"},
		})
	}
	direct := Check(mustParse(t, `{`+uiDB+`,"forbid":[{"from":"ui","to":"db"}]}`), graph(), scanner.IsTestFile, nil)
	if direct.Status != StatusPass || direct.FilesChecked != 2 || direct.EdgesChecked != 2 {
		t.Errorf("direct rule: %+v, want pass: ui never imports db itself", direct)
	}

	got := Check(mustParse(t, `{`+uiDB+`,"forbid":[{"from":"ui","to":"db","transitive":true}]}`), graph(), scanner.IsTestFile, nil)
	// widget.ts leaves the layer; page.ts only imports widget.ts, and reporting
	// it too would count one mistake twice.
	if got.Status != StatusFail || len(got.Violations) != 1 {
		t.Fatalf("transitive rule: %+v, want one violation", got)
	}
	v := got.Violations[0]
	if v.Direct || v.From != "ui/widget.ts" || v.To != "db/git.ts" {
		t.Errorf("violation = %+v", v)
	}
	want := []Step{{"ui/widget.ts", 1}, {"shared/ipc.ts", 2}, {"db/git.ts", 0}}
	if len(v.Chain) != 3 || v.Chain[0] != want[0] || v.Chain[1] != want[1] || v.Chain[2] != want[2] {
		t.Errorf("chain = %+v, want %+v", v.Chain, want)
	}
}

func TestAllowTypeImportsTestsAndOverlap(t *testing.T) {
	graph := graphOf(nil, map[string][]string{
		"ui/a.ts": {"db/a.ts"}, "ui/b.ts": {"db/b.ts"}, "ui/c.test.ts": {"db/a.ts"}, "ui/d.hot.ts": {"ui/a.ts"},
	})
	graph.Sites["ui/b.ts"][0].TypeOnly = true

	all := Check(mustParse(t, `{`+uiDB+`,"forbid":[{"from":"ui","to":"db"}]}`), graph, scanner.IsTestFile, nil)
	if len(all.Violations) != 3 || !all.Violations[1].TypeOnly {
		t.Errorf("violations = %+v, want a, b (type-only) and the test", all.Violations)
	}
	none := Check(mustParse(t, `{`+uiDB+`,"ignore_tests":true,"forbid":[{"from":"ui","to":"db","ignore_type_imports":true}],
		"allow":[{"from":"ui/a.ts","to":"db/**","reason":"migration"},{"from":"ui/gone.ts","to":"db/**","reason":"old"}]}`), graph, scanner.IsTestFile, nil)
	if none.Status != StatusPass {
		t.Errorf("exempted: %+v", none.Violations)
	}
	if len(none.UnusedAllow) != 1 || !strings.Contains(none.UnusedAllow[0], "ui/gone.ts") {
		t.Errorf("unused allow = %v, want the gone.ts entry", none.UnusedAllow)
	}
	// .hot files are part of ui too, and may import hot files but not plain ui.
	overlap := Check(mustParse(t, `{"layers":[{"name":"hot","paths":["**/*.hot.ts"]},{"name":"ui","paths":["ui/**"]}],"forbid":[{"from":"hot","to":"ui"}]}`), graph, scanner.IsTestFile, nil)
	if len(overlap.Violations) != 1 || overlap.Violations[0].To != "ui/a.ts" {
		t.Errorf("overlap = %+v", overlap.Violations)
	}
}

func TestUnansweredRulesNeverPass(t *testing.T) {
	rule := `{` + uiDB + `,"forbid":[{"from":"ui","to":"db"}]}`
	clean := map[string][]string{"ui/a.ts": {"shared/a.ts"}, "db/a.ts": {"shared/a.ts"}}

	if got := Check(mustParse(t, rule), graphOf(nil, map[string][]string{"ui/a.ts": {"ui/b.ts"}}), scanner.IsTestFile, nil); got.Status != StatusUnknown || len(got.Unevaluated) != 1 {
		t.Errorf("empty layer: %+v, want unknown", got)
	}

	// An unresolved import matters only in a file the rule reads.
	source := analysis.Source{Name: "typescript-unresolved-imports", Status: analysis.SourceMixed, Detail: "x", Languages: []string{"typescript"}}
	for file, want := range map[string]Status{"ui/a.ts": StatusUnknown, "shared/a.ts": StatusPass} {
		graph := graphOf(nil, clean)
		graph.Coverage.AddSource(analysis.Source{Name: "ast-grep", Status: analysis.SourceAuthoritative})
		graph.Coverage.AddSource(source)
		graph.Coverage.Issues = []analysis.Issue{{Code: "unresolved-import", Path: file, Message: "import ./x resolved to no file"}}
		if got := Check(mustParse(t, rule), graph, scanner.IsTestFile, nil); got.Status != want {
			t.Errorf("unresolved import in %s: status = %s (%v), want %s", file, got.Status, got.Gaps, want)
		}
	}
	// A transitive rule reads shared/a.ts as well.
	graph := graphOf(nil, clean)
	graph.Coverage.Issues = []analysis.Issue{{Code: "unresolved-import", Path: "shared/a.ts", Message: "m"}}
	if got := Check(mustParse(t, strings.Replace(rule, `"to":"db"}`, `"to":"db","transitive":true}`, 1)), graph, scanner.IsTestFile, nil); got.Status != StatusUnknown {
		t.Errorf("transitive rule with a gap in the middle: %s, want unknown", got.Status)
	}

	graph = graphOf(nil, clean)
	graph.Coverage.AddSource(analysis.Source{Name: "ast-grep", Status: analysis.SourceFailed, Detail: "boom"})
	if got := Check(mustParse(t, rule), graph, scanner.IsTestFile, nil); got.Coverage != analysis.CoverageUnavailable || got.Status != StatusUnknown {
		t.Errorf("failed scan: %+v", got)
	}
}

func TestGoModulesTheGraphCannotResolveAreGaps(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("other/go.mod", "// comment\nmodule example.com/elsewhere\n")
	graph := graphOf([]string{"main.go", "other/go.mod", "testdata/x/go.mod"}, nil)
	graph.Root = root
	imports := func(specifier string, targets ...string) {
		graph.Sites["main.go"] = []scanner.ResolvedImport{{ImportSite: scanner.ImportSite{Specifier: specifier, Line: 3}, Targets: targets}}
	}
	needed := map[string]bool{"main.go": true}
	for _, tc := range []struct {
		module, specifier string
		targets           []string
		want              string
	}{
		{"example.com/m", "example.com/elsewhere/pkg", nil, "main.go:3 -> example.com/elsewhere/pkg"},
		{"example.com/m", "example.com/elsewhereish", nil, ""},
		{"example.com/m", "example.com/m/gone", nil, "main.go:3"},
		{"example.com/m", "example.com/m/store", []string{"store/a.go"}, ""},
		{"example.com/m", "fmt", nil, ""},
		{"", "example.com/elsewhere", nil, "main.go:3"},
	} {
		graph.Module = tc.module
		imports(tc.specifier, tc.targets...)
		if got := strings.Join(goModuleGaps(graph, needed), ""); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("module %q importing %s: gap = %q, want %q", tc.module, tc.specifier, got, tc.want)
		}
	}
	if gaps := goModuleGaps(graphOf([]string{"main.go"}, nil), needed); len(gaps) != 1 {
		t.Errorf("no go.mod at all: gaps = %v", gaps)
	}
}
