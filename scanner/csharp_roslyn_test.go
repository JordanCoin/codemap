package scanner

import (
	"context"
	"testing"
)

func TestCSharpRoslynFailureFallsBackToNames(t *testing.T) {
	t.Setenv("CODEMAP_CSHARP_ROSLYN", "no-such-helper.dll")
	graph, err := BuildFileGraph(context.Background(), "../testdata/symbol-imports-csharp", Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Importers["src/Shop.Domain/Money.cs"]) == 0 {
		t.Fatal("a failing helper left the C# graph empty")
	}
}
