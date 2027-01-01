package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRunDoctorUsesNearestGitRootFromNestedDirectory(t *testing.T) {
	// Doctor prints canonical paths; a Windows TEMP can be an 8.3 alias.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	setupCode := RunSetup([]string{"--agent", "claude"}, root)
	if setupCode != 0 {
		t.Fatalf("RunSetup() exit code = %d, want 0", setupCode)
	}

	prevLookPath := doctorLookPath
	prevVersionProbe := doctorVersionProbe
	prevMCPProbe := doctorMCPProbe
	doctorLookPath = func(name string) (string, error) {
		if name == "codex" {
			t.Fatal("Claude-only diagnostics should not probe Codex")
		}
		return filepath.Join("/tmp", name), nil
	}
	doctorVersionProbe = func(launch doctorManagedLaunch) error { return nil }
	doctorMCPProbe = func(launch doctorManagedLaunch) error { return nil }
	t.Cleanup(func() {
		doctorLookPath = prevLookPath
		doctorVersionProbe = prevVersionProbe
		doctorMCPProbe = prevMCPProbe
	})

	nested := filepath.Join(root, "pkg", "feature")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	var code int
	out := captureOutput(func() {
		code = RunDoctor([]string{"--agent", "claude"}, nested)
	})
	if code != 0 {
		t.Fatalf("RunDoctor() exit code = %d, want 0 with output:\n%s", code, out)
	}

	rootConfig := filepath.Join(root, ".codemap", "config.json")
	nestedConfig := filepath.Join(nested, ".codemap", "config.json")
	if !strings.Contains(out, rootConfig) {
		t.Fatalf("expected doctor output to validate root config %q, got:\n%s", rootConfig, out)
	}
	if strings.Contains(out, nestedConfig) {
		t.Fatalf("expected doctor output to avoid nested config path %q, got:\n%s", nestedConfig, out)
	}
}

func TestRunDoctorBoundsCodexPluginList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell stand-in for codex")
	}
	home := isolateHome(t)
	root := t.TempDir()
	const script = `#!/bin/sh
if [ "$*" = "plugin list --json" ]; then
    echo started > "$HOME/probe"
    sleep 4
fi
`
	if err := os.WriteFile(filepath.Join(home, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	prevTimeout, prevDesktop := doctorPluginTimeout, doctorDesktopCodexCandidates
	doctorPluginTimeout, doctorDesktopCodexCandidates = time.Second, nil
	t.Cleanup(func() { doctorPluginTimeout, doctorDesktopCodexCandidates = prevTimeout, prevDesktop })

	var code int
	out := captureOutput(func() { code = RunDoctor([]string{"--agent", "codex"}, root) })
	if _, err := os.Stat(filepath.Join(home, "probe")); err != nil {
		t.Fatal(err)
	}
	if code != 1 || !strings.Contains(out, "codex plugin list --json timed out after 1s") ||
		!strings.Contains(out, "Codex hooks") || !strings.Contains(out, "Codex MCP") {
		t.Fatalf("doctor should report the plugin timeout and continue, got %d:\n%s", code, out)
	}
}
