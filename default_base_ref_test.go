package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/scanner"
)

func TestDefaultBaseRef(t *testing.T) {
	root := stateFixture(t)
	check := func(step, want string) {
		t.Helper()
		if got := scanner.DefaultBaseRef(context.Background(), root); got != want {
			t.Errorf("%s: %q, want %q", step, got, want)
		}
	}
	runGitMainTestCmd(t, root, "branch", "-M", "odd-name")
	check("nothing known", "main")
	runGitMainTestCmd(t, root, "branch", "master")
	check("local master", "master")
	runGitMainTestCmd(t, root, "update-ref", "refs/remotes/origin/dev", "HEAD")
	runGitMainTestCmd(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/dev")
	check("remote default", "origin/dev")
	runGitMainTestCmd(t, root, "branch", "main")
	check("main wins", "main")
}

// A repository on master or dev made these commands exit 1 unless the caller
// knew to pass --ref.
func TestDiffCommandsWorkWithoutAMainBranch(t *testing.T) {
	root := stateFixture(t)
	runGitMainTestCmd(t, root, "branch", "-M", "master")
	runGitMainTestCmd(t, root, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(root, "pkg", "pkg.go"), []byte("package pkg\n\nfunc X() {}\n\nfunc Y() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := homeEnv(t.TempDir())
	for _, args := range [][]string{{"--diff", "."}, {"blast-radius", "--text", "."}, {"handoff", "--no-save", "."}} {
		out, err := codemapIn(t, root, env, "", args...)
		if err != nil || !strings.Contains(out, "master") || !strings.Contains(out, "pkg.go") {
			t.Errorf("%q: %v\n%s", args, err, out)
		}
		if args[0] == "handoff" {
			continue // it reports working-tree changes even when the ref is unknown
		}
		bad := append([]string{args[0], "--ref", "main"}, args[1:]...)
		if out, err := codemapIn(t, root, env, "", bad...); err == nil {
			t.Errorf("%q: a named ref that does not exist was replaced\n%s", bad, out)
		}
	}
}
