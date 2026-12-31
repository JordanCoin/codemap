package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func commitAllMainTest(t *testing.T, root string) {
	t.Helper()
	runGitMainTestCmd(t, root, "add", "-A")
	runGitMainTestCmd(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "change")
}

// Deleting files is a change. Blast radius said "No files changed" for it.
func TestDeletionOnlyChangeIsReported(t *testing.T) {
	root := makeBlastRadiusGitRepo(t)
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "tag", "base")
	if err := os.Remove(filepath.Join(root, "internal", "worker", "worker.go")); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"--diff", "--ref", "base", root},
		{"blast-radius", "--ref", "base", root},
		{"blast-radius", "--text", "--ref", "base", root},
	} {
		out, stderr, err := runCodemapWithInput("", args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
		if !strings.Contains(out, "Deleted (1): internal/worker/worker.go") || strings.Contains(out, "No files changed") {
			t.Errorf("%v does not report the deletion:\n%s", args, out)
		}
	}
}

func TestJSONFlagAlwaysPrintsJSON(t *testing.T) {
	root := makeBlastRadiusHubRepo(t)
	commitAllMainTest(t, root)

	decode := func(args ...string) map[string]any {
		t.Helper()
		out, stderr, err := runCodemapWithInput("", args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%v did not print JSON: %v\n%s", args, err, out)
		}
		return doc
	}

	if files, ok := decode("--json", "--diff", "--ref", "HEAD", root)["files"].([]any); !ok || len(files) != 0 {
		t.Errorf("empty diff: files = %v, want []", files)
	}
	if got := decode("--json", "--file", "pkg/hub/hub.go", root)["importer_count"]; got != 3.0 {
		t.Errorf("--file importer_count = %v, want 3", got)
	}
	hubs, _ := decode("--json", "--hubs", root)["hubs"].([]any)
	if len(hubs) != 1 || hubs[0].(map[string]any)["path"] != "pkg/hub/hub.go" {
		t.Errorf("--hubs hubs = %v, want pkg/hub/hub.go", hubs)
	}
}

func TestUnusableArgumentsFailWithDirections(t *testing.T) {
	for want, args := range map[string][]string{
		"Did you mean 'codemap --deps'?":   {"deps"},
		"Did you mean 'codemap --help'?":   {"help"},
		"--importers needs a file path":    {"--importers", ""},
		"--file needs a file path":         {"--file", ""},
		"--depth must be 0 (unlimited)":    {"--depth", "-1"},
		`invalid git ref "--output=x.txt"`: {"--diff", "--ref", "--output=x.txt"},
	} {
		_, stderr, err := runCodemapWithInput("", args...)
		if err == nil || !strings.Contains(stderr, want) {
			t.Errorf("%q: err = %v, stderr = %q, want %q", args, err, stderr, want)
		}
	}
	if _, err := os.Stat("x.txt"); err == nil {
		t.Error("--ref wrote a file")
	}
}
