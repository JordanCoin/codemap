package render

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"codemap/scanner"
)

func fitProject(paths ...string) scanner.Project {
	p := scanner.Project{Root: "/tmp/p", Mode: "tree", Hubs: []scanner.HubEntry{{Path: "a/hub.go", Files: []string{"a/hub.go"}, Importers: 9}}}
	for _, path := range paths {
		p.Files = append(p.Files, scanner.FileInfo{Path: path, Ext: ".go"})
	}
	return p
}

func words(n int) string { // letters only, so sibling runs do not collapse
	return strings.Map(func(r rune) rune { return 'a' + (r - '0') }, fmt.Sprintf("%04d", n))
}

func TestTreeWithinKeepsATreeThatFits(t *testing.T) {
	p := fitProject("a/b/c.go", "a/hub.go")
	var want, got bytes.Buffer
	Tree(&want, p)
	TreeWithin(&got, p, want.Len())
	if got.String() != want.String() {
		t.Fatalf("a fitting tree changed:\n%s", got.String())
	}
}

func TestTreeWithinTakesTheDeepestDepthThatFits(t *testing.T) {
	paths := []string{"a/hub.go", "a/b/mid.go"}
	for i := 0; i < 400; i++ {
		paths = append(paths, "a/b/c/"+words(i)+"_deep.go")
	}
	const limit = 2000
	for _, configured := range []int{0, 4} { // unlimited, and a config depth
		p := fitProject(paths...)
		p.Depth = configured
		var buf bytes.Buffer
		TreeWithin(&buf, p, limit)
		out := buf.String()
		for _, want := range []string{"mid.go", "Tree cut below depth 3 to stay under 2000 bytes", "--depth 0", "codemap --importers a/hub.go"} {
			if !strings.Contains(out, want) {
				t.Errorf("depth %d: missing %q in:\n%s", configured, want, out)
			}
		}
		if strings.Contains(out, "_deep.go") {
			t.Errorf("depth %d: too-deep files printed", configured)
		}
	}
}

// Depth cannot shrink a flat directory, and the hubs must survive the cut.
func TestTreeWithinCutsAFlatDirectoryButKeepsHubs(t *testing.T) {
	var paths []string
	for i := 0; i < 1500; i++ {
		paths = append(paths, words(i)+"_file.go")
	}
	var buf bytes.Buffer
	TreeWithin(&buf, fitProject(paths...), 3000)
	out := buf.String()
	body, note, ok := strings.Cut(out, "Tree cut below depth 1 and ")
	if !ok || !strings.Contains(note, "more lines to stay under 3000 bytes") {
		t.Fatalf("no cut note in:\n%s", out)
	}
	if visibleLen(body) > 3000 || !strings.Contains(body, "aaaa_file.go") || !strings.Contains(body, "←9  a/hub.go") {
		t.Fatalf("%d bytes, or files/hubs missing:\n%s", visibleLen(body), body)
	}
}
