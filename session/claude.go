package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type claudeRecord struct {
	Type        string    `json:"type"`
	Subtype     string    `json:"subtype"`
	AgentID     string    `json:"agentId"`
	IsSidechain bool      `json:"isSidechain"`
	Cwd         string    `json:"cwd"`
	Timestamp   time.Time `json:"timestamp"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type claudeInput struct {
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Path         string `json:"path"`
	OldString    string `json:"old_string"`
	NewString    string `json:"new_string"`
	NewSource    string `json:"new_source"`
	Command      string `json:"command"`
	Edits        []struct {
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	} `json:"edits"`
}

// claudeNoFiles are tools that never read or write a repository file, or whose
// file use is recorded in a transcript of its own (Agent, Task).
var claudeNoFiles = map[string]bool{
	"Agent": true, "Task": true, "TaskCreate": true, "TaskUpdate": true, "TaskGet": true, "TaskList": true,
	"TaskOutput": true, "TaskStop": true, "TodoWrite": true, "WebFetch": true, "WebSearch": true, "Skill": true,
	"ToolSearch": true, "AskUserQuestion": true, "EnterPlanMode": true, "ExitPlanMode": true, "BashOutput": true,
	"KillShell": true, "SendMessage": true, "Glob": true, "EnterWorktree": true, "ExitWorktree": true, "LS": true,
	"Monitor": true, "ScheduleWakeup": true, "SlashCommand": true, "StructuredOutput": true, "SubagentHandback": true,
	"SendUserFile": true, "Workflow": true, "ListAgents": true,
}

var notSlug = regexp.MustCompile(`[^A-Za-z0-9]`)

// findClaude looks in projects/<directory with every other character a dash>.
func findClaude(home string, dirs map[string]bool) []Candidate {
	if home == "" {
		return nil
	}
	var found []Candidate
	slugs := map[string]bool{}
	for dir, own := range dirs {
		slug := notSlug.ReplaceAllString(dir, "-")
		slugs[slug] = slugs[slug] || own
	}
	for slug, own := range slugs {
		paths, _ := filepath.Glob(filepath.Join(escapeGlob(filepath.Join(home, "projects")), slug, "*.jsonl"))
		for _, path := range paths {
			if info, err := os.Stat(path); err == nil && info.Size() > 0 {
				id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
				if strings.HasPrefix(id, "agent-") {
					continue // a sub-agent of an older Claude Code, which has no parent link here
				}
				found = append(found, Candidate{Source: SourceClaude, ID: id, Path: path, ModTime: info.ModTime(), Own: own})
			}
		}
	}
	return found
}

func escapeGlob(path string) string {
	if os.PathSeparator == '\\' {
		return path // Glob has no escape there, and [ is rare in a home directory
	}
	return regexp.MustCompile(`[\\*?\[]`).ReplaceAllString(path, `\$0`)
}

func loadClaude(ctx context.Context, path string) (*Session, error) {
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	s := newSession(SourceClaude, id, path)
	s.Agents = []Agent{{Name: "main", Main: true}}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	var children []string
	changed := map[string]time.Time{}
	largest, size := "", int64(0)
	err := filepath.WalkDir(filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents"), func(child string, entry fs.DirEntry, err error) error {
		if err != nil {
			if !os.IsNotExist(err) {
				s.Skipped++
			}
			return nil
		}
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), "agent-") && strings.HasSuffix(entry.Name(), ".jsonl") {
			children = append(children, child)
			if info, err := entry.Info(); err == nil {
				changed[child] = info.ModTime()
				if info.Size() > size {
					largest, size = child, info.Size()
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A long session has a thousand sub-agents: read them side by side, then
	// add them in order so that a call copied from the parent counts once.
	parts := make([]*Session, len(children))
	var wait sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	newest := make([]int, len(children))
	for i := range newest {
		newest[i] = i
	}
	// One file cannot be split between readers, so the largest, which often did
	// the most, starts first. When time runs out it is old small ones that are
	// missing.
	sort.SliceStable(newest, func(a, b int) bool {
		x, y := children[newest[a]], children[newest[b]]
		if (x == largest) != (y == largest) {
			return x == largest
		}
		return changed[x].After(changed[y])
	})
	// Main can be as long as all the others, so they do not wait for it.
	var mainErr error
	wait.Add(1)
	slots <- struct{}{}
	go func() {
		defer func() { <-slots; wait.Done() }()
		mainErr = s.readClaude(ctx, path, 0)
	}()
	for _, i := range newest {
		child := children[i]
		wait.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wait.Done() }()
			part := newSession(SourceClaude, "", child)
			part.Agents = []Agent{claudeAgent(child)}
			part.child = true
			if part.readClaude(ctx, child, 0) != nil {
				if ctx.Err() != nil {
					return
				}
				part.Skipped++
			}
			parts[i] = part
		}()
	}
	wait.Wait()
	if mainErr != nil {
		return nil, mainErr
	}
	for _, part := range parts {
		if part == nil {
			s.Unfinished++
			continue
		}
		s.join(part)
	}
	s.finish()
	return s, nil
}

// claudeAgent names a sub-agent from the file beside its transcript.
func claudeAgent(path string) Agent {
	agent := Agent{ID: strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "agent-"), ".jsonl")}
	var meta struct {
		AgentType    string `json:"agentType"`
		Description  string `json:"description"`
		WorktreePath string `json:"worktreePath"`
	}
	if data, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil {
		_ = json.Unmarshal(data, &meta)
	}
	agent.Name, agent.Worktree = firstOf(meta.Description, meta.AgentType), meta.WorktreePath
	return agent
}

// join adds a sub-agent read on its own, minus the calls already seen.
func (s *Session) join(part *Session) {
	s.addAgent(part.Agents[0])
	index := len(s.Agents) - 1
	own := func(touches []Touch) (out []Touch) {
		for _, touch := range touches {
			if touch.call == "" || !s.seen[touch.call] {
				touch.Agent = index
				out = append(out, touch)
			}
		}
		return out
	}
	s.Touches = append(s.Touches, own(part.Touches)...)
	s.Failed = append(s.Failed, own(part.Failed)...)
	for id := range part.seen {
		s.seen[id] = true
	}
	for tool, n := range part.Unread {
		s.Unread[tool] += n
	}
	s.Added = append(s.Added, part.Added...)
	s.Scripts += part.Scripts
	s.Skipped += part.Skipped
}

// addAgent keeps names distinct: two sub-agents often share a description.
func (s *Session) addAgent(agent Agent) {
	short := agent.ID
	if len(short) > 6 {
		short = short[len(short)-6:]
	}
	agent.Name = shorten(agent.Name, 40)
	if agent.Name == "" {
		agent.Name = "sub-agent " + short
	}
	for _, other := range s.Agents {
		if other.Name == agent.Name {
			agent.Name = fmt.Sprintf("%s (%s)", agent.Name, short)
			break
		}
	}
	s.Agents = append(s.Agents, agent)
}

func (s *Session) readClaude(ctx context.Context, path string, agent int) error {
	type call struct {
		id      string
		touches []Touch
	}
	var calls []call
	failed, refused := map[string]bool{}, map[string]bool{}
	inline := map[string]int{} // sub-agents an older version wrote into the main file
	err := eachLine(ctx, path, func(line []byte) {
		if !bytes.Contains(line, []byte(`"tool_use"`)) && !bytes.Contains(line, []byte(`"is_error":true`)) &&
			!bytes.Contains(line, []byte(`"is_error": true`)) &&
			!bytes.Contains(line, []byte(`"compact_boundary"`)) {
			return
		}
		var record claudeRecord
		if json.Unmarshal(line, &record) != nil {
			s.Skipped++
			return
		}
		if record.Type != "assistant" && record.Type != "user" && record.Type != "system" {
			return // a copy of a request, without a time or a directory
		}
		who := agent
		if record.IsSidechain && !s.child {
			index, ok := inline[record.AgentID]
			if !ok {
				s.addAgent(Agent{ID: record.AgentID})
				index = len(s.Agents) - 1
				inline[record.AgentID] = index
			}
			who = index
		}
		s.Agents[who].saw(record.Timestamp)
		if record.Type == "system" && record.Subtype == "compact_boundary" {
			s.Agents[who].Compactions++
			return
		}
		var blocks []claudeBlock
		if json.Unmarshal(record.Message.Content, &blocks) != nil {
			return // a plain-text message
		}
		for _, block := range blocks {
			switch block.Type {
			case "tool_result":
				if block.IsError {
					failed[block.ToolUseID] = true
					// A command that ran says how it ended; one the user or a
					// rule refused does not.
					refused[block.ToolUseID] = !bytes.Contains(block.Content, []byte("xit code")) && !bytes.Contains(block.Content, []byte("timed out"))
				}
			case "tool_use":
				if block.ID != "" && s.seen[block.ID] {
					continue
				}
				s.seen[block.ID] = true
				touches := s.claudeTouches(block, record.Cwd)
				for i := range touches {
					touches[i].Dir, touches[i].Agent, touches[i].At = absDir(record.Cwd, touches[i].Dir), who, record.Timestamp
					touches[i].Compactions = s.Agents[who].Compactions
				}
				calls = append(calls, call{block.ID, touches})
			}
		}
	})
	for _, c := range calls {
		for _, touch := range c.touches {
			// A command that exits 1 may still have printed or written files.
			if refused[c.id] || (failed[c.id] && !touch.Shell) {
				if touch.Kind == Edited && !touch.Shell {
					touch.call = c.id
					s.Failed = append(s.Failed, touch)
				}
				continue
			}
			touch.call = c.id
			s.Touches = append(s.Touches, touch)
		}
	}
	return err
}

func (s *Session) claudeTouches(block claudeBlock, cwd string) []Touch {
	var in claudeInput
	if json.Unmarshal(block.Input, &in) != nil {
		s.Unread[block.Name]++
		return nil
	}
	switch block.Name {
	case "Read":
		return []Touch{{Path: in.FilePath, Kind: Opened}}
	case "Edit":
		return []Touch{{Path: in.FilePath, Kind: Edited, Removed: in.OldString, Added: in.NewString}}
	case "MultiEdit":
		touch := Touch{Path: in.FilePath, Kind: Edited}
		for _, edit := range in.Edits {
			touch.Removed += edit.OldString + "\n"
			touch.Added += edit.NewString + "\n"
		}
		return []Touch{touch}
	case "Write":
		return []Touch{{Path: in.FilePath, Kind: Edited, Whole: true}}
	case "NotebookEdit":
		return []Touch{{Path: in.NotebookPath, Kind: Edited, Added: in.NewSource}}
	case "NotebookRead":
		return []Touch{{Path: in.NotebookPath, Kind: Opened}}
	case "Grep":
		if in.Path != "" {
			return []Touch{{Path: in.Path, Kind: Named, MustExist: true}}
		}
		return nil
	case "Bash":
		return s.shell(in.Command, cwd)
	}
	if !claudeNoFiles[block.Name] && !strings.HasPrefix(block.Name, "mcp__codemap__") {
		s.Unread[block.Name]++
	}
	return nil
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
