package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Agents keep tokens in the files setup edits.
func TestSetupKeepsPermissionsAndSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	dir, dotfiles := t.TempDir(), t.TempDir()
	exe := filepath.Join(dir, "codemap")
	edits := map[string]func(string) error{
		"config.toml":   func(path string) error { _, err := ensureCodexMCPWithExecutable(path, exe, ""); return err },
		".claude.json":  func(path string) error { _, err := ensureClaudeMCPWithExecutable(path, exe, ""); return err },
		"settings.json": func(path string) error { _, err := ensureClaudeHooksWithExecutable(path, true, exe); return err },
		"hooks.json":    func(path string) error { _, err := ensureCodexHooksWithExecutable(path, true, exe); return err },
	}
	for name, edit := range edits {
		target, link := filepath.Join(dotfiles, name), filepath.Join(dir, name)
		original := "{}"
		if name == "config.toml" {
			original = "model = \"x\"\n"
		}
		if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := edit(link); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: permissions became %o", name, info.Mode().Perm())
		}
		if data, _ := os.ReadFile(target); !strings.Contains(string(data), "codemap") {
			t.Errorf("%s: the file behind the symlink was not updated", name)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: the symlink was replaced", name)
		}
	}
}

func TestDoctorRepairNamesTheScope(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	stale := `{"mcpServers":{"codemap":{"command":"codemap","args":["mcp"]}}}`
	staleTOML := "[mcp_servers.codemap]\ncommand = \"codemap\"\nargs = [\"mcp\"]\n"
	for _, test := range []struct {
		path, body, want string
		validate         func(string) error
	}{
		{filepath.Join(home, ".claude.json"), stale, "`codemap setup --agent claude --global`", validateClaudeMCP},
		{filepath.Join(root, ".mcp.json"), stale, "`codemap setup --agent claude`", validateClaudeMCP},
		{filepath.Join(home, ".codex", "config.toml"), staleTOML, "`codemap setup --agent codex`", validateCodexMCP},
		{filepath.Join(root, ".codex", "config.toml"), staleTOML, "`codemap setup --agent codex --project`", validateCodexMCP},
	} {
		if err := os.MkdirAll(filepath.Dir(test.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(test.path, []byte(test.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := test.validate(test.path); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want %s", test.path, err, test.want)
		}
	}
}
