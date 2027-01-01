package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexThatNeverAnswersIsGivenUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in codex is a shell script")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := codexCommandTimeout
	codexCommandTimeout = 200 * time.Millisecond
	t.Cleanup(func() { codexCommandTimeout = old })
	start := time.Now()
	_, err := runCodexPluginCommand("", "plugin", "list")
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("err = %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("gave up after %s", took)
	}
}
