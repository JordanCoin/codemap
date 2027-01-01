package cmd

import (
	"fmt"
	"strings"
	"testing"

	"codemap/scanner"
)

func TestUnlinkedLanguageIsNamed(t *testing.T) {
	graph := func(elixir, linked, js int) *scanner.FileGraph {
		fg := &scanner.FileGraph{KnownFiles: map[string]bool{}, Imports: map[string][]string{}, Importers: map[string][]string{}}
		for i := range elixir {
			path := fmt.Sprintf("lib/m%d.ex", i)
			fg.KnownFiles[path] = true
			if i < linked {
				fg.Imports[path] = []string{"lib/m0.ex"}
			}
		}
		for i := range js {
			path := fmt.Sprintf("js/m%d.js", i)
			fg.KnownFiles[path] = true
			fg.Imports[path] = []string{"js/m0.js"}
		}
		return fg
	}
	got := unlinkedLanguage(graph(100, 2, 40))
	if !strings.Contains(got, "only 2 of its 100 files") {
		t.Errorf("a hub list without the main language must say so: %q", got)
	}
	for name, fg := range map[string]*scanner.FileGraph{
		"well linked": graph(100, 60, 40), "a few files": graph(20, 0, 10), "a small share": graph(60, 0, 400),
	} {
		if got := unlinkedLanguage(fg); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
