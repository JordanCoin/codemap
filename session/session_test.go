package session

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=a@b.c", "-c", "user.name=t"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// fixtureRepo has a parser that three files use and one worktree.
func fixtureRepo(t *testing.T) (root, tree string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, tree = filepath.Join(base, "repo"), filepath.Join(base, "wt-sub")
	write(t, filepath.Join(root, "parse.go"), "package p\n\nfunc parseHook(in string) string { return in }\n")
	write(t, filepath.Join(root, "a.go"), "package p\n\nvar _ = parseHook(\"a\")\n")
	write(t, filepath.Join(root, "b.go"), "package p\n\nvar _ = parseHook(\"b\")\n")
	write(t, filepath.Join(root, "c.go"), "package p\n\nvar _ = parseHook(\"c\")\n")
	write(t, filepath.Join(root, "other.go"), "package p\n\nvar unrelatedThing = 1\n")
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-qm", "x")
	gitRun(t, root, "worktree", "add", "-q", tree)
	return root, tree
}

func claudeCall(cwd string, minute int, id, tool, input string) string {
	return fmt.Sprintf(`{"type":"assistant","cwd":%q,"timestamp":"2026-01-02T10:%02d:00Z","message":{"content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}`+"\n", cwd, minute, id, tool, input)
}

func find(checks []Check, path string) *Check {
	for i := range checks {
		if checks[i].Path == path {
			return &checks[i]
		}
	}
	return nil
}

func TestClaudeSessionWithSubagentAndWorktree(t *testing.T) {
	root, tree := fixtureRepo(t)
	home := t.TempDir()
	project := filepath.Join(home, "projects", notSlug.ReplaceAllString(root, "-"))
	parse := filepath.Join(root, "parse.go")

	main := claudeCall(root, 0, "t1", "Read", fmt.Sprintf(`{"file_path":%q}`, parse)) +
		claudeCall(root, 1, "t2", "Bash", `{"command":"cat a.go && git add b.go"}`) +
		claudeCall(root, 2, "t3", "Edit", fmt.Sprintf(`{"file_path":%q,"old_string":"func parseHook(in string)","new_string":"func parseEvent(in string)"}`, parse)) +
		`{"type":"system","subtype":"compact_boundary","timestamp":"2026-01-02T10:05:00Z"}` + "\n" +
		claudeCall(root, 6, "t4", "Edit", fmt.Sprintf(`{"file_path":%q,"old_string":"x","new_string":"y"}`, filepath.Join(root, "other.go"))) +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t4","is_error":true}]}}` + "\n" +
		claudeCall(root, 7, "t5", "mcp__files__write", `{"path":"other.go"}`) +
		claudeCall(root, 8, "t6", "Read", `{"file_path":"/etc/hosts"}`)
	write(t, filepath.Join(project, "s1.jsonl"), main)
	sub := claudeCall(root, 9, "u1", "Edit", fmt.Sprintf(`{"file_path":%q,"old_string":"return in","new_string":"return trimHook(in)"}`, parse)) +
		claudeCall(tree, 10, "u2", "Write", fmt.Sprintf(`{"file_path":%q,"content":"z"}`, filepath.Join(tree, "parse.go")))
	write(t, filepath.Join(project, "s1", "subagents", "agent-abc.jsonl"), sub)
	write(t, filepath.Join(project, "s1", "subagents", "agent-abc.meta.json"), `{"agentType":"Explore","description":"port the hooks"}`)
	write(t, parse, "package p\n\nfunc parseEvent(in string) string { return trimHook(in) }\n")

	found := Find(Homes{Claude: home}, []string{root})
	if len(found) != 1 || found[0].ID != "s1" {
		t.Fatalf("Find = %+v", found)
	}
	s, err := found[0].Load()
	if err != nil {
		t.Fatal(err)
	}
	trees := Worktrees(context.Background(), root)
	if !Touches(s, trees) {
		t.Fatal("session should touch the repository")
	}
	m := Build(context.Background(), s, trees)

	if len(m.Edits) != 2 {
		t.Fatalf("a failed edit must not count, edits = %+v", m.Edits)
	}
	if m.Edits[0].Worktree != "wt-sub" || m.Edits[1].Path != "parse.go" || len(m.Edits[1].By) != 2 || !m.Edits[1].BeforeCompaction {
		t.Errorf("edits = %+v", m.Edits)
	}
	if len(m.Stale) != 1 || m.Stale[0].Agent != "main" || m.Stale[0].ChangedBy != "port the hooks" {
		t.Errorf("stale = %+v", m.Stale)
	}
	if len(m.Overlaps) != 1 || m.Overlaps[0].Path != "parse.go" {
		t.Errorf("overlaps = %+v", m.Overlaps)
	}
	if !reflect.DeepEqual(m.Unread, map[string]int{"mcp__files__write": 1}) {
		t.Errorf("unread = %v", m.Unread)
	}

	m.FindChecks(context.Background(), []string{"a.go", "b.go", "c.go", "other.go", "parse.go"}, func(string) []string { return nil })
	want := map[string]string{"a.go": RecordOpenedBefore, "b.go": RecordNamed, "c.go": RecordNone}
	if len(m.Checks) != len(want) {
		t.Fatalf("checks = %+v", m.Checks)
	}
	for path, record := range want {
		check := find(m.Checks, path)
		if check == nil || check.Record != record {
			t.Errorf("%s: %+v, want record %s", path, check, record)
			continue
		}
		if use := check.Names[0]; use.Name != "parseHook" || use.Line != 3 || !use.Removed {
			t.Errorf("%s names = %+v", path, check.Names)
		}
	}
}

