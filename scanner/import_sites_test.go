package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func buildSitesGraph(t *testing.T, files map[string]string) *FileGraph {
	t.Helper()
	if !NewAstGrepAnalyzer().Available() {
		t.Skip("ast-grep not available")
	}
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	graph, err := BuildFileGraph(context.Background(), root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func TestEdgeSitesNameTheImportStatement(t *testing.T) {
	graph := buildSitesGraph(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"baseUrl":".","paths":{"@/*":["src/*"]}}}`,
		"src/app.ts": `// header
import { a } from '@/a'
import type { B } from './b'
export type { C } from './c'
import type D from './d'
import type from './e'
import {
  f,
} from './f'
const g = require('./g')
const h = () => import('./h')
`,
		"src/a.ts": "export const a = 1\n", "src/b.ts": "export type B = 1\n", "src/c.ts": "export type C = 1\n",
		"src/d.ts": "export default 1\n", "src/e.ts": "export default 1\n", "src/f.ts": "export const f = 1\n",
		"src/g.ts": "export const g = 1\n", "src/h.ts": "export const h = 1\n",
		// The same file imported for types and then for values runs code.
		"src/both.ts": "import type { A } from './a'\nimport { a } from './a'\n",
	})

	want := map[string]ImportSite{
		"src/a.ts": {"@/a", 2, false}, "src/b.ts": {"./b", 3, true}, "src/c.ts": {"./c", 4, true},
		"src/d.ts": {"./d", 5, true}, "src/e.ts": {"./e", 6, false}, "src/f.ts": {"./f", 7, false},
		"src/g.ts": {"./g", 10, false}, "src/h.ts": {"./h", 11, false},
	}
	got := graph.EdgeSites("src/app.ts")
	for target, site := range want {
		if got[target] != site {
			t.Errorf("%s: site = %+v, want %+v", target, got[target], site)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d sites, want %d: %+v", len(got), len(want), got)
	}
	if site := graph.EdgeSites("src/both.ts")["src/a.ts"]; site.TypeOnly || site.Line != 2 {
		t.Errorf("type and value import: site = %+v, want the value import on line 2", site)
	}
}

func TestEdgeSitesCoverGoPackagesAndPythonMembers(t *testing.T) {
	graph := buildSitesGraph(t, map[string]string{
		"go.mod":          "module example.com/m\n",
		"main.go":         "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/store\"\n)\n\nfunc main() { fmt.Println(store.A) }\n",
		"store/a.go":      "package store\n\nconst A = 1\n",
		"store/b.go":      "package store\n\nconst B = 1\n",
		"py/__init__.py":  "",
		"py/run.py":       "import os\n\nfrom . import helpers\n",
		"py/helpers.py":   "X = 1\n",
		"other/unused.go": "package other\n",
	})
	for _, target := range []string{"store/a.go", "store/b.go"} {
		if site := graph.EdgeSites("main.go")[target]; site.Line != 6 || site.Specifier != "example.com/m/store" {
			t.Errorf("%s: site = %+v, want line 6", target, site)
		}
	}
	if site := graph.EdgeSites("py/run.py")["py/helpers.py"]; site.Line != 3 {
		t.Errorf("python member: site = %+v, want line 3", site)
	}
}

func TestGoFallbackRecordsImportLines(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nimport \"fmt\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outcome, err := buildGoFallbackOutcome(context.Background(), root, []FileInfo{{Path: "main.go", Ext: ".go"}})
	if err != nil {
		t.Fatal(err)
	}
	if sites := outcome.Analyses[0].ImportSites; len(sites) != 1 || sites[0].Line != 3 {
		t.Errorf("sites = %+v, want fmt on line 3", sites)
	}
}
