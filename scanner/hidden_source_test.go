package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/config"
)

func TestHiddenSourceNote(t *testing.T) {
	files := []string{"main.go", "a.mjs", "lib/b.mjs", "tool.py", "README.md", "data.json", "skipped/c.mjs"}
	cases := []struct {
		name, config string
		only         []string // of a flag; nil means the config's own
		want         string
	}{
		{"source outside the list is named, most files first", `{"only":["go"],"exclude":["skipped"]}`, nil, "Not scanned: 3 source files outside `only` in .codemap/config.json (2 .mjs, 1 .py)."},
		{"any language, not one special extension", `{"only":["mjs"],"exclude":["skipped"]}`, nil, "2 source files outside `only` in .codemap/config.json (1 .go, 1 .py)."},
		{"every source type listed", `{"only":["go","mjs","py"]}`, nil, ""},
		{"no list", `{"exclude":["skipped"]}`, nil, ""},
		{"an extension the project ignores on purpose", `{"only":["go","py"],"guidance":{"ignored_extensions":["mjs"]}}`, nil, ""},
		{"hints off", `{"only":["go"],"guidance":{"missing_extension_hints":false}}`, nil, ""},
		{"a flag chose the list", `{"only":["go"]}`, []string{"py"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for _, f := range append(files, ".codemap/config.json") {
				path := filepath.Join(root, f)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				body := "x\n"
				if f == ".codemap/config.json" {
					body = c.config
				}
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			filters := ConfiguredFilters(root)
			if c.only != nil {
				filters.Only = c.only
			}
			if len(config.Load(root).Only) == 0 && c.name != "no list" {
				t.Fatal("the test's config was not read")
			}
			got := HiddenSourceNote(context.Background(), root, filters)
			all, err := ScanFiles(context.Background(), root, NewGitIgnoreCache(root), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if in := HiddenSourceNoteIn(all, root, filters); in != got {
				t.Errorf("from a file list: %q, want %q", in, got)
			}
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