func TestCodexSessionWithSpawnedAgent(t *testing.T) {
	root, _ := fixtureRepo(t)
	home := t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "01", "02")
	line := func(minute int, kind, payload string) string {
		return fmt.Sprintf(`{"timestamp":"2026-01-02T10:%02d:00Z","type":%q,"payload":%s}`+"\n", minute, kind, payload)
	}
	call := `{"type":"function_call","name":"exec_command","call_id":"c1","arguments":"{\"cmd\":\"sed -n 1,20p parse.go\"}"}`
	parent := line(0, "session_meta", fmt.Sprintf(`{"id":"p1","cwd":%q,"source":"cli"}`, root)) +
		line(1, "response_item", call) +
		line(2, "compacted", `{"message":""}`) +
		line(3, "response_item", `{"type":"custom_tool_call","name":"mystery","call_id":"c2","input":"?"}`)
	child := line(4, "session_meta", fmt.Sprintf(`{"id":"k1","cwd":%q,"agent_nickname":"Ada","source":{"subagent":{"thread_spawn":{"parent_thread_id":"p1","depth":1}}}}`, root)) +
		line(4, "session_meta", `{"id":"p1","cwd":"/elsewhere","source":"cli"}`) +
		line(4, "response_item", call) + // a fork repeats the parent's history
		line(5, "response_item", `{"type":"custom_tool_call","name":"apply_patch","call_id":"k2","input":"*** Begin Patch\n*** Update File: parse.go\n@@\n-func parseHook(in string)\n+func parseEvent(in string)\n*** End Patch"}`) +
		line(6, "response_item", `{"type":"custom_tool_call","name":"apply_patch","call_id":"k3","input":"*** Begin Patch\n*** Update File: a.go\n@@\n-q\n+r\n*** End Patch"}`) +
		line(6, "response_item", `{"type":"custom_tool_call_output","call_id":"k3","output":"apply_patch verification failed: no match"}`)
	write(t, filepath.Join(day, "rollout-1-p1.jsonl"), parent)
	write(t, filepath.Join(day, "rollout-2-k1.jsonl"), child)

	found := Find(Homes{Codex: home}, []string{root})
	if len(found) != 1 || found[0].ID != "p1" {
		t.Fatalf("a spawned agent is part of its parent's session, Find = %+v", found)
	}
	s, err := found[0].Load()
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, Worktrees(context.Background(), root))
	if len(m.Edits) != 1 || m.Edits[0].Path != "parse.go" || m.Edits[0].By[0].Agent != "Ada" {
		t.Errorf("edits = %+v", m.Edits)
	}
	if len(m.Stale) != 1 || m.Stale[0].Agent != "main" {
		t.Errorf("stale = %+v", m.Stale)
	}
	if m.Agents[0].Compactions != 1 || m.Unread["mystery"] != 1 {
		t.Errorf("agents = %+v unread = %v", m.Agents, m.Unread)
	}
}

