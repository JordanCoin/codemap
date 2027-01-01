package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"codemap/watch"
)

// slowGraphEnv puts an ast-grep that never finishes a scan first on PATH.
func slowGraphEnv(t *testing.T) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in ast-grep is a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = --version ] && { echo ast-grep 0.40.0; exit 0; }\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "ast-grep"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return append(homeEnv(t.TempDir()), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "CODEMAP_HOOK_TIMEOUT=4s")
}

func hookContext(t *testing.T, out string) string {
	t.Helper()
	var envelope struct {
		HookSpecificOutput struct{ AdditionalContext string }
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatalf("not one JSON envelope: %v\n%s", err, out)
	}
	return envelope.HookSpecificOutput.AdditionalContext
}

func deadlineRepo(t *testing.T, root string) {
	t.Helper()
	for name, body := range map[string]string{
		"go.mod":      "module example.com/slow\n\ngo 1.22\n",
		"svc/a.go":    "package svc\n",
		"svc/b.go":    "package svc\n",
		"cmd/main.go": "package main\n\nimport _ \"example.com/slow/svc\"\n\nfunc main() {}\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := []string{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-am"}
	runGitMainTestCmd(t, root, "init", "-q", "-b", "main")
	runGitMainTestCmd(t, root, "add", ".")
	runGitMainTestCmd(t, root, append(commit, "one")...)
	runGitMainTestCmd(t, root, "checkout", "-q", "-b", "topic")
	if err := os.WriteFile(filepath.Join(root, "svc", "a.go"), []byte("package svc\n\nconst A = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitMainTestCmd(t, root, append(commit, "two")...)
}

// stopRefreshers ends the background renders that subagent-start launched under
// env's home. Theirs never finish, and one still writing its state would make
// removing the temporary directory fail.
func stopRefreshers(t *testing.T, env []string) {
	t.Helper()
	pattern := filepath.Join(strings.TrimPrefix(env[0], "HOME="), ".codemap", "state", "*", "subagent-start.lock")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		running := false
		locks, _ := filepath.Glob(pattern)
		for _, lock := range locks {
			data, err := os.ReadFile(lock)
			if err != nil {
				continue // finished meanwhile
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			if pid <= 0 {
				running = true // launched, and about to record its pid
			} else if watch.ProcessAlive(pid) {
				running = true
				if proc, err := os.FindProcess(pid); err == nil {
					_ = proc.Kill()
				}
			}
		}
		if !running {
			return
		}
	}
	t.Error("a background render is still running")
}

// When the dependency graph never finishes, every start hook still gives the
// agent the map it can make, in Claude Code and in Codex, and says what is
// missing (#281).
func TestStartHooksPrintWhatIsReadyWhenTheGraphNeverFinishes(t *testing.T) {
	env := slowGraphEnv(t)
	t.Cleanup(func() { stopRefreshers(t, env) })
	for agent, agentArgs := range map[string][]string{"claude": nil, "codex": {"--agent=codex"}} {
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			deadlineRepo(t, root)
			t.Cleanup(func() { _, _ = codemapIn(t, root, env, "", "watch", "stop", root) })

			out, err := codemapIn(t, root, env, `{"session_id":"s"}`, append([]string{"hook", "session-start"}, agentArgs...)...)
			if err != nil {
				t.Fatalf("session-start: %v\n%s", err, out)
			}
			if agent == "codex" {
				out = hookContext(t, out)
			}
			for _, want := range []string{"svc/", "main.go", "No ⭐️ hub marks: the dependency graph was not ready", "impact analysis not ready", "• svc/a.go"} {
				if !strings.Contains(out, want) {
					t.Errorf("session-start lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "timed out") {
				t.Errorf("session-start timed out:\n%s", out)
			}

			payload := `{"cwd":"` + filepath.ToSlash(root) + `"}`
			out, err = codemapIn(t, root, env, payload, append([]string{"hook", "subagent-start"}, agentArgs...)...)
			if err != nil {
				t.Fatalf("subagent-start: %v\n%s", err, out)
			}
			for _, want := range []string{"svc/ (2 files", "No ⭐️ hub marks: the dependency graph was not ready"} {
				if ctx := hookContext(t, out); !strings.Contains(ctx, want) {
					t.Errorf("subagent-start lacks %q:\n%s", want, ctx)
				}
			}
		})
	}
	t.Run("multi-repo", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		for _, name := range []string{"one", "two", "three"} {
			deadlineRepo(t, filepath.Join(parent, name))
		}
		out, err := codemapIn(t, parent, env, "", "hook", "session-start")
		if err != nil || strings.Contains(out, "timed out") || !strings.Contains(out, "one: tree not ready within the hook's time limit") || !strings.Contains(out, "and 2 more repos (hook time limit reached") {
			t.Fatalf("multi-repo: %v\n%s", err, out)
		}
	})
}
