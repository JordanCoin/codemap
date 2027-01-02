package session

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// A made-up session does real work in a sandbox repository and logs it the way
// Claude Code does, mess included. What changed is read from the disk, so the
// map is judged against the truth and not against another reader of the log.
//
//	go test ./session -run TestMessySessions -v -messy 300 -messy-from 5000

var (
	messySeeds = flag.Int("messy", 12, "made-up sessions to run")
	messyFrom  = flag.Int("messy-from", 0, "first seed; seeds never run before test the code, not its tuning")
)

type fact struct{ tree, path, agent string }

type sim struct {
	t        *testing.T
	rng      *rand.Rand
	base     string
	home     string
	trees    map[string]string // name -> path; "" is the main checkout
	gone     map[string]bool
	agents   []string // "" is main
	logs     map[string]*strings.Builder
	clock    time.Time
	calls    int
	compact  map[string]int
	lastWork map[string]time.Time

	edited  map[fact]string // what really changed -> the kind of step that did it
	claimed map[fact]string // steps that look like a change and made none
	looks   []simLook
	failed  map[[2]string]time.Time // the last failed edit of each file
}

type simLook struct {
	fact
	at    time.Time
	wrote bool
	kind  string
}

var messyFiles = map[string]string{
	"parse.go":                 "package p\n\nfunc parseHook(in string) string { return in }\n",
	"cmd/run.go":               "package cmd\n\nfunc runServer(port int) int { return port }\n",
	"web/src/App.tsx":          "export function AppShell() { return loadTheme() }\n",
	"web/src/my theme.ts":      "export function loadTheme() { return 1 }\n",
	"web/app/[id]/page.tsx":    "export default function DetailPage() {}\n",
	"api/models.py":            "class InvoiceModel:\n    total = 0\n",
	"api/views.py":             "from api.models import InvoiceModel\n",
	"native/src/lib.rs":        "pub fn decode_frame() {}\n",
	"native/include/frame.h":   "int decode_frame(void);\n",
	"app/models/user.rb":       "class User\n  def full_name; end\nend\n",
	"ios/Sources/Login.swift":  "struct LoginView {}\n",
	"docs/größe.md":            "# Size\n",
	"scripts/deploy.sh":        "#!/bin/sh\necho deploy\n",
	"config/settings.yaml":     "retries: 3\n",
	"src/main/java/Store.java": "class StoreClient {}\n",
}

func newSim(t *testing.T, seed int64) *sim {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &sim{
		t: t, rng: rand.New(rand.NewSource(seed)), base: base, home: filepath.Join(base, "home"),
		trees: map[string]string{"": filepath.Join(base, "repo")}, gone: map[string]bool{}, agents: []string{""},
		logs: map[string]*strings.Builder{"": {}}, clock: time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC),
		compact: map[string]int{}, lastWork: map[string]time.Time{}, edited: map[fact]string{}, claimed: map[fact]string{}, failed: map[[2]string]time.Time{},
	}
	root := s.trees[""]
	for name, body := range messyFiles {
		write(t, filepath.Join(root, filepath.FromSlash(name)), body)
	}
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-qm", "x")
	for _, name := range []string{"wt-one", "wt two"}[:s.rng.Intn(3)] {
		s.trees[name] = filepath.Join(base, name)
		gitRun(t, root, "worktree", "add", "-q", "-b", strings.ReplaceAll(name, " ", "-"), s.trees[name])
	}
	for i := range s.rng.Intn(4) {
		name := fmt.Sprintf("agent%d", i)
		s.agents = append(s.agents, name)
		s.logs[name] = &strings.Builder{}
	}
	return s
}

// snapshot is every file's content, by tree and path.
func (s *sim) snapshot() map[[2]string]string {
	out := map[[2]string]string{}
	for tree, root := range s.trees {
		if s.gone[tree] {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			if !d.IsDir() && d.Name() != ".git" {
				data, _ := os.ReadFile(path)
				rel, _ := filepath.Rel(root, path)
				out[[2]string{tree, filepath.ToSlash(rel)}] = string(data)
			}
			return nil
		})
	}
	return out
}

func (s *sim) record(agent string, value map[string]any) {
	line, err := json.Marshal(value)
	if err != nil {
		s.t.Fatal(err)
	}
	s.logs[agent].Write(append(line, '\n'))
}

