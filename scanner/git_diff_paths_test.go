package scanner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// diffPathsRepo commits a tree on main, then changes every file in a way the
// old line-based numstat parser lost.
func diffPathsRepo(t *testing.T) string {
	t.Helper()
	root := setupGitRepo(t)
	write := func(name, body string) {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("src/a/old.ts", "export const a = 1\nexport const b = 2\nexport const c = 3\n")
	write("src/日本.ts", "1\n")
	write("src/two  spaces.ts", "1\n")
	write("src/gone.ts", "gone\n")
	write("pkg/web/w.ts", "1\n")
	git("add", "-A")
	git("commit", "-m", "base")
	git("branch", "-M", "main")

	git("mv", "src/a/old.ts", "src/a/new.ts")
	write("src/日本.ts", "1\n2\n")
	write("src/two  spaces.ts", "1\n2\n")
	write("pkg/web/w.ts", "1\n2\n")
	git("rm", "-q", "src/gone.ts")
	git("add", "-A")
	write("src/ñew.ts", "untracked\n")
	return root
}

func TestGitDiffInfoKeepsEveryChangedPath(t *testing.T) {
	root := diffPathsRepo(t)
	info, err := GitDiffInfo(context.Background(), root, "main")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"src/a/new.ts": true, "src/日本.ts": true, "src/two  spaces.ts": true,
		"src/gone.ts": true, "pkg/web/w.ts": true, "src/ñew.ts": true,
	}
	if !reflect.DeepEqual(info.Changed, want) {
		t.Fatalf("changed = %v, want %v", info.Changed, want)
	}
	if got := info.Renamed["src/a/new.ts"]; got != "src/a/old.ts" {
		t.Fatalf("renamed from = %q, want src/a/old.ts", got)
	}
	if want := map[string]bool{"src/gone.ts": true}; !reflect.DeepEqual(info.Deleted, want) {
		t.Fatalf("deleted = %v, want %v", info.Deleted, want)
	}
	if got := info.Stats["src/日本.ts"]; got != (DiffStat{Added: 1}) {
		t.Fatalf("stats = %+v, want +1", got)
	}

	deleted, notScanned := info.Unlisted([]FileInfo{
		{Path: "src/a/new.ts"}, {Path: "src/日本.ts"}, {Path: "src/ñew.ts"}, {Path: "pkg/web/w.ts"},
	})
	if !reflect.DeepEqual(deleted, []string{"src/gone.ts"}) || !reflect.DeepEqual(notScanned, []string{"src/two  spaces.ts"}) {
		t.Fatalf("unlisted = %q, %q", deleted, notScanned)
	}
}

func TestGitDiffInfoFromSubdirectoryUsesItsPaths(t *testing.T) {
	root := filepath.Join(diffPathsRepo(t), "pkg", "web")
	info, err := GitDiffInfo(context.Background(), root, "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"w.ts": true}; !reflect.DeepEqual(info.Changed, want) || len(info.Deleted) != 0 {
		t.Fatalf("changed = %v (deleted %v), want %v", info.Changed, info.Deleted, want)
	}
}

// A ref arrives from agents over MCP. "--output=<file>" made git diff truncate
// that file while the tool answered "No files changed".
func TestGitDiffInfoRefIsNeverAnOption(t *testing.T) {
	root := diffPathsRepo(t)
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"--output=" + victim, "-R", ""} {
		if _, err := GitDiffInfo(context.Background(), root, ref); err == nil || !strings.Contains(err.Error(), "invalid git ref") {
			t.Errorf("ref %q: err = %v, want invalid git ref", ref, err)
		}
	}
	if data, _ := os.ReadFile(victim); string(data) != "precious" {
		t.Fatalf("victim file was overwritten: %q", data)
	}
	// A path is not a ref either: without "--" git diffs that path vs the index.
	if _, err := GitDiffInfo(context.Background(), root, "pkg/web/w.ts"); err == nil {
		t.Error("a file path was accepted as a ref")
	}
}

func TestAnalyzeImpactIgnoresSameNamedExternalModules(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/typing.py":   "X = 1\n",
		"app/real.py":     "from app.typing import X\n",
		"app/a.py":        "import typing\n",
		"app/b.py":        "from typing import Any\n",
	})
	got, err := AnalyzeImpact(context.Background(), root, []FileInfo{{Path: "app/typing.py"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []ImpactInfo{{File: "app/typing.py", UsedBy: 1}}; !reflect.DeepEqual(got.Impact, want) {
		t.Fatalf("impact = %+v, want %+v", got.Impact, want)
	}
	if got.CoverageStatus == "" {
		t.Fatal("impact has no coverage status")
	}
}

// Session start reads the graph back from the daemon's state, which drops the
// Go package list and the scanned files. The answer must not change.
func TestImpactFromCachedGraphMatchesAFreshBuild(t *testing.T) {
	root := writeRepo(t, map[string]string{
		"go.mod":        "module example.com/m\n\ngo 1.22\n",
		"lib/a.go":      "package lib\n",
		"lib/b.go":      "package lib\n",
		"one/one.go":    "package one\n",
		"cmd/main.go":   "package main\n\nimport (\n\t_ \"example.com/m/lib\"\n\t_ \"example.com/m/one\"\n)\n\nfunc main() {}\n",
		"app/typing.py": "X = 1\n",
		"app/real.py":   "from app.typing import X\n",
		"README.md":     "hi\n",
		"run.sh":        "echo hi\n",
	})
	ctx := context.Background()
	scanned, err := ScanFiles(ctx, root, NewGitIgnoreCache(root), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	built, err := BuildFileGraph(ctx, root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	cached := &FileGraph{Imports: built.Imports, Importers: built.Importers, Coverage: built.Coverage}
	changed := []FileInfo{{Path: "lib/a.go"}, {Path: "one/one.go"}, {Path: "app/typing.py"}, {Path: "README.md"}}
	want, err := AnalyzeImpact(ctx, root, changed)
	if err != nil {
		t.Fatal(err)
	}
	if len(want.Impact) != 3 {
		t.Fatalf("fresh impact = %+v, want the lib package and two files", want.Impact)
	}
	got, ok := ImpactFromCachedGraph(changed, scanned, cached)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("cached impact = %+v, %v\nwant %+v", got, ok, want)
	}
	if _, ok := ImpactFromCachedGraph([]FileInfo{{Path: "run.sh"}}, scanned, cached); ok {
		t.Error("a changed shell file was answered without its sources")
	}
	if _, ok := ImpactFromCachedGraph(changed, scanned, nil); ok {
		t.Error("answered without a graph")
	}
}
