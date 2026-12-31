package handoff

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCollectChangedEntriesRefAndPaths(t *testing.T) {
	root := t.TempDir()
	runCmd(t, root, "git", "init")
	runCmd(t, root, "git", "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "i")
	if err := os.WriteFile(filepath.Join(root, "日本.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := collectChangedEntriesContext(context.Background(), root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Path != "日本.go" {
		t.Fatalf("entries = %+v, want 日本.go unquoted", entries)
	}

	// git would create "<file>...HEAD" for this ref.
	victim := filepath.Join(t.TempDir(), "victim")
	if _, err := collectChangedEntriesContext(context.Background(), root, "--output="+victim); err == nil {
		t.Fatal("option-like ref accepted")
	}
	if _, err := os.Stat(victim + "...HEAD"); err == nil {
		t.Fatal("ref made git write a file")
	}
}
