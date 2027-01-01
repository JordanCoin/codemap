package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codemap/cmd"
)

func TestParseInterspersed(t *testing.T) {
	for _, tc := range []struct {
		args []string
		pos  []string
		deps bool
		file string
	}{
		{args: []string{"--deps", "."}, pos: []string{"."}, deps: true},
		{args: []string{".", "--deps"}, pos: []string{"."}, deps: true},
		{args: []string{".", "--file", "a.go", "--deps"}, pos: []string{"."}, deps: true, file: "a.go"},
		{args: []string{"--", "--deps"}, pos: []string{"--deps"}},
		{args: []string{".", "--", "--deps", "x"}, pos: []string{".", "--deps", "x"}},
		{args: nil},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		deps, file := fs.Bool("deps", false, ""), fs.String("file", "", "")
		pos, err := cmd.ParseInterspersed(fs, tc.args)
		if err != nil || !slices.Equal(pos, tc.pos) || *deps != tc.deps || *file != tc.file {
			t.Errorf("%q: positionals %q deps %v file %q err %v", tc.args, pos, *deps, *file, err)
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if _, err := cmd.ParseInterspersed(fs, []string{".", "--nope"}); err == nil {
		t.Error("an unknown flag after the path was accepted")
	}
}

// `codemap . --importers f` used to print the tree and exit 0, which an agent
// reads as the answer to the question it asked.
func TestFlagsAfterThePathAreNotIgnored(t *testing.T) {
	root := stateFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := homeEnv(t.TempDir())
	for _, flags := range [][]string{{"--importers", "a.go"}, {"--json"}, {"--depth", "1"}} {
		before, err := codemapIn(t, root, env, "", append(slices.Clone(flags), ".")...)
		if err != nil {
			t.Fatalf("%q before the path: %v\n%s", flags, err, before)
		}
		after, err := codemapIn(t, root, env, "", append([]string{"."}, flags...)...)
		if err != nil || after != before {
			t.Errorf("%q after the path: %v\n%s\nwant\n%s", flags, err, after, before)
		}
	}
	for _, sub := range [][]string{{"context", "--for", "refactor a.go"}, {"handoff", "--latest"}} {
		before, err := codemapIn(t, root, env, "", append(slices.Clone(sub), ".")...)
		if err != nil {
			t.Fatalf("%q before the path: %v\n%s", sub, err, before)
		}
		after, err := codemapIn(t, root, env, "", append([]string{sub[0], "."}, sub[1:]...)...)
		if err != nil || stripGeneratedAt(after) != stripGeneratedAt(before) {
			t.Errorf("%q after the path: %v\n%s\nwant\n%s", sub, err, after, before)
		}
	}
	if out, err := codemapIn(t, root, env, "", ".", "--nope"); err == nil || !strings.Contains(out, "nope") {
		t.Errorf("unknown flag after the path: err %v\n%s", err, out)
	}
}

// stripGeneratedAt drops the timestamp and the byte count that includes it: a
// timestamp's fraction varies in length.
func stripGeneratedAt(out string) string {
	lines := slices.DeleteFunc(strings.Split(out, "\n"), func(l string) bool {
		return strings.Contains(l, "generated_at") || strings.Contains(l, "total_bytes")
	})
	return strings.Join(lines, "\n")
}
