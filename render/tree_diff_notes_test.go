package render

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"codemap/scanner"
)

func TestDiffTreeNamesFilesItCannotList(t *testing.T) {
	var many []string
	for i := 0; i < 12; i++ {
		many = append(many, fmt.Sprintf("docs/%02d.md", i))
	}
	var buf bytes.Buffer
	Tree(&buf, scanner.Project{
		Root: "/tmp/p", Mode: "tree", DiffRef: "main",
		Files:             []scanner.FileInfo{{Path: "a.go", Ext: ".go", RenamedFrom: "old.go"}},
		Deleted:           many,
		ChangedNotScanned: []string{"secret/x.md"},
		CoverageStatus:    "partial", CoverageNotes: []string{"why"},
	})
	for _, want := range []string{
		"Renamed (1): old.go -> a.go\n",
		"Deleted (12): docs/00.md, ",
		"Not shown: 1 changed, ignored or left out by only/exclude (git diff --stat main)\n",
		"docs/09.md +2 more (git diff --stat main)\n",
		"Impact coverage: partial — why\n",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in:\n%s", want, buf.String())
		}
	}
	if strings.Contains(buf.String(), "secret") {
		t.Errorf("a configured-out path was named:\n%s", buf.String())
	}
}

// session-start prints the tree into the agent's context, so a file name must
// not be able to add a line of its own to it.
func TestTreeEscapesControlCharactersInFileNames(t *testing.T) {
	files := []scanner.FileInfo{
		{Path: "src/a\nInjected line.ts", Ext: ".ts"},
		{Path: "src/\x1b[31mred\u202e.ts", Ext: ".ts"},
		{Path: "src/日本 ok.ts", Ext: ".ts"},
	}
	var buf bytes.Buffer
	Tree(&buf, scanner.Project{
		Root: "/tmp/p", Mode: "tree", Files: files,
		Hubs: []scanner.HubEntry{{Path: files[0].Path, Files: []string{files[0].Path}, Importers: 7}},
	})
	out := buf.String()
	for _, bad := range []string{"\nInjected", "\x1b[31mred", "\u202e"} {
		if strings.Contains(out, bad) {
			t.Errorf("raw %q reached the output:\n%q", bad, out)
		}
	}
	for _, want := range []string{`a\nInjected line.ts ←7`, `←7  src/a\nInjected line.ts`, `\x1b[31mred\u202e.ts`, "日本 ok.ts"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%q", want, out)
		}
	}
	if files[0].Path != "src/a\nInjected line.ts" {
		t.Error("Tree rewrote the caller's paths")
	}
}
