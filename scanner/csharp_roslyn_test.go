package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCSharpRoslynFailureFallsBackToNames(t *testing.T) {
	if scanner, err := NewAstGrepScanner(); err != nil {
		t.Skip("ast-grep not available")
	} else {
		scanner.Close()
	}
	// A file where the cache directory should be makes the helper build fail.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, blocked)
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	graph, err := BuildFileGraph(context.Background(), "../testdata/symbol-imports-csharp", Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Importers["src/Shop.Domain/Money.cs"]) == 0 {
		t.Fatal("a failing helper left the C# graph empty")
	}
}
