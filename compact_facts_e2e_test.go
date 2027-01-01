package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSessionStartAfterCompaction runs the real hook the way each host does:
// the facts come first, and only for a compaction.
func TestSessionStartAfterCompaction(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "parse.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitMainTestCmd(t, root, "init", "-q")
	runGitMainTestCmd(t, root, "add", ".")
	t.Cleanup(func() { _, _, _ = runCodemapWithInput("", "watch", "stop", root) })

	quote := func(value any) string {
		data, _ := json.Marshal(value)
		return string(data)
	}
	file := filepath.Join(root, "parse.go")
	claude := filepath.Join(t.TempDir(), "s1.jsonl")
	codex := filepath.Join(t.TempDir(), "rollout-s1.jsonl")
	for path, text := range map[string]string{
		claude: fmt.Sprintf(`{"type":"assistant","cwd":%s,"timestamp":"2026-01-02T10:00:00Z","message":{"content":[{"type":"tool_use","id":"a","name":"Edit","input":{"file_path":%s,"old_string":"x","new_string":"y"}}]}}`, quote(root), quote(file)),
		codex: fmt.Sprintf(`{"timestamp":"2026-01-02T10:00:00Z","type":"session_meta","payload":{"id":"s1","cwd":%s,"source":"cli"}}`, quote(root)) + "\n" +
			fmt.Sprintf(`{"timestamp":"2026-01-02T10:01:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"id":"i","type":"FileChange","status":"completed","changes":{%s:{"type":"update","unified_diff":"-x\\n+y\\n"}}}}}`, quote(file)),
	} {
		if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(source, transcript string, args ...string) string {
		t.Helper()
		payload := quote(map[string]string{"session_id": "s1", "source": source, "transcript_path": transcript, "cwd": root})
		out, stderr, err := runCodemapWithInput(payload, append([]string{"-C", root, "hook", "session-start"}, args...)...)
		if err != nil {
			t.Fatalf("hook: %v\n%s", err, stderr)
		}
		return out
	}

	out := run("compact", claude)
	facts, tree := strings.Index(out, "Edited: 1 file\n  parse.go  main x1"), strings.Index(out, "Project Context:")
	if facts < 0 || tree < facts {
		t.Errorf("want the facts, then the tree:\n%s", out)
	}
	if out := run("startup", claude); strings.Contains(out, "Edited:") {
		t.Errorf("a new session has nothing to restore:\n%s", out)
	}
	// A set-up project without a config asks for one, but never of an agent
	// that is picking its task up again.
	if err := os.Mkdir(filepath.Join(root, ".codemap"), 0o755); err != nil {
		t.Fatal(err)
	}
	const nag = "config for this repo is missing"
	if out := run("startup", claude); !strings.Contains(out, nag) {
		t.Errorf("want the setup hint in a new session:\n%s", out)
	}
	if out := run("compact", claude); strings.Contains(out, nag) {
		t.Errorf("the setup hint interrupts the task after a compaction:\n%s", out)
	}
	if out := run("compact", filepath.Join(root, "missing.jsonl")); !strings.Contains(out, "No session map: the transcript could not be read") || !strings.Contains(out, "Project Context:") {
		t.Errorf("an unreadable transcript is said, and the tree still prints:\n%s", out)
	}

	// Claude Code compacts sub-agents too, and sends main's transcript with
	// their id: main's edits must not read as the sub-agent's own.
	sub := filepath.Join(strings.TrimSuffix(claude, ".jsonl"), "subagents")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	other := fmt.Sprintf(`{"type":"assistant","cwd":%s,"timestamp":"2026-01-02T10:02:00Z","message":{"content":[{"type":"tool_use","id":"b","name":"Write","input":{"file_path":%s,"content":"y"}}]}}`, quote(root), quote(filepath.Join(root, "new.go")))
	for name, text := range map[string]string{"agent-a1.jsonl": other + "\n", "agent-a1.meta.json": `{"description":"port the hooks"}`} {
		if err := os.WriteFile(filepath.Join(sub, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]string{"a1": `you are the sub-agent "port the hooks"`, "gone": ""} {
		payload := quote(map[string]string{"session_id": "s1", "source": "compact", "transcript_path": claude, "cwd": root, "agent_id": id})
		out, stderr, err := runCodemapWithInput(payload, "-C", root, "hook", "session-start")
		if err != nil {
			t.Fatalf("hook: %v\n%s", err, stderr)
		}
		if strings.Contains(out, "parse.go  main x1") || !strings.Contains(out, want) || strings.Contains(out, "new.go  port the hooks x1") != (id == "a1") {
			t.Errorf("sub-agent %s:\n%s", id, out)
		}
	}

	var envelope struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	out = run("compact", codex, "--agent=codex")
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatalf("Codex needs one JSON object: %v\n%s", err, out)
	}
	if !strings.Contains(envelope.HookSpecificOutput.AdditionalContext, "parse.go  main x1") {
		t.Errorf("Codex context:\n%s", envelope.HookSpecificOutput.AdditionalContext)
	}
}
