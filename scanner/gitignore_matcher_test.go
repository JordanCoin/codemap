package scanner

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDirectoriesWithoutIgnoreFilesShareTheParentMatcher(t *testing.T) {
	root := writeRepo(t, map[string]string{
		".gitignore":       "*.log\n",
		"a/b/c/x.log":      "",
		"keep/.gitignore":  "!*.log\n/only.txt\n",
		"keep/deep/x.log":  "",
		"keep/only.txt":    "",
		"other/deep/y.log": "",
	})
	cache := NewGitIgnoreCache(root)
	cache.EnsureDir(filepath.Join(root, "keep"))
	for path, want := range map[string]bool{
		"a/b/c/x.log": true, "other/deep/y.log": true, "a/b/c/x.go": false,
		"keep/deep/x.log": false, "keep/only.txt": true, "keep/deep/only.txt": false,
	} {
		if got := cache.ShouldIgnore(filepath.Join(root, filepath.FromSlash(path))); got != want {
			t.Errorf("ShouldIgnore(%s) = %v, want %v", path, got, want)
		}
	}
	if cache.matcherFor(filepath.Join(cache.root, "a", "b", "c")) != cache.matcherFor(cache.root) {
		t.Error("a directory with no ignore file compiled its own matcher")
	}
}

// git reads these characters literally; go-gitignore put them into a regular
// expression, where "*+" (git's own repo) and "*$" (pandas) matched every path.
func TestIgnorePatternsReadRegexpCharactersLiterally(t *testing.T) {
	files := []string{"main.c", "main.c+", "Foo$", "Foo$Inner.class", "a(1).txt", "a1.txt", "x{y}", "p|q", "^top", "top", "libstdc++/x.c", "libstdc/x.c", "b+", "b-"}
	if runtime.GOOS == "windows" {
		files = slices.DeleteFunc(files, func(name string) bool { return strings.Contains(name, "|") })
	}
	for _, pattern := range []string{"*+", "*$", "*$*.class", "a(1).txt", "x{y}", "p|q", "^top", "libstdc++/", "b[+-]", "b[+]", `Foo\$`, "# a+b", "main*\n!*+"} {
		contents := map[string]string{".gitignore": pattern + "\n"}
		for _, name := range files {
			contents[name] = ""
		}
		root := writeRepo(t, contents)
		if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		cache := NewGitIgnoreCache(root)
		for _, name := range files {
			want := exec.Command("git", "-C", root, "check-ignore", "-q", "--", name).Run() == nil
			if got := cache.ShouldIgnore(filepath.Join(root, filepath.FromSlash(name))); got != want {
				t.Errorf("pattern %q: ShouldIgnore(%s) = %v, git says %v", pattern, name, got, want)
			}
		}
	}
}
