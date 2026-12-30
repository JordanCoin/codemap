package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/limits"
)

func TestTreeIsCappedUnlessDepthIsNamed(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 700; i++ {
		// A name of its own in each directory, so none folds into its siblings.
		dir := fmt.Sprintf("src/pkg/module_with_a_long_name_%03d/", i)
		write(fmt.Sprintf("%sfirst%d.md", dir, i), "x\n")
		write(dir+"second.md", "x\n")
	}
	write(".codemap/config.json", `{"depth": 3}`)

	run := func(args ...string) string {
		t.Helper()
		out, stderr, err := runCodemapWithInput("", append(args, root)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
		return out
	}
	capped := run()
	if !strings.Contains(capped, "Tree cut to stay under") || len(capped) > limits.MaxTreeOutputBytes+1000 {
		t.Fatalf("default tree is %d bytes and not marked as cut", len(capped))
	}
	for _, args := range [][]string{{"--depth", "0"}, {"-d", "9"}} {
		if out := run(args...); strings.Contains(out, "Tree cut to") || strings.Count(out, "second.md") != 700 {
			t.Errorf("%v did not print the whole tree (%d bytes)", args, len(out))
		}
	}
}
