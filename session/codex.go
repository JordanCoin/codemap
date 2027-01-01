package session

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type codexLine struct {
	Timestamp time.Time       `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexMeta struct {
	ID            string          `json:"id"`
	Cwd           string          `json:"cwd"`
	AgentNickname string          `json:"agent_nickname"`
	AgentRole     string          `json:"agent_role"`
	Source        json.RawMessage `json:"source"`
}

// parent is the thread that spawned this one, "" for a session of its own.
func (m codexMeta) parent() string {
	var source struct {
		Subagent struct {
			ThreadSpawn struct {
				ParentThreadID string `json:"parent_thread_id"`
			} `json:"thread_spawn"`
		} `json:"subagent"`
	}
	if json.Unmarshal(m.Source, &source) != nil {
		return "" // a plain string such as "cli"
	}
	return source.Subagent.ThreadSpawn.ParentThreadID
}

type codexItem struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     string          `json:"input"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	Cwd       string          `json:"cwd"`
}

// codexNoFiles are tools that touch no repository file themselves.
var codexNoFiles = map[string]bool{
	"update_plan": true, "write_stdin": true, "view_image": true, "web_search": true, "request_user_input": true,
	"spawn_agent": true, "send_input": true, "send_message": true, "followup_task": true, "resume_agent": true,
	"wait": true, "wait_agent": true, "close_agent": true, "list_agents": true, "interrupt_agent": true,
}

func codexHead(path string) (codexMeta, bool) {
	line, err := firstLine(path)
	if err != nil {
		return codexMeta{}, false
	}
	var head codexLine
	var meta codexMeta
	if json.Unmarshal(line, &head) != nil || head.Type != "session_meta" || json.Unmarshal(head.Payload, &meta) != nil {
		return codexMeta{}, false
	}
	return meta, true
}

type codexFile struct {
	path string
	meta codexMeta
	mod  time.Time
}

// codexEvent is an item_completed event: what Codex itself says it did.
// Current versions send tool calls as a script, and only this names the files.
type codexEvent struct {
	Type string `json:"type"`
	Item struct {
		Type          string          `json:"type"`
		ID            string          `json:"id"`
		Status        string          `json:"status"`
		Command       json.RawMessage `json:"command"`
		Cwd           string          `json:"cwd"`
		Kind          string          `json:"kind"`
		AgentThreadID string          `json:"agent_thread_id"`
		Changes       map[string]struct {
			Type        string `json:"type"`
			UnifiedDiff string `json:"unified_diff"`
			Content     string `json:"content"`
			MovePath    string `json:"move_path"`
		} `json:"changes"`
	} `json:"item"`
}

var codexScriptCmd = regexp.MustCompile("[\"']?\\bcmd[\"']?\\s*:\\s*(\"(?:[^\"\\\\]|\\\\.)*\"|'(?:[^'\\\\]|\\\\.)*'|`[^`]*`)")

func unquoteJS(literal string) string {
	var value string
	if json.Unmarshal([]byte(literal), &value) == nil {
		return value
	}
	return strings.NewReplacer(`\'`, `'`, `\"`, `"`, `\n`, "\n").Replace(literal[1 : len(literal)-1])
}

// filePath turns a file:// URL into a path and leaves a path alone.
func filePath(value string) string {
	if !strings.HasPrefix(value, "file://") {
		return value
	}
	u, err := url.Parse(value)
	if err != nil {
		return ""
	}
	path := u.Path
	if len(path) > 2 && path[0] == '/' && path[2] == ':' {
		path = path[1:] // file:///C:/repo
	}
	return filepath.FromSlash(path)
}

func commandText(raw json.RawMessage) string {
	var command string
	if json.Unmarshal(raw, &command) == nil {
		return command
	}
	var argv []string
	if json.Unmarshal(raw, &argv) != nil || len(argv) == 0 {
		return ""
	}
	if len(argv) == 3 && strings.HasPrefix(argv[1], "-") {
		return argv[2] // ["bash", "-lc", "<command>"]
	}
	return strings.Join(argv, " ")
}

