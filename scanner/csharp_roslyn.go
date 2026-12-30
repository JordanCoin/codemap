package scanner

// Experiment: C# edges from Roslyn (helpers/csharp-roslyn) instead of name
// matching. Off unless CODEMAP_CSHARP_ROSLYN names the built helper DLL.
// To remove: delete this file, its test, the helper and the call in filegraph.go.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

const csharpRoslynNote = "intra-project edges resolved by Roslyn over source files alone; names that need a NuGet package or generated code to bind are missed"

// addCSharpRoslynEdges reports false, leaving fg untouched, when the helper is
// off or fails, so the caller falls back to name matching.
func addCSharpRoslynEdges(ctx context.Context, absRoot string, files []FileInfo, fg *FileGraph) bool {
	helper := os.Getenv("CODEMAP_CSHARP_ROSLYN")
	if helper == "" {
		return false
	}
	var sources strings.Builder
	for _, file := range files {
		if fileInfoLanguage(file) == "csharp" {
			sources.WriteString(keyPath(file.Path) + "\n")
		}
	}
	if sources.Len() == 0 {
		return false
	}
	cmd := exec.CommandContext(ctx, "dotnet", helper, absRoot)
	cmd.Stdin = strings.NewReader(sources.String())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		fmt.Fprintf(os.Stderr, "csharp: Roslyn helper %s failed (%v %s); used name matching\n", helper, err, first)
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		from, to, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if !ok || slices.Contains(fg.Imports[from], to) {
			continue
		}
		fg.Imports[from] = append(fg.Imports[from], to)
		fg.Importers[to] = append(fg.Importers[to], from)
	}
	return true
}

// noteCSharpRoslyn replaces the name-matching note with what actually ran.
func (c *GraphCoverage) noteCSharpRoslyn() {
	for i := range c.Sources {
		c.Sources[i].Detail = strings.Replace(c.Sources[i].Detail, csharpTypeReferenceNote, csharpRoslynNote, 1)
	}
	for i := range c.Notes {
		c.Notes[i] = strings.Replace(c.Notes[i], csharpTypeReferenceNote, csharpRoslynNote, 1)
	}
}
