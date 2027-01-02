package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Starting Roslyn costs seconds, so one command must try it only once. A file
// where the cache directory should be makes every try fail and print one line.
func TestRoslynRunsOncePerCommand(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("A.cs", "using System;\nclass A { void M() { } }\n")
	write("B.cs", "using System;\nclass B { void M() { } }\n")
	write("C.cs", "class C { B b; }\n")
	runGitMainTestCmd(t, root, "init", "-b", "main")
	runGitMainTestCmd(t, root, "add", ".")
	runGitMainTestCmd(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-m", "base")
	write("A.cs", "using System;\nclass A { B b; void M() { } }\n")
	write("B.cs", "using System;\nclass B { int x; void M() { } }\n")

	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, blocked)
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	for _, args := range [][]string{
		{"--deps", "."},
		{"--deps", "--diff", "."},
		{"blast-radius", "--ref", "main", "."},
		{"--file", "A.cs", "."},
	} {
		stdout, stderr, err := runCodemapIn(t, root, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
		if got := strings.Count(stderr, "used name matching"); got != 1 {
			t.Errorf("%v tried Roslyn %d times:\n%s", args, got, stderr)
		}
		if !strings.Contains(stdout, "A ───▶ B") && !strings.Contains(stdout, "-> B.cs") {
			t.Errorf("%v lost the edge between two changed files:\n%s", args, stdout)
		}
	}
}
