package codemapmcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// See TestRoslynRunsOncePerCommand: each try prints one line.
func TestGetDependenciesRunsRoslynOnce(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{"A.cs": "using System;\nclass A { B b; void M() { } }\n", "B.cs": "using System;\nclass B { void M() { } }\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, blocked)
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")

	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	old := os.Stderr
	os.Stderr = stderr
	defer func() { os.Stderr = old }()
	result, _, err := handleGetDependencies(context.Background(), nil, PathInput{Path: root})
	if err != nil {
		t.Fatal(err)
	}
	printed, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(printed), "used name matching"); got != 1 {
		t.Errorf("tried Roslyn %d times:\n%s", got, printed)
	}
	if out := resultText(t, result); !strings.Contains(out, "A ───▶ B") {
		t.Errorf("lost the edge:\n%s", out)
	}
}
