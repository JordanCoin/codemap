package boundaries

import (
	"strings"
	"testing"

	"codemap/scanner"
)

// graphOf builds a graph from "from -> to" edges; every named file is known.
func graphOf(files []string, edges map[string][]string) *scanner.FileGraph {
	fg := &scanner.FileGraph{Imports: edges, KnownFiles: map[string]bool{}, Sites: map[string][]scanner.ResolvedImport{}}
	for _, file := range files {
		fg.KnownFiles[file] = true
	}
	for from, targets := range edges {
		fg.KnownFiles[from] = true
		for i, to := range targets {
			fg.KnownFiles[to] = true
			fg.Sites[from] = append(fg.Sites[from], scanner.ResolvedImport{ImportSite: scanner.ImportSite{Specifier: to, Line: i + 1}, Targets: []string{to}})
		}
	}
	return fg
}

func layerNames(observed Observed, kind string) string {
	var names []string
	for _, layer := range observed.Layers {
		if layer.Kind == kind {
			names = append(names, layer.Name)
		}
	}
	return strings.Join(names, " ")
}

func TestObserveSplitsContainersOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{"top level", []string{"cmd/a.go", "cmd/sub/b.go", "scanner/a.go", "scanner/b.go", "scanner/c.go", "main.go"}, "scanner cmd (root)"},
		{"src holds the layers", []string{"src/ui/a.ts", "src/ui/b.ts", "src/db/a.ts", "src/main.ts"}, "src/ui src/* src/db"},
		{"single-child chain", []string{"src/main/java/com/acme/web/A.java", "src/main/java/com/acme/db/B.java"}, "src/main/java/com/acme/db src/main/java/com/acme/web"},
		{"leaf keeps its own name", []string{"src/repo/[id]/page.tsx", "src/lib/a.ts", "src/lib/b.ts", "src/lib/c.ts"}, "src/lib src/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := layerNames(Observe(graphOf(tc.files, nil), scanner.IsTestFile), "directory"); got != tc.want {
				t.Errorf("layers = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestObserveCountsBothDirectionsAndRoles(t *testing.T) {
	observed := Observe(graphOf(
		[]string{"src/x.d.ts", "src/once.odd.ts", "README.md"},
		map[string][]string{
			"server/a.server.ts": {"client/b.client.ts"},
			"client/b.client.ts": {"server/a.server.ts", "server/c.server.ts"},
			"client/d.client.ts": {"server/a.server.ts"},
			"client/d.test.ts":   {"server/a.server.ts"},
		}), scanner.IsTestFile)
	if observed.TestFiles != 1 || observed.SourceFiles != 6 {
		t.Errorf("counts = %d source, %d test", observed.SourceFiles, observed.TestFiles)
	}
	if got := layerNames(observed, "role"); got != ".client .server" {
		t.Errorf("roles = %q: .d is not a role and one file is not a convention", got)
	}
	first := observed.Crossings[0]
	if first.From != "client" || first.To != "server" || first.Imports != 3 || first.Reverse != 1 || first.Example != (Step{"client/b.client.ts", 1}) {
		t.Errorf("first crossing = %+v", first)
	}
}
