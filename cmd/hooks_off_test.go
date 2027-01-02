package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHooksOffInConfigPrintNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for name, body := range map[string]string{
		"main.go":              "package main\n\nfunc main() {}\n",
		".codemap/config.json": `{"only":["go"],"hooks":{"off":["pre-compact","subagent-start","post-edit","session-start","session-stop"]}}`,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, hook := range []string{"pre-compact", "subagent-start", "post-edit", "session-start", "session-stop"} {
		if out := captureOutput(func() {
			if err := RunHookWithTimeout(hook, root, 20*time.Second); err != nil {
				t.Errorf("%s: %v", hook, err)
			}
		}); out != "" {
			t.Errorf("%s is off and printed %q", hook, out)
		}
	}
	// Codex reads empty output of this hook as an error.
	t.Setenv("CODEX", "1")
	if out := captureOutput(func() { _ = RunHook("post-edit", root) }); !strings.Contains(out, "continue") {
		t.Errorf("Codex post-edit printed %q, want its no-op answer", out)
	}
}