func TestShellTouches(t *testing.T) {
	for command, want := range map[string]string{
		`cat a.go | head -5 && go test ./b.go`:                                        "opened a.go, named test, named b.go",
		`cd sub && sed -n '1,5p' "x y.go"`:                                            "opened sub/1,5p, opened sub/x y.go",
		`sed -i 's/a/b/' a.go`:                                                        "edited s/a/b, edited a.go",
		"cat > new.go <<'EOF'\npackage x // see a.go\nEOF\ncat b.go":                  "edited new.go, opened b.go",
		`grep -rn foo a.go:12 2>&1 > out.txt`:                                         "edited out.txt, named foo, named a.go",
		`FOO=1 git mv a.go b.go; rm c.go`:                                             "edited b.go/a.go, edited a.go, edited b.go, edited c.go", // b.go may be a directory
		`bash -lc "cat a.go"`:                                                         "opened a.go",
		`for f in a.go "b c.go"; do sed -i s/x/y/ "$f"; done`:                         "edited s/x/y, edited a.go, edited s/x/y, edited b c.go",
		`git checkout -q HEAD~1 -- a.go; git checkout main`:                           "edited a.go, named checkout, named main",
		`git restore a.go && git restore --staged b.go`:                               "edited a.go, named restore, named b.go",
		`cat $FILE *.go`:                                                              "",
		"apply_patch <<'P'\n*** Begin Patch\n*** Delete File: a.go\n*** End Patch\nP": "edited a.go",
	} {
		var got []string
		for _, touch := range shellTouches(expandLoops(command), "") {
			got = append(got, string(touch.Kind)+" "+filepath.ToSlash(filepath.Join(touch.Dir, touch.Path)))
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%q\n got %s\nwant %s", command, strings.Join(got, ", "), want)
		}
	}
}

// Current Codex sends tool calls as a script; its completed items name the files.
func TestCodexCompletedItems(t *testing.T) {
	root, _ := fixtureRepo(t)
	path := filepath.Join(t.TempDir(), "sessions", "2026", "01", "02", "rollout-1-p1.jsonl")
	n := 0
	line := func(kind, payload string) string {
		n++
		return fmt.Sprintf(`{"timestamp":"2026-01-02T10:%02d:00Z","type":%q,"payload":%s}`+"\n", n, kind, payload)
	}
	item := func(id, body string) string {
		return line("event_msg", fmt.Sprintf(`{"type":"item_completed","item":{"id":%q,%s}}`, id, body))
	}
	slash := filepath.ToSlash(root)
	write(t, path, line("session_meta", fmt.Sprintf(`{"id":"p1","cwd":%q,"source":"cli"}`, root))+
		item("i0", `"type":"UserMessage"`)+
		line("response_item", `{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"await tools.apply_patch(p)"}`)+
		item("i1", fmt.Sprintf(`"type":"FileChange","status":"completed","changes":{%q:{"type":"update","unified_diff":"@@ -1 +1 @@\n-func parseHook()\n+func parseEvent()\n"}}`, filepath.Join(root, "parse.go")))+
		item("i2", fmt.Sprintf(`"type":"FileChange","status":"failed","changes":{%q:{"type":"update"}}`, filepath.Join(root, "b.go")))+
		item("i3", fmt.Sprintf(`"type":"CommandExecution","status":"completed","command":["bash","-lc","cat a.go"],"cwd":"file://%s"`, "/"+strings.TrimPrefix(slash, "/")))+
		line("response_item", fmt.Sprintf(`{"type":"custom_tool_call","name":"exec","call_id":"c9","input":%q}`, `await tools.exec_command({"cmd":"git worktree add -b x `+filepath.ToSlash(filepath.Dir(root))+`/lost HEAD && ls"})`))+
		item("i5", fmt.Sprintf(`"type":"FileChange","status":"completed","changes":{%q:{"type":"update","unified_diff":"-x\n+y\n"}}`, filepath.Join(filepath.Dir(root), "lost", "other.go")))+
		item("i4", `"type":"SubAgentActivity","kind":"started","agent_thread_id":"lost"`))
	write(t, filepath.Join(root, "parse.go"), "package p\n\nfunc parseEvent() {}\n")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, Worktrees(context.Background(), root))
	if len(m.Edits) != 2 || m.Edits[0].Worktree != "lost" || m.Edits[1].Path != "parse.go" || m.Edits[1].By[0].Edits != 1 {
		t.Errorf("edits = %+v", m.Edits)
	}
	if m.Opened != 1 || len(m.Unread) != 0 || m.Missing != 1 {
		t.Errorf("opened = %d, unread = %v, missing = %d", m.Opened, m.Unread, m.Missing)
	}
	m.FindChecks(context.Background(), []string{"a.go", "c.go"}, func(string) []string { return nil })
	if c := find(m.Checks, "c.go"); c == nil || c.Record != RecordNone || !c.Names[0].Removed {
		t.Errorf("checks = %+v", m.Checks)
	}
}

