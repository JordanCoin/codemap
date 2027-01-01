package scanner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSharedWalkMatchesASeparateOne(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.go", "b.py", "skip/c.go", "skip/deep/d.go", "lib/e.go", "lib/x_gen.go", "lib/skip/f.go", "ignored/g.go"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shared := ShareWalks(context.Background())
	for _, f := range []Filters{
		{}, {Only: []string{"go"}}, {Exclude: []string{"skip"}}, {Exclude: []string{"lib/skip", "*_gen.go"}, Only: []string{"go"}}, {Exclude: []string{"skip/deep"}},
		{MaxFiles: 2}, {MaxFiles: 1, Only: []string{"go"}}, {IncludeSymlinks: true},
	} {
		want, wantTotal, err := walkFiles(context.Background(), root, NewGitIgnoreCache(root), f)
		if err != nil {
			t.Fatal(err)
		}
		got, total, err := ScanFilesBounded(shared, root, NewGitIgnoreCache(root), f)
		if err != nil {
			t.Fatal(err)
		}
		if total != wantTotal || len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%+v:\n got %v (%d)\nwant %v (%d)", f, got, total, want, wantTotal)
		}
	}
	cancelled, cancel := context.WithCancel(shared)
	cancel()
	if _, _, err := ScanFilesBounded(cancelled, root, NewGitIgnoreCache(root), Filters{}); err == nil {
		t.Error("a cancelled caller must not get a remembered walk")
	}
}

func TestFunctionNames(t *testing.T) {
	for _, c := range []struct{ lang, text, want string }{
		{"ruby", "def create\n  authorize(Article)\nend", "create"},
		{"ruby", "def ok?\n  call(1)\nend", "ok?"},
		{"ruby", "def name=(v)\nend", "name="},
		{"ruby", "def self.build(a, b = foo(1))\nend", "build"},
		{"ruby", "def one = call(3)", "one"},
		{"typescript", "function pick<Args extends object>(a: Args) {}", "pick"},
		{"javascript", "load(x) {\n  // the function can be called (twice)\n}", "load"},
		{"python", "def get[T: Base](x):\n  pass", "get"},
		{"kotlin", "fun <T> whenDone(block: () -> T) {}", "whenDone"},
	} {
		if got := extractFunctionName(c.text, c.lang); got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.lang, c.text, got, c.want)
		}
	}
}
