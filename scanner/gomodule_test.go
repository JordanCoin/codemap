package scanner

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"codemap/analysis"
)

func goFile(pkg string, imports ...string) string {
	body := "package " + pkg + "\n"
	for _, imp := range imports {
		body += "import _ \"" + imp + "\"\n"
	}
	return body
}

// A go.mod below the root used to resolve nothing, and every Go file then read
// "No files import X" with complete coverage (#335).
func TestGoModulesBelowTheRoot(t *testing.T) {
	for name, tc := range map[string]struct {
		files     map[string]string
		importers map[string][]string
	}{
		"only module is nested": {
			files: map[string]string{
				"server/go.mod":      "module example.com/app/server\n",
				"server/cmd/main.go": goFile("main", "example.com/app/server/lib", "fmt"),
				"server/lib/lib.go":  goFile("lib"),
			},
			importers: map[string][]string{"server/lib/lib.go": {"server/cmd/main.go"}},
		},
		"module path does not end in its directory": {
			files: map[string]string{
				"server/go.mod":     "module example.com/app // comment\n",
				"server/main.go":    goFile("main", "example.com/app/lib"),
				"server/lib/lib.go": goFile("lib"),
				"server/root.go":    goFile("main"),
				"server/lib/use.go": goFile("lib", "example.com/app"),
			},
			importers: map[string][]string{
				"server/lib/lib.go": {"server/main.go"},
				"server/root.go":    {"server/lib/use.go"},
			},
		},
		"two modules in a workspace, no root module": {
			files: map[string]string{
				"go.work":      "go 1.24\nuse (\n\t./a\n\t./b\n)\n",
				"a/go.mod":     "module example.com/a\n",
				"a/main.go":    goFile("main", "example.com/b/lib"),
				"b/go.mod":     "module \"example.com/b\"\n",
				"b/lib/lib.go": goFile("lib"),
			},
			importers: map[string][]string{"b/lib/lib.go": {"a/main.go"}},
		},
		"root module and a nested one import each other": {
			files: map[string]string{
				"go.mod":             "module example.com/app\n",
				"main.go":            goFile("main", "example.com/app/api/v1", "example.com/tools/gen"),
				"core/core.go":       goFile("core"),
				"api/go.mod":         "module example.com/app/api\n",
				"api/v1/types.go":    goFile("v1", "example.com/app/core"),
				"tools/go.mod":       "module example.com/tools\n",
				"tools/gen/gen.go":   goFile("gen"),
				"tools/gen/extra.go": goFile("gen"),
			},
			importers: map[string][]string{
				"api/v1/types.go":    {"main.go"},
				"core/core.go":       {"api/v1/types.go"},
				"tools/gen/gen.go":   {"main.go"},
				"tools/gen/extra.go": {"main.go"},
			},
		},
		// The root module's path plus the directory is not the import path of
		// a package that a nested go.mod renamed.
		"nested module is not part of its parent": {
			files: map[string]string{
				"go.mod":         "module example.com/app\n",
				"main.go":        goFile("main", "example.com/app/sub/lib"),
				"sub/go.mod":     "module example.com/other\n",
				"sub/lib/lib.go": goFile("lib"),
			},
			importers: map[string][]string{"sub/lib/lib.go": nil},
		},
		"same module path twice stays inside each": {
			files: map[string]string{
				"one/go.mod":     "module example\n",
				"one/main.go":    goFile("main", "example/lib"),
				"one/lib/lib.go": goFile("lib"),
				"two/go.mod":     "module example\n",
				"two/main.go":    goFile("main", "example/lib"),
				"two/lib/lib.go": goFile("lib"),
			},
			importers: map[string][]string{
				"one/lib/lib.go": {"one/main.go"},
				"two/lib/lib.go": {"two/main.go"},
			},
		},
		"standard library layout": {
			files: map[string]string{
				"src/go.mod":                "module std\n",
				"src/fmt/print.go":          goFile("fmt", "io"),
				"src/io/io.go":              goFile("io"),
				"src/cmd/go.mod":            "module cmd\n",
				"src/cmd/go/main.go":        goFile("main", "fmt", "cmd/internal/obj"),
				"src/cmd/internal/obj/o.go": goFile("obj"),
			},
			importers: map[string][]string{
				"src/io/io.go":              {"src/fmt/print.go"},
				"src/fmt/print.go":          {"src/cmd/go/main.go"},
				"src/cmd/internal/obj/o.go": {"src/cmd/go/main.go"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			graph := evidenceGraph(t, tc.files)
			for file, want := range tc.importers {
				if got := graph.Importers[file]; !reflect.DeepEqual(got, want) {
					t.Errorf("importers of %s = %v, want %v", file, got, want)
				}
				if got := graph.FileCoverage(file).EffectiveStatus(); got != analysis.CoverageComplete {
					t.Errorf("coverage of %s = %s, want complete", file, got)
				}
			}
		})
	}
}

// Filters may drop go.mod from the inventory; the module must still be found.
func TestGoModuleBelowTheRootWithOnlyFilter(t *testing.T) {
	root := evidenceGraph(t, map[string]string{
		"server/go.mod":     "module example.com/app\n",
		"server/main.go":    goFile("main", "example.com/app/lib"),
		"server/lib/lib.go": goFile("lib"),
	}).Root
	graph, err := BuildFileGraph(context.Background(), root, Filters{Only: []string{"go"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := graph.Importers["server/lib/lib.go"]; !slices.Equal(got, []string{"server/main.go"}) {
		t.Errorf("importers = %v, want server/main.go", got)
	}
}

func TestGoPackageNamesTheNestedModule(t *testing.T) {
	graph := evidenceGraph(t, map[string]string{
		"one/go.mod":     "module example\n",
		"one/lib/a.go":   goFile("lib"),
		"one/lib/b.go":   goFile("lib"),
		"two/go.mod":     "module example\n",
		"two/lib/lib.go": goFile("lib"),
		"loose/x.go":     goFile("loose"),
	})
	pkg, files, ok := graph.GoPackage("one/lib/a.go")
	slices.Sort(files)
	if !ok || pkg != "example/lib" || !slices.Equal(files, []string{"one/lib/a.go", "one/lib/b.go"}) {
		t.Errorf("GoPackage = %q, %v, %v; want example/lib with the two files of one/lib", pkg, files, ok)
	}
	if pkg, _, ok := graph.GoPackage("loose/x.go"); ok {
		t.Errorf("GoPackage of a file outside every module = %q, want none", pkg)
	}
}

// Without a go.mod nothing says which directory an import path means, so an
// import that may name one here is a missing edge, not proof of no importers.
func TestGoFilesOutsideAModule(t *testing.T) {
	missing := "may name packages here and have no edge (files: 1, first: cmd/main.go -> github.com/acme/app/lib)"
	for name, tc := range map[string]struct {
		files map[string]string
		want  analysis.CoverageStatus
	}{
		"GOPATH checkout": {map[string]string{
			"cmd/main.go": goFile("main", "fmt", "github.com/acme/app/lib"), "lib/lib.go": goFile("lib"),
		}, analysis.CoveragePartial},
		"imports only the standard library": {map[string]string{
			"cmd/main.go": goFile("main", "fmt", "os"), "lib/lib.go": goFile("lib"),
		}, analysis.CoverageComplete},
		"imports a third party that is not here": {map[string]string{
			"cmd/main.go": goFile("main", "github.com/spf13/cobra"), "lib/lib.go": goFile("lib"),
		}, analysis.CoverageComplete},
	} {
		t.Run(name, func(t *testing.T) {
			fragment := ""
			if tc.want == analysis.CoveragePartial {
				fragment = missing
			}
			assertFileCoverage(t, evidenceGraph(t, tc.files), "lib/lib.go", tc.want, fragment)
		})
	}
}