// call logs one tool call and its result.
func (s *sim) call(agent, cwd, tool string, input map[string]any, failure string) {
	s.calls++
	id := fmt.Sprintf("toolu_%s_%d", agent, s.calls)
	stamp := s.clock.Format(time.RFC3339Nano)
	use := map[string]any{"type": "assistant", "cwd": cwd, "timestamp": stamp, "isSidechain": agent != "", "agentId": agent,
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": id, "name": tool, "input": input}}}}
	s.record(agent, use)
	if s.rng.Intn(12) == 0 { // a resumed session repeats records
		s.record(agent, use)
	}
	result := map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}
	if failure != "" {
		result["is_error"], result["content"] = true, failure
	}
	s.record(agent, map[string]any{"type": "user", "timestamp": stamp, "isSidechain": agent != "", "agentId": agent, "message": map[string]any{"content": []any{result}}})
	s.lastWork[agent] = s.clock
}

func quote(path string) string { return "'" + path + "'" }

// step performs one action by one agent and notes what it did to the disk.
func (s *sim) step() {
	s.clock = s.clock.Add(time.Duration(1+s.rng.Intn(50)) * time.Second)
	agent := s.agents[s.rng.Intn(len(s.agents))]
	var names []string
	for name := range s.trees {
		if !s.gone[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	tree := names[s.rng.Intn(len(names))]
	root := s.trees[tree]
	before := s.snapshot()
	var files []string
	for key := range before {
		if key[0] == tree {
			files = append(files, key[1])
		}
	}
	sort.Strings(files)
	file, other := files[s.rng.Intn(len(files))], files[s.rng.Intn(len(files))]
	abs := filepath.Join(root, filepath.FromSlash(file))
	mark := fmt.Sprintf("line%d", s.calls)

	sh := func(command string) string {
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			return "Exit code 1\n" + string(out)
		}
		return ""
	}
	bash := func(kind, command string) string {
		s.call(agent, root, "Bash", map[string]any{"command": command}, sh(command))
		return kind
	}
	body := before[[2]string{tree, file}]
	first, _, _ := strings.Cut(body, "\n")

	kind, looked, tries := "", "", ""
	dir := strings.Split(file, "/")[0]
	switch s.rng.Intn(39) {
	case 0, 1, 2, 3:
		kind, looked = "Read", file
		s.call(agent, root, "Read", map[string]any{"file_path": abs}, "")
	case 4, 5, 6, 7, 8:
		kind = "Edit"
		write(s.t, abs, strings.Replace(body, first, first+" "+mark, 1))
		s.call(agent, root, "Edit", map[string]any{"file_path": abs, "old_string": first, "new_string": first + " " + mark}, "")
	case 9:
		kind, tries = "failed Edit", file
		s.failed[[2]string{tree, file}] = s.clock
		s.call(agent, root, "Edit", map[string]any{"file_path": abs, "old_string": "not there", "new_string": "x"}, "String to replace not found in file.")
	case 10:
		kind = "MultiEdit"
		write(s.t, abs, body+mark+"\n")
		s.call(agent, root, "MultiEdit", map[string]any{"file_path": abs, "edits": []any{map[string]any{"old_string": first, "new_string": first}, map[string]any{"old_string": "", "new_string": mark}}}, "")
	case 11, 12:
		kind = "Write"
		if s.rng.Intn(2) == 0 {
			abs = filepath.Join(root, "new", mark+".go")
		}
		write(s.t, abs, "package made\n\n// "+mark+"\n")
		s.call(agent, root, "Write", map[string]any{"file_path": abs, "content": "..."}, "")
	case 13:
		kind = bash("sed -i", "sed -i.bak '1s/$/ "+mark+"/' "+quote(file)+" && rm "+quote(file+".bak"))
	case 14:
		kind = bash(">>", "echo "+mark+" >> "+quote(file))
	case 15:
		kind = bash("cd && >>", "cd "+quote(filepath.Dir(file))+" && printf '"+mark+"\\n' >> "+quote(filepath.Base(file)))
	case 16:
		kind = bash("$F >", "F="+quote(file)+"; echo "+mark+" > \"$F\"")
	case 17:
		kind = bash("tee", "echo "+mark+" | tee -a "+quote(file)+" > /dev/null")
	case 18:
		kind = bash("loop", "for f in "+quote(file)+" "+quote(other)+"; do echo "+mark+" >> \"$f\"; done")
	case 19:
		kind = bash("mv", "mv "+quote(file)+" "+quote(filepath.ToSlash(filepath.Join(filepath.Dir(file), mark+filepath.Ext(file)))))
	case 20:
		kind = bash("cp", "cp "+quote(file)+" "+quote(mark+filepath.Ext(file)))
	case 21:
		kind = bash("rm", "rm "+quote(file))
	case 22:
		kind = bash("heredoc", "cat > "+quote(file)+" <<'EOF'\nsee parse.go > cmd/run.go "+mark+"\nEOF")
	case 23:
		kind = bash("write, then fail", "echo "+mark+" >> "+quote(file)+"; false")
	case 24:
		kind, tries = "refused", file
		s.call(agent, root, "Bash", map[string]any{"command": "rm -rf " + quote(file)}, "The user doesn't want to proceed with this tool use.")
	case 25:
		if sh("git diff --quiet HEAD -- "+quote(file)) == "" {
			return
		}
		kind = bash("git checkout", []string{"git checkout -q -- ", "git restore "}[s.rng.Intn(2)]+quote(file))
	case 26:
		kind = bash("perl -pi", "perl -pi -e 's/$/ "+mark+"/ if $. == 1' "+quote(file))
	// From here on, commands that name files and change none.
	case 27:
		kind, looked = bash("cat", "cat "+quote(file)+" | head -5"), file
	case 28:
		kind, looked = bash("grep -i", "grep -in 'x > y' "+quote(file)), file
	case 29:
		kind, tries = bash("git diff", "git diff --stat HEAD -- "+quote(file)+" 2>&1 | cat"), file
	case 30:
		kind, tries = bash("echo", "echo 'will edit "+strings.ReplaceAll(file, "'", "")+" > soon' && ls -la "+quote(filepath.Dir(file))), file
	case 31:
		kind, looked = bash("sed -n", "sed -n '1,3p' "+quote(file)+" 2>/dev/null"), file
	case 34:
		if dir == file {
			return
		}
		kind = bash("rm -r", "rm -rf "+quote(dir))
	case 35:
		if dir == file {
			return
		}
		kind = bash("mv dir", "mv "+quote(dir)+" "+quote(dir+mark))
	case 36:
		kind = bash("python", "python3 - <<'EOF'\np = \""+file+"\"\ns = open(p).read()\nopen(p, 'w').write(s + '"+mark+"')\nEOF")
	case 37:
		kind = bash("sed -i glob", "sed -i.bak '1s/$/ "+mark+"/' api/*.py && rm api/*.bak")
	case 38:
		kind = bash("commit", "git add -A && git -c user.email=a@b.c -c user.name=t commit -qm wip")
	case 32:
		kind = "outside" // the person's own editor: nothing in the log
		write(s.t, abs, body+"// by hand "+mark+"\n")
	case 33:
		kind = ""
		s.mess(agent)
	}
	after := s.snapshot()
	if kind == "outside" || kind == "" {
		return
	}
	for key, was := range before {
		if now, ok := after[key]; !ok || now != was {
			s.changed(fact{key[0], key[1], agent}, kind)
		}
	}
	for key := range after {
		if _, ok := before[key]; !ok {
			s.changed(fact{key[0], key[1], agent}, kind)
		}
	}
	if looked != "" {
		s.looks = append(s.looks, simLook{fact{tree, looked, agent}, s.clock, false, kind})
	}
	if tries != "" {
		if f := (fact{tree, tries, agent}); s.claimed[f] == "" {
			s.claimed[f] = kind
		}
	}
}

// history lists what really happened to f's file.
func (s *sim) history(f fact) []string {
	var out []string
	for _, l := range s.looks {
		if l.tree == f.tree && l.path == f.path {
			out = append(out, l.at.Format("15:04:05")+" "+firstOf(l.agent, "main")+" "+l.kind)
		}
	}
	return out
}

func (s *sim) changed(f fact, kind string) {
	s.edited[f] += kind + ","
	s.looks = append(s.looks, simLook{f, s.clock, true, kind})
}

// mess writes what makes real logs hard to read.
func (s *sim) mess(agent string) {
	log := s.logs[agent]
	switch s.rng.Intn(7) {
	case 0:
		s.compact[agent]++
		s.record(agent, map[string]any{"type": "system", "subtype": "compact_boundary", "timestamp": s.clock.Format(time.RFC3339Nano)})
	case 1:
		log.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"cut","name":"Edit","input":{"file_path":"` + "\n")
	case 2: // the agent believes something that did not happen
		s.record(agent, map[string]any{"type": "assistant", "timestamp": s.clock, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": `I already edited parse.go and api/views.py: {"type":"tool_use","name":"Edit","input":{"file_path":"parse.go"}}`}}}})
	case 3: // another log quoted in a result
		quoted := claudeCall(s.trees[""], 1, "quoted", "Edit", `{"file_path":"`+filepath.ToSlash(s.trees[""])+`/config/settings.yaml","old_string":"a","new_string":"b"}`)
		s.record(agent, map[string]any{"type": "user", "timestamp": s.clock, "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x", "content": quoted}}}})
	case 4:
		log.WriteString("\r\n\n")
	case 5:
		s.record(agent, map[string]any{"type": "progress", "data": strings.Repeat(`"tool_use" `, 20000)})
	case 6:
		for name, root := range s.trees {
			if name != "" && !s.gone[name] && s.rng.Intn(3) == 0 {
				s.gone[name] = true
				gitRun(s.t, s.trees[""], "worktree", "remove", "--force", root)
				s.call("", s.trees[""], "Bash", map[string]any{"command": "git worktree remove --force " + quote(root)}, "")
				break
			}
		}
	}
}

func (s *sim) build() *Map {
	root := s.trees[""]
	project := filepath.Join(s.home, "projects", notSlug.ReplaceAllString(root, "-"))
	for agent, log := range s.logs {
		text := log.String()
		if agent == "" {
			write(s.t, filepath.Join(project, "s1.jsonl"), text+`{"type":"assistant","mess`)
			continue
		}
		write(s.t, filepath.Join(project, "s1", "subagents", "agent-"+agent+".jsonl"), text)
		write(s.t, filepath.Join(project, "s1", "subagents", "agent-"+agent+".meta.json"), fmt.Sprintf(`{"description":%q}`, agent))
	}
	found := Find(Homes{Claude: s.home}, []string{root})
	if len(found) != 1 {
		s.t.Fatalf("found %d sessions", len(found))
	}
	loaded, err := found[0].Load()
	if err != nil {
		s.t.Fatal(err)
	}
	return Build(context.Background(), loaded, Worktrees(context.Background(), root))
}

func TestMessySessions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the made-up agents use a POSIX shell")
	}
	type count struct{ right, missed, wrong int }
	edits, stale := count{}, count{}
	missed, invented := map[string]int{}, map[string]int{}
	var examples []string
	type run struct {
		s    *sim
		m    *Map
		last map[[2]string]string
	}
	runs := make([]run, *messySeeds)
	t.Run("play", func(t *testing.T) {
		for seed := range runs {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				s := newSim(t, int64(*messyFrom+seed))
				for range 20 + s.rng.Intn(60) {
					s.step()
				}
				runs[seed] = run{s, s.build(), s.snapshot()}
			})
		}
	})
	if t.Failed() {
		return
	}
	for seed := range runs {
		s, m := runs[seed].s, runs[seed].m
		name := func(agent string) string {
			if agent == "main" {
				return ""
			}
			return agent
		}
		got := map[fact]bool{}
		for _, edit := range m.Edits {
			if body, there := runs[seed].last[[2]string{edit.Worktree, edit.Path}]; !s.gone[edit.Worktree] && edit.Undone != (there && body == messyFiles[edit.Path]) {
				t.Errorf("seed %d: %s%s undone = %v; truth %v", seed, edit.Worktree, edit.Path, edit.Undone, s.history(fact{edit.Worktree, edit.Path, ""}))
			}
			for _, by := range edit.By {
				got[fact{edit.Worktree, edit.Path, name(by.Agent)}] = true
			}
		}
		wantFailed, gotFailed := map[[2]string]bool{}, map[[2]string]bool{}
		for key, at := range s.failed {
			wantFailed[key] = !s.gone[key[0]] && !slices.ContainsFunc(s.looks, func(l simLook) bool {
				return l.wrote && l.tree == key[0] && l.path == key[1] && l.at.After(at)
			})
		}
		for _, f := range m.Failed {
			gotFailed[[2]string{f.Worktree, f.Path}] = true
		}
		for key := range s.failed {
			if gotFailed[key] != wantFailed[key] {
				t.Errorf("seed %d: %v failed = %v; truth %v", seed, key, gotFailed[key], s.history(fact{key[0], key[1], ""}))
			}
		}
		if len(gotFailed) > len(s.failed) {
			t.Errorf("seed %d: %d failed edits for %d", seed, len(gotFailed), len(s.failed))
		}
		// A scratch file made and removed along the way is not worth a row.
		start, now := messyFiles, runs[seed].last
		lives := func(f fact) bool {
			_, kept := now[[2]string{f.tree, f.path}]
			return start[f.path] != "" || kept
		}
		for f, how := range s.edited {
			if !lives(f) {
				continue
			}
			if got[f] {
				edits.right++
				continue
			}
			edits.missed++
			examples = append(examples, fmt.Sprintf("seed %d missed edit: %+v (%s), removed worktrees %v", seed, f, how, s.gone))
			for _, kind := range strings.Split(strings.Trim(how, ","), ",") {
				missed[kind]++
			}
		}
		for f := range got {
			if s.edited[f] == "" {
				edits.wrong++
				invented[s.claimed[f]]++
				examples = append(examples, fmt.Sprintf("seed %d: %+v (%s)", seed, f, s.claimed[f]))
			}
		}

		// Out of date: an agent's newest look predates another agent's change.
		want := map[fact]bool{}
		for _, look := range s.looks {
			newest := !slices.ContainsFunc(s.looks, func(l simLook) bool { return l.fact == look.fact && l.at.After(look.at) })
			if newest && lives(look.fact) && slices.ContainsFunc(s.looks, func(l simLook) bool {
				return l.wrote && l.tree == look.tree && l.path == look.path && l.agent != look.agent && l.at.After(look.at) &&
					(look.agent == "" || s.lastWork[look.agent].After(l.at))
			}) {
				want[look.fact] = true
			}
		}
		// grep FILE shows some lines or none: warning about it or not is fine.
		glimpsed := func(f fact) bool {
			kind := ""
			for _, l := range s.looks {
				if l.fact == f {
					kind = l.kind
				}
			}
			return kind == "grep -i"
		}
		maps.DeleteFunc(want, func(f fact, _ bool) bool { return glimpsed(f) })
		for _, row := range m.Stale {
			f := fact{row.Worktree, row.Path, name(row.Agent)}
			if glimpsed(f) {
				continue
			}
			if want[f] {
				stale.right++
				delete(want, f)
			} else {
				stale.wrong++
				examples = append(examples, fmt.Sprintf("seed %d wrong warning: %+v seen %s changed %s by %s; truth %v", seed, f, row.Seen.Format("15:04:05"), row.Changed.Format("15:04:05"), row.ChangedBy, s.history(f)))
			}
		}
		stale.missed += len(want)
		for f := range want {
			examples = append(examples, fmt.Sprintf("seed %d missed warning: %+v; truth %v", seed, f, s.history(f)))
		}
	}
	t.Logf("%d sessions", *messySeeds)
	t.Logf("edits: %+v, missed by kind %v, invented by kind %v", edits, missed, invented)
	t.Logf("out of date: %+v", stale)
	if testing.Verbose() {
		sort.Strings(examples)
		t.Log(strings.Join(examples, "\n"))
	}
	// Wrong rows cost trust, so none pass. A few misses do: nobody can tell
	// what a glob matched in a worktree that is gone.
	if edits.wrong > 0 || stale.wrong > 0 {
		t.Errorf("%d invented edits and %d wrong warnings, want none", edits.wrong, stale.wrong)
	}
	if edits.missed*100 > edits.right*3 || stale.missed*100 > stale.right*5 {
		t.Errorf("missed %d of %d edits and %d of %d warnings", edits.missed, edits.right+edits.missed, stale.missed, stale.right+stale.missed)
	}
	for _, kind := range []string{"Edit", "MultiEdit", "Write"} {
		if missed[kind] > 0 {
			t.Errorf("%d files changed with %s are missing from the map", missed[kind], kind)
		}
	}
}