func (s *Session) eventTouches(event codexEvent, cwd string) []Touch {
	item := event.Item
	if item.Status == "failed" && item.Type == "FileChange" || item.Status == "declined" {
		return nil
	}
	switch item.Type {
	case "FileChange":
		var touches []Touch
		// One event dates every file it lists, so their order must be fixed here.
		paths := make([]string, 0, len(item.Changes))
		for path := range item.Changes {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			change := item.Changes[path]
			touch := Touch{Path: filePath(path), Dir: cwd, Kind: Edited}
			switch change.Type {
			case "add":
				touch.Added = change.Content
			case "delete":
				touch.Removed = change.Content
			default:
				for _, line := range strings.Split(change.UnifiedDiff, "\n") {
					if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "--- ") {
						touch.Removed += line[1:] + "\n"
					} else if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++ ") {
						touch.Added += line[1:] + "\n"
					}
				}
			}
			touches = append(touches, touch)
			if change.MovePath != "" {
				touches = append(touches, Touch{Path: filePath(change.MovePath), Dir: cwd, Kind: Edited})
			}
		}
		return touches
	case "CommandExecution":
		command := commandText(item.Command)
		if strings.Contains(command, "*** Begin Patch") {
			return nil // reported as a FileChange
		}
		return s.shell(command, firstOf(filePath(item.Cwd), cwd))
	case "SubAgentActivity":
		if item.Kind == "started" && item.AgentThreadID != "" {
			s.started[item.AgentThreadID] = true
		}
	}
	return nil
}

// codexFiles reads the first line of every rollout, which names its directory
// and its parent.
func codexFiles(sessions string) []codexFile {
	var files []codexFile
	_ = filepath.WalkDir(sessions, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasPrefix(entry.Name(), "rollout-") || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if meta, ok := codexHead(path); ok {
			if info, err := entry.Info(); err == nil {
				files = append(files, codexFile{path, meta, info.ModTime()})
			}
		}
		return nil
	})
	return files
}

func findCodex(home string, dirs map[string]bool) []Candidate {
	if home == "" {
		return nil
	}
	files := codexFiles(filepath.Join(home, "sessions"))
	newest := map[string]time.Time{}
	for _, f := range files {
		if parent := f.meta.parent(); parent != "" && f.mod.After(newest[parent]) {
			newest[parent] = f.mod
		}
	}
	var found []Candidate
	for _, f := range files {
		own, known := dirs[filepath.Clean(f.meta.Cwd)]
		if f.meta.parent() != "" || !known {
			continue
		}
		mod := f.mod
		if newest[f.meta.ID].After(mod) {
			mod = newest[f.meta.ID]
		}
		found = append(found, Candidate{Source: SourceCodex, ID: f.meta.ID, Path: f.path, ModTime: mod, Own: own})
	}
	return found
}

func loadCodex(ctx context.Context, path string) (*Session, error) {
	meta, _ := codexHead(path)
	s := newSession(SourceCodex, meta.ID, path)
	s.Agents = []Agent{{ID: meta.ID, Name: "main", Main: true}}
	if err := s.readCodex(ctx, path, 0); err != nil {
		return nil, err
	}
	// Sub-agents are separate rollouts, in the folder of the day they started.
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	family := map[string]bool{meta.ID: true}
	if filepath.Base(sessions) == "sessions" {
		files := codexFiles(sessions)
		for grew := true; grew; {
			grew = false
			for _, f := range files {
				if family[f.meta.ID] || !(family[f.meta.parent()] || s.started[f.meta.ID]) {
					continue
				}
				family[f.meta.ID], grew = true, true
				if ctx.Err() != nil {
					s.Unfinished++
					continue
				}
				s.addAgent(Agent{ID: f.meta.ID, Name: firstOf(f.meta.AgentNickname, f.meta.AgentRole)})
				before := len(s.Touches)
				if err := s.readCodex(ctx, f.path, len(s.Agents)-1); err != nil {
					if ctx.Err() != nil {
						s.Touches = s.Touches[:before]
						s.Unfinished++
					} else {
						s.Skipped++
					}
				}
			}
		}
	}
	for id := range s.started {
		if !family[id] {
			s.Missing++
		}
	}
	s.finish()
	return s, nil
}

