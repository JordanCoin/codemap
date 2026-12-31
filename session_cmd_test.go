package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestSessionMapCLI follows one made-up session from the transcript on disk to
// the printed map: a file that uses the changed name and was never opened is
// listed, one opened after the edit is not.
func TestSessionMapCLI(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"parse.go": "package p\n\nfunc parseEvent() {}\n",
		"seen.go":  "package p\n\nfunc a() { parseHook() }\n",
		"miss.go":  "package p\n\nfunc b() { parseHook() }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitMainTestCmd(t, root, "init", "-q")
	runGitMainTestCmd(t, root, "add", ".")

	home := t.TempDir()
	project := filepath.Join(home, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(root, "-"))
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	call := func(minute int, tool string, input map[string]string) string {
		data, _ := json.Marshal(input)
		cwd, _ := json.Marshal(root)
		return fmt.Sprintf(`{"type":"assistant","cwd":%s,"timestamp":"2026-01-02T10:%02d:00Z","message":{"content":[{"type":"tool_use","id":"t%d","name":%q,"input":%s}]}}`+"\n", cwd, minute, minute, tool, data)
	}
	transcript := call(1, "Edit", map[string]string{"file_path": filepath.Join(root, "parse.go"), "old_string": "func parseHook() {}", "new_string": "func parseEvent() {}"}) +
		call(2, "Read", map[string]string{"file_path": filepath.Join(root, "seen.go")})
	if err := os.WriteFile(filepath.Join(project, "abc123.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")

	out, stderr, err := runCodemapWithInput("", "-C", root, "session")
	if err != nil {
		t.Fatalf("session: %v\n%s", err, stderr)
	}
	for _, want := range []string{
		"Session map: claude abc123",
		"Edited: 1 file\n  parse.go  main x1",
		"miss.go  parseHook :3 (gone from the edited files) · no record of anyone opening it",
		"Left out: 1 file with a shared name, opened after the edit",
		"Coverage: ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "seen.go") {
		t.Errorf("seen.go was opened after the edit:\n%s", out)
	}

	out, _, err = runCodemapWithInput("", "-C", root, "session", "--list")
	if err != nil || !strings.Contains(out, "abc123  claude") {
		t.Errorf("--list: %v\n%s", err, out)
	}
	if _, stderr, err = runCodemapWithInput("", "-C", root, "session", "--id", "nope"); err == nil || !strings.Contains(stderr, `has id "nope"`) {
		t.Errorf("unknown id: %v\n%s", err, stderr)
	}
}

// TestSessionSearchPassesACrowdedParent: many sessions started one level up
// must not hide the one that worked here.
func TestSessionSearchPassesACrowdedParent(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitMainTestCmd(t, root, "init", "-q")
	home := t.TempDir()
	project := filepath.Join(home, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(base, "-"))
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, file string, age time.Duration) {
		t.Helper()
		cwd, _ := json.Marshal(base)
		target, _ := json.Marshal(file)
		path := filepath.Join(project, name+".jsonl")
		line := fmt.Sprintf(`{"type":"assistant","cwd":%s,"timestamp":"2026-01-02T10:00:00Z","message":{"content":[{"type":"tool_use","id":"a","name":"Write","input":{"file_path":%s,"content":"x"}}]}}`+"\n", cwd, target)
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 90 {
		put(fmt.Sprintf("crowd%02d", i), filepath.Join(base, "other", "x.go"), time.Duration(i)*time.Minute)
	}
	put("wanted", filepath.Join(root, "x.go"), 24*time.Hour)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	for args, want := range map[string]string{"": "Session map: claude wanted", "--list": "wanted  claude"} {
		out, stderr, err := runCodemapWithInput("", append([]string{"-C", root, "session"}, strings.Fields(args)...)...)
		if err != nil || !strings.Contains(out, want) || strings.Contains(out, "crowd") {
			t.Errorf("%q: %v\n%s%s", args, err, out, stderr)
		}
	}
}

// TestCursorSessionMapCLI finds a Cursor transcript under the home directory
// and says what such a transcript leaves out.
func TestCursorSessionMapCLI(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "parse.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitMainTestCmd(t, root, "init", "-q")
	home := t.TempDir()
	slug := strings.Trim(regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(root, "-"), "-")
	dir := filepath.Join(home, ".cursor", "projects", slug, "agent-transcripts", "cur1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path, _ := json.Marshal(filepath.Join(root, "parse.go"))
	transcript := `{"role":"user","message":{"content":[{"type":"text","text":"<timestamp>Friday, Jan 2, 2026, 10:00 AM (UTC)</timestamp>"}]}}` + "\n" +
		fmt.Sprintf(`{"role":"assistant","message":{"content":[{"type":"tool_use","name":"StrReplace","input":{"path":%s,"old_string":"x","new_string":"y"}}]}}`, path) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "cur1.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, env := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Setenv(env, "")
	}
	out, stderr, err := runCodemapWithInput("", "-C", root, "session")
	if err != nil {
		t.Fatalf("session: %v\n%s", err, stderr)
	}
	for _, want := range []string{"Session map: cursor cur1", "compactions not recorded", "parse.go  main x1 ~", "Not known: which of these edits failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
