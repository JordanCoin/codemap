package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAskSubcommandMatchAndNoMatch(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":             "module fixture\n\ngo 1.24\n",
		"theme/use_theme.go": "package theme\n\nfunc UseTheme() {}\nfunc SaveTheme() {}\n",
		"net/client.go":      "package net\n\nfunc FetchJSON() {}\n",
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out := captureMainOutput(func() {
		if code := runAskSubcommand([]string{"UseTheme", "SaveTheme"}, root); code != 0 {
			t.Fatalf("ask exit = %d", code)
		}
	})
	if !strings.Contains(out, "EXPERIMENTAL") || !strings.Contains(out, "MATCH") {
		t.Fatalf("output =\n%s", out)
	}

	out = captureMainOutput(func() {
		if code := runAskSubcommand([]string{"quantum", "flux", "capacitor", "zucchini"}, root); code != 0 {
			t.Fatalf("ask exit = %d", code)
		}
	})
	if !strings.Contains(out, "NO_MATCH") {
		t.Fatalf("output =\n%s", out)
	}
}

func TestAskSubcommandRequiresQuery(t *testing.T) {
	out := captureMainOutput(func() {
		if code := runAskSubcommand(nil, t.TempDir()); code != 2 {
			t.Fatalf("exit = %d, want 2", code)
		}
	})
	if !strings.Contains(out, "needs a question") {
		t.Fatalf("output =\n%s", out)
	}
}

func TestAskSubcommandJSONAndValidation(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":             "module fixture\n\ngo 1.24\n",
		"theme/use_theme.go": "package theme\n\nfunc UseTheme() {}\nfunc SaveTheme() {}\n",
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out := captureMainOutput(func() {
		if code := runAskSubcommand([]string{"--json", "--budget", "800", "UseTheme", "SaveTheme"}, root); code != 0 {
			t.Fatalf("ask exit = %d", code)
		}
	})
	if !strings.Contains(out, `"status"`) || !strings.Contains(out, "MATCH") {
		t.Fatalf("json output =\n%s", out)
	}
	for _, args := range [][]string{{"--budget", "500", "UseTheme"}, {"--json", "--budget", "500", "UseTheme"}} {
		stdout, _ := captureMainStreams(t, func() {
			if code := runAskSubcommand(args, root); code != 0 {
				t.Errorf("%v exit = %d", args, code)
			}
		})
		if len(stdout) == 0 || len(stdout) > 500 {
			t.Fatalf("%v printed %d bytes, want 1 to 500", args, len(stdout))
		}
	}
	for budget := 400; budget <= 800; budget += 20 {
		stdout, _ := captureMainStreams(t, func() {
			if code := runAskSubcommand([]string{"--json", "--budget", strconv.Itoa(budget), "UseTheme"}, root); code != 0 {
				t.Errorf("budget %d exit = %d", budget, code)
			}
		})
		if len(stdout) == 0 || len(stdout) > budget {
			t.Fatalf("--json --budget %d printed %d bytes", budget, len(stdout))
		}
	}
	out = captureMainOutput(func() {
		if code := runAskSubcommand([]string{"--limit", "0", "UseTheme"}, root); code != 2 {
			t.Fatalf("limit exit = %d", code)
		}
	})
	if !strings.Contains(out, "--limit") {
		t.Fatalf("limit error =\n%s", out)
	}
	out = captureMainOutput(func() {
		if code := runAskSubcommand([]string{"--budget", "0", "UseTheme"}, root); code != 2 {
			t.Fatalf("budget exit = %d", code)
		}
	})
	if !strings.Contains(out, "--budget") {
		t.Fatalf("budget error =\n%s", out)
	}
	out = captureMainOutput(func() {
		if code := runAskSubcommand([]string{"--help"}, root); code != 0 {
			t.Fatalf("help exit = %d", code)
		}
	})
	if !strings.Contains(out, "EXPERIMENTAL") {
		t.Fatalf("help =\n%s", out)
	}
}
