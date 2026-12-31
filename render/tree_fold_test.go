package render

import (
	"bytes"
	"strings"
	"testing"

	"codemap/scanner"
)

func treeText(p scanner.Project) string {
	var buf bytes.Buffer
	Tree(&buf, p)
	return sgrPattern.ReplaceAllString(buf.String(), "")
}

func TestAlikeDirectoriesFoldToOneEntryNamingAll(t *testing.T) {
	p := scanner.Project{Root: "/tmp/p", Mode: "tree", LineCounts: map[string]int{}}
	add := func(path string) {
		p.Files = append(p.Files, scanner.FileInfo{Path: path, Size: 1000, Ext: ".py"})
		p.LineCounts[path] = 500
	}
	for _, lang := range []string{"af", "ar", "de", "fr", "pt_BR"} {
		add("locale/" + lang + "/LC_MESSAGES/django.py")
		add("locale/" + lang + "/formats.py")
	}
	add("locale/zz/formats.py") // another shape: keeps its own line
	add("locale/zz/other.py")

	out := treeText(p)
	for _, want := range []string{
		"5 directories, same file names in each: af, ar, de, fr, pt_BR (10 files, ",
		"zz/ (2 files",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "django.py"); n != 1 {
		t.Errorf("shared contents printed %d times, want once:\n%s", n, out)
	}
	if strings.Contains(out, "django.py 500L") {
		t.Errorf("one member's line count shown for all:\n%s", out)
	}

	// Three alike directories are not worth folding, and a diff never folds.
	three := p
	three.Files = p.Files[:6]
	if out := treeText(three); strings.Contains(out, "same file names") {
		t.Errorf("folded three directories:\n%s", out)
	}
	diff := p
	diff.DiffRef = "main"
	if out := treeText(diff); strings.Contains(out, "same file names") {
		t.Errorf("folded a diff:\n%s", out)
	}
}

func TestFoldingNeverHidesAHubOrUntrackedDirectory(t *testing.T) {
	p := scanner.Project{Root: "/tmp/p", Mode: "tree",
		Hubs:          []scanner.HubEntry{{Path: "m/b/index.ts", Files: []string{"m/b/index.ts"}, Importers: 9}},
		UntrackedDirs: map[string]bool{"m/c": true},
	}
	for _, d := range []string{"a", "b", "c", "d", "e", "f"} {
		for _, f := range []string{"index.ts", "types.ts"} {
			p.Files = append(p.Files, scanner.FileInfo{Path: "m/" + d + "/" + f, Ext: ".ts"})
		}
	}
	out := treeText(p)
	for _, want := range []string{"4 directories, same file names in each: a, d, e, f", "index.ts ←9", "c/ (untracked"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestLongAlikeListSaysHowManyNamesItLeavesOut(t *testing.T) {
	p := scanner.Project{Root: "/tmp/p", Mode: "tree"}
	for i := 0; i < 100; i++ {
		p.Files = append(p.Files, scanner.FileInfo{Path: "m/" + words(i) + "_component/x.ts", Ext: ".ts"})
	}
	// 14-byte names plus ", " fill 600 bytes at 37.
	if out := treeText(p); !strings.Contains(out, "100 directories") || !strings.Contains(out, ", +63 more (") {
		t.Errorf("unbounded or uncounted name list:\n%s", out)
	}
}