func (s *Session) readCodex(ctx context.Context, path string, agent int) error {
	cwd := ""
	first := true
	events := false // from the first completed item on, tool calls repeat what events say
	unread := map[string]int{}
	before := len(s.Touches)
	patches := map[string][]int{} // apply_patch call id -> its touches
	drop := map[int]bool{}
	err := eachLine(ctx, path, func(line []byte) {
		var record codexLine
		if json.Unmarshal(line, &record) != nil {
			s.Skipped++
			return
		}
		who := &s.Agents[agent]
		who.saw(record.Timestamp)
		switch record.Type {
		case "session_meta":
			// A forked rollout repeats its parent's meta after its own.
			var meta codexMeta
			if first && json.Unmarshal(record.Payload, &meta) == nil {
				cwd, first = meta.Cwd, false
			}
			return
		case "compacted":
			who.Compactions++
			return
		case "event_msg":
			var event codexEvent
			if json.Unmarshal(record.Payload, &event) != nil || event.Type != "item_completed" {
				return
			}
			if !events && agent > 0 {
				// What precedes a sub-agent's first event is its parent's
				// history, copied in.
				s.Touches = s.Touches[:before]
				clear(patches)
			}
			events = true
			key := "item:" + event.Item.ID
			if event.Item.ID != "" && s.seen[key] {
				return
			}
			s.seen[key] = true
			for _, touch := range s.eventTouches(event, cwd) {
				touch.Dir = absDir(cwd, touch.Dir)
				touch.Agent, touch.At, touch.Compactions = agent, record.Timestamp, who.Compactions
				s.Touches = append(s.Touches, touch)
			}
			return
		case "turn_context", "response_item":
		default:
			return
		}
		var item codexItem
		if json.Unmarshal(record.Payload, &item) != nil {
			return
		}
		if record.Type == "turn_context" {
			cwd = firstOf(item.Cwd, cwd)
			return
		}
		switch item.Type {
		case "function_call", "custom_tool_call":
			// The script a tool call sends is the only record of a worktree add.
			for _, m := range codexScriptCmd.FindAllStringSubmatch(item.Input, -1) {
				if command := unquoteJS(m[1]); strings.Contains(command, "worktree") {
					s.Added = append(s.Added, addedTrees(expandAssigned(command), cwd)...)
				}
			}
			if events || item.CallID != "" && s.seen[item.CallID] {
				return
			}
			s.seen[item.CallID] = true
			touches, patch := s.codexTouches(item, cwd, unread)
			for _, touch := range touches {
				touch.Dir = absDir(cwd, touch.Dir)
				touch.Agent, touch.At, touch.Compactions = agent, record.Timestamp, who.Compactions
				if patch {
					patches[item.CallID] = append(patches[item.CallID], len(s.Touches))
				}
				s.Touches = append(s.Touches, touch)
			}
		case "function_call_output", "custom_tool_call_output":
			if touched := patches[item.CallID]; touched != nil && strings.Contains(string(item.Output), "verification failed") {
				for _, i := range touched {
					drop[i] = true
				}
			}
		}
	})
	if !events {
		for name, n := range unread {
			s.Unread[name] += n
		}
	}
	if len(drop) > 0 {
		var kept []Touch
		for i, touch := range s.Touches {
			if !drop[i] {
				kept = append(kept, touch)
			}
		}
		s.Touches = kept
	}
	return err
}

func (s *Session) codexTouches(item codexItem, cwd string, unread map[string]int) (touches []Touch, patch bool) {
	switch item.Name {
	case "apply_patch":
		text := item.Input
		if text == "" {
			var args struct {
				Input string `json:"input"`
			}
			_ = json.Unmarshal([]byte(item.Arguments), &args)
			text = args.Input
		}
		return patchTouches(text), true
	case "exec_command", "shell_command", "shell":
		var args struct {
			Cmd     string          `json:"cmd"`
			Command json.RawMessage `json:"command"`
			Workdir string          `json:"workdir"`
		}
		if json.Unmarshal([]byte(item.Arguments), &args) != nil {
			unread[item.Name]++
			return nil, false
		}
		command := firstOf(args.Cmd, commandText(args.Command))
		touches := s.shell(command, absDir(cwd, args.Workdir))
		return touches, strings.Contains(command, "*** Begin Patch")
	}
	if !codexNoFiles[item.Name] {
		unread[item.Name]++
	}
	return nil, false
}

func absDir(base, dir string) string {
	if dir == "" || filepath.IsAbs(dir) {
		return firstOf(dir, base)
	}
	return filepath.Join(base, dir)
}

// patchTouches reads the file headers and changed lines of an apply_patch body.
func patchTouches(patch string) []Touch {
	var touches []Touch
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		header := false
		for _, verb := range []string{"*** Update File: ", "*** Add File: ", "*** Delete File: ", "*** Move to: "} {
			if path, ok := strings.CutPrefix(line, verb); ok {
				touches, header = append(touches, Touch{Path: strings.TrimSpace(path), Kind: Edited}), true
			}
		}
		if header || len(touches) == 0 || line == "" {
			continue
		}
		last := &touches[len(touches)-1]
		switch line[0] {
		case '-':
			last.Removed += line[1:] + "\n"
		case '+':
			last.Added += line[1:] + "\n"
		}
	}
	return touches
}
