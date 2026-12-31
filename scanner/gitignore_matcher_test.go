package scanner

import (
	"path/filepath"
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