func TestClaudeRemovedWorktreeScriptAndRefusal(t *testing.T) {
	root, _ := fixtureRepo(t)
	scratch := filepath.Join(filepath.Dir(root), "scratch")
	bash := func(minute int, id, command string) string {
		return claudeCall(root, minute, id, "Bash", fmt.Sprintf(`{"command":%q}`, command))
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	write(t, path, bash(0, "a", "S="+filepath.ToSlash(filepath.Dir(root))+"\ngit worktree add -b x $S/scratch HEAD")+
		claudeCall(scratch, 1, "b", "Edit", fmt.Sprintf(`{"file_path":%q,"old_string":"1","new_string":"2"}`, filepath.Join(scratch, "a.go")))+
		claudeCall(scratch, 2, "c", "Read", fmt.Sprintf(`{"file_path":%q}`, filepath.Join(scratch, "c.go")))+
		bash(3, "d", "python3 - <<'E'\np='b.go'; s=open(p).read()\nopen(p,'w').write(s)\nE")+
		bash(4, "e", "python3 - <<'E'\nfor p in paths: open(p,'w').write('x')\nE")+
		bash(5, "f", "rm other.go")+
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"f","is_error":true,"content":"The user doesn't want to proceed"}]}}`+"\n")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, Worktrees(context.Background(), root))
	got := map[string]string{}
	for _, edit := range m.Edits {
		got[edit.Path] = edit.Worktree
	}
	if want := map[string]string{"a.go": "scratch", "b.go": ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("edits = %v, want %v", got, want)
	}
	if m.Scripts != 1 || m.Opened != 1 {
		t.Errorf("scripts = %d, opened = %d", m.Scripts, m.Opened)
	}
}

func TestScriptWrites(t *testing.T) {
	for script, want := range map[string]string{
		"p='a.go'\nopen(p,'w').write(x)\np='b.go'\ns=open(p).read()":       "a.go",
		"open('a.go', encoding='utf8').read(); open('b.go', 'w').write(s)": "b.go",
		"from pathlib import Path\np = Path('a.go')\np.write_text(s)":      "a.go",
		"fs.writeFileSync('a.go', text)":                                   "a.go",
		"for p in names: open(p,'w').write(s)":                             "?",
		"print(open('a.go').read())":                                       "",
	} {
		touches, blind := scriptWrites(script, "")
		var got []string
		for _, touch := range touches {
			got = append(got, touch.Path)
		}
		if blind {
			got = append(got, "?")
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%q: got %v, want %q", script, got, want)
		}
	}
}

// A capitalised word is interface text until the repository defines it.
func TestPlainWordsNeedADefinition(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.ts"), "const Settings = 1\nshow('Welcome')\n")
	write(t, filepath.Join(root, "b.ts"), "// Settings here\nshow('Welcome')\n")
	write(t, filepath.Join(root, "c.ts"), "open(Settings)\n")
	m := &Map{Root: root, Source: SourceGit, Edits: []Edit{{Path: "a.ts"}}, names: map[string]*nameInfo{}}
	m.changed("", "const Settings = 1\nshow('Welcome')", time.Time{})
	m.FindChecks(context.Background(), []string{"a.ts", "b.ts", "c.ts"}, func(string) []string { return nil })
	if len(m.Checks) != 1 || m.Checks[0].Path != "c.ts" {
		t.Errorf("checks = %+v", m.Checks)
	}
}

// A word many files define, such as Create, ties none of them to the edit.
func TestPlainWordsDefinedEverywhereSayNothing(t *testing.T) {
	root := t.TempDir()
	inventory := []string{"use.ts"}
	write(t, filepath.Join(root, "use.ts"), "open(Create)\n")
	for _, name := range []string{"a.ts", "b.ts", "c.ts"} {
		write(t, filepath.Join(root, name), "const Create = 1\n")
		inventory = append(inventory, name)
	}
	m := &Map{Root: root, Source: SourceGit, Edits: []Edit{{Path: "a.ts"}}, names: map[string]*nameInfo{}}
	m.changed("", "const Create = 1", time.Time{})
	m.FindChecks(context.Background(), inventory, func(string) []string { return nil })
	if len(m.Checks) != 0 {
		t.Errorf("checks = %+v", m.Checks)
	}
}

func TestOverlapsComeNewestFirst(t *testing.T) {
	root, tree := fixtureRepo(t)
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	var log string
	for i, name := range []string{"a.go", "parse.go"} { // parse.go is edited last
		for j, dir := range []string{root, tree} {
			file := filepath.Join(dir, name)
			text := fmt.Sprintf("package p // %d", j)
			write(t, file, text)
			log += claudeCall(dir, 2*i+j, fmt.Sprint("t", i, j), "Write", fmt.Sprintf(`{"file_path":%q,"content":%q}`, file, text))
		}
	}
	write(t, path, log)
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, Worktrees(context.Background(), root))
	if len(m.Overlaps) != 2 || m.Overlaps[0].Path != "parse.go" || m.Overlaps[1].Path != "a.go" {
		t.Errorf("overlaps = %+v", m.Overlaps)
	}
}

// expiring ends after its deadline was looked at n times.
type expiring struct {
	context.Context
	left *atomic.Int64
}

func (e expiring) Err() error {
	if e.left.Add(-1) < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

func TestOpenKeepsNewestSubagentsWhenTimeRunsOut(t *testing.T) {
	root, _ := fixtureRepo(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	edit := func(name string, i int) string {
		return claudeCall(root, i, "e"+name, "Edit", fmt.Sprintf(`{"file_path":%q,"old_string":"a","new_string":"b"}`, filepath.Join(root, name)))
	}
	write(t, path, edit("a.go", 0))
	for i, name := range []string{"b.go", "c.go", "parse.go"} { // the ids sort the other way round
		child := filepath.Join(dir, "s1", "subagents", fmt.Sprintf("agent-%d.jsonl", 9-i))
		write(t, child, edit(name, i+1))
		at := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(child, at, at); err != nil {
			t.Fatal(err)
		}
	}
	open := func(looks int64) (*Session, error) {
		left := &atomic.Int64{}
		left.Store(looks)
		return Open(expiring{context.Background(), left}, path)
	}
	if _, err := open(0); err == nil {
		t.Error("half of the main transcript is not a map")
	}
	procs := runtime.GOMAXPROCS(1) // one reader, so that the order is fixed
	defer runtime.GOMAXPROCS(procs)
	s, err := open(4) // two looks per one-line file: main and one sub-agent
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Agents) != 2 || s.Agents[1].ID != "7" || s.Unfinished != 2 {
		t.Errorf("agents = %+v, unfinished = %d; want the newest, 7, and 2 unread", s.Agents, s.Unfinished)
	}
	// The largest file starts first, whatever its age.
	oldest := filepath.Join(dir, "s1", "subagents", "agent-9.jsonl")
	write(t, oldest, strings.TrimSuffix(edit("b.go", 1), "\n")+strings.Repeat(" ", 100)+"\n")
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(oldest, at, at); err != nil {
		t.Fatal(err)
	}
	if s, err = open(4); err != nil || len(s.Agents) != 2 || s.Agents[1].ID != "9" {
		t.Errorf("agents = %+v, %v; want the largest, 9", s.Agents, err)
	}
}

func TestMapOfOneSubagent(t *testing.T) {
	root, _ := fixtureRepo(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	call := func(i int, id, tool, name string) string {
		return claudeCall(root, i, id, tool, fmt.Sprintf(`{"file_path":%q,"old_string":"a","new_string":"b"}`, filepath.Join(root, name)))
	}
	write(t, path, call(0, "m1", "Edit", "a.go")+call(5, "m2", "Edit", "b.go"))
	write(t, filepath.Join(dir, "s1", "subagents", "agent-x1.jsonl"), call(1, "x1", "Read", "b.go")+call(2, "x2", "Edit", "parse.go")+call(9, "x3", "Read", "c.go"))
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, Worktrees(context.Background(), root))
	if _, ok := m.Of("nobody"); ok {
		t.Error("an unknown agent has no map")
	}
	if name, ok := m.Of("x1"); !ok || name != "sub-agent x1" {
		t.Errorf("Of = %q, %v", name, ok)
	}
	if len(m.Edits) != 1 || m.Edits[0].Path != "parse.go" || m.Opened != 2 {
		t.Errorf("edits = %+v, opened = %d; want its own edit only", m.Edits, m.Opened)
	}
	if len(m.Stale) != 1 || m.Stale[0].Path != "b.go" || m.Stale[0].ChangedBy != "main" {
		t.Errorf("stale = %+v", m.Stale)
	}
}

func TestMapLeavesOutItsOwnStateAndCountsEditsElsewhere(t *testing.T) {
	root, _ := fixtureRepo(t)
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	write(t, path, claudeCall(root, 0, "a", "Write", fmt.Sprintf(`{"file_path":%q,"content":"x"}`, filepath.Join(filepath.Dir(root), "elsewhere", "x.go"))))
	write(t, filepath.Join(root, ".codemap", "state.json"), "{}")
	write(t, filepath.Join(root, "new.go"), "package p\n")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, []Worktree{{Path: root}})
	m.FindUnattributed(context.Background())
	if !reflect.DeepEqual(m.Unattributed, []string{"new.go"}) || m.Outside != 1 || len(m.Edits) != 0 {
		t.Errorf("unattributed = %q, outside = %d, edits = %+v", m.Unattributed, m.Outside, m.Edits)
	}
}
