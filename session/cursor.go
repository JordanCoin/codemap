package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Cursor writes one JSONL file per agent with the tool calls it asked for and
// no results: whether an edit succeeded is not recorded, and only the user's
// messages carry a time.

type cursorRecord struct {
	Type    string `json:"type"`
	Role    string `json:"role"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type cursorBlock struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Input struct {
		Path             string `json:"path"`
		OldString        string `json:"old_string"`
		NewString        string `json:"new_string"`
		Command          string `json:"command"`
		WorkingDirectory string `json:"working_directory"`
		Description      string `json:"description"`
		Prompt           string `json:"prompt"`
	} `json:"input"`
}

// cursorCall is one tool call and the turn it was made in.
type cursorCall struct {
	block cursorBlock
	turn  int
}

// cursorLog is one agent's transcript before its calls are read as touches.
type cursorLog struct {
	path   string
	id     string
	mod    time.Time
	turns  []time.Time // when each turn began; zero before the first known time
	prompt string      // the first user message: for a sub-agent, its task
	calls  []cursorCall
	bad    int
}

// cursorNoFiles are tools that never read or write a repository file.
var cursorNoFiles = map[string]bool{
	"Glob": true, "ReadLints": true, "SetActiveBranch": true, "UpdateCurrentStep": true, "Task": true,
	"GetDynamicTools": true, "GetMcpTools": true, "AwaitShell": true, "Await": true, "TodoWrite": true,
	"WebSearch": true, "WebFetch": true, "ManagePullRequest": true, "AskQuestion": true,
	"SearchConversations": true, "SwitchMode": true, "CreatePlan": true,
}

var (
	cursorTime  = regexp.MustCompile(`<timestamp>([^<(]+)\(UTC(?:([+-]\d{1,2})(?::(\d{2}))?)?\)</timestamp>`)
	cursorQuery = regexp.MustCompile(`(?s)<user_query>(.*?)</user_query>`)
	// cursorNoPath are project folders not named after a workspace.
	cursorNoPath = regexp.MustCompile(`^(?:empty-window|\d{13})$`)
	dashes       = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

func cursorSlug(dir string) string {
	return strings.Trim(dashes.ReplaceAllString(dir, "-"), "-")
}

// cursorClock reads the time Cursor puts before a user's message. It has no
// seconds, so the message was sent within the minute that follows.
func cursorClock(text string) (time.Time, bool) {
	m := cursorTime.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.Parse("Monday, Jan 2, 2006, 3:04 PM", strings.TrimSpace(m[1]))
	if err != nil {
		return time.Time{}, false
	}
	hours, _ := strconv.Atoi(m[2])
	minutes, _ := strconv.Atoi(m[3])
	if strings.HasPrefix(m[2], "-") {
		minutes = -minutes
	}
	return at.Add(-time.Duration(hours)*time.Hour - time.Duration(minutes)*time.Minute), true
}

// findCursor looks in projects/<directory, every run of other characters a
// dash>/agent-transcripts. One session can be in two project folders.
func findCursor(home string, dirs map[string]bool) []Candidate {
	if home == "" {
		return nil
	}
	slugs := map[string]bool{}
	for dir, own := range dirs {
		if slug := cursorSlug(dir); slug != "" {
			slugs[slug] = slugs[slug] || own
		}
	}
	projects := filepath.Join(home, "projects")
	folders, _ := os.ReadDir(projects)
	found := map[string]Candidate{}
	for _, folder := range folders {
		own, known := slugs[folder.Name()]
		if !known && !cursorNoPath.MatchString(folder.Name()) {
			continue
		}
		root := filepath.Join(projects, folder.Name(), "agent-transcripts")
		sessions, _ := os.ReadDir(root)
		for _, entry := range sessions {
			id := entry.Name()
			path := filepath.Join(root, id, id+".jsonl")
			info, err := os.Stat(path)
			if err != nil || info.Size() == 0 {
				continue
			}
			c := Candidate{Source: SourceCursor, ID: id, Path: path, ModTime: info.ModTime(), Own: own}
			if other, ok := found[id]; ok {
				if other.ModTime.After(c.ModTime) {
					c, other = other, c
				}
				c.Own = c.Own || other.Own
			}
			found[id] = c
		}
	}
	var all []Candidate
	for _, c := range found {
		all = append(all, c)
	}
	return all
}

// cursorCopies finds every file of a session, in whichever project folder it
// is. Of two copies the one written last has all the other one has.
func cursorCopies(path string) (main string, children []string) {
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	folders := []string{filepath.Dir(path)}
	if transcripts := filepath.Dir(folders[0]); filepath.Base(transcripts) == "agent-transcripts" {
		projects := filepath.Dir(filepath.Dir(transcripts))
		entries, _ := os.ReadDir(projects)
		for _, entry := range entries {
			if folder := filepath.Join(projects, entry.Name(), "agent-transcripts", id); folder != folders[0] {
				folders = append(folders, folder)
			}
		}
	}
	newest := map[string]string{}
	keep := func(candidate string) {
		info, err := os.Stat(candidate)
		if err != nil {
			return
		}
		name := filepath.Base(candidate)
		if other, err := os.Stat(newest[name]); err != nil || info.ModTime().After(other.ModTime()) {
			newest[name] = candidate
		}
	}
	for _, folder := range folders {
		keep(filepath.Join(folder, id+".jsonl"))
	}
	main = firstOf(newest[id+".jsonl"], path)
	newest = map[string]string{}
	for _, folder := range folders {
		entries, _ := os.ReadDir(filepath.Join(folder, "subagents"))
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".jsonl") {
				keep(filepath.Join(folder, "subagents", entry.Name()))
			}
		}
	}
	for _, child := range newest {
		children = append(children, child)
	}
	sort.Strings(children)
	return main, children
}

func loadCursor(ctx context.Context, path string) (*Session, error) {
	path, children := cursorCopies(path)
	main, err := readCursor(ctx, path)
	if err != nil {
		return nil, err
	}
	s := newSession(SourceCursor, main.id, path)
	s.Unconfirmed = true
	logs := []*cursorLog{main}
	changed := map[string]time.Time{}
	for _, child := range children {
		if info, err := os.Stat(child); err == nil {
			changed[child] = info.ModTime()
		}
	}
	sort.SliceStable(children, func(i, j int) bool { return changed[children[i]].After(changed[children[j]]) })
	for _, child := range children {
		log, err := readCursor(ctx, child)
		switch {
		case err == nil:
			logs = append(logs, log)
		case ctx.Err() != nil:
			s.Unfinished++
		default:
			s.Skipped++
		}
	}
	// The file name is all that links a sub-agent to its parent; the call that
	// started it is the one with the same task text.
	type start struct {
		log, call int
	}
	started := map[string][]start{}
	for i, log := range logs {
		for j, call := range log.calls {
			if call.block.Name == "Task" {
				task := strings.Join(strings.Fields(call.block.Input.Prompt), " ")
				started[task] = append(started[task], start{i, j})
			}
		}
	}
	workspace := cursorWorkspace(logs)
	before := map[int]time.Time{} // main's Task call -> when its sub-agent was running at the latest
	begun := make([]time.Time, len(logs))
	s.Agents = []Agent{{Name: "main", Main: true}}
	for i, log := range logs[1:] {
		agent := Agent{ID: log.id}
		if from := started[log.prompt]; log.prompt != "" && len(from) == 1 {
			call := from[0]
			agent.Name = logs[call.log].calls[call.call].block.Input.Description
			if at := log.start(); call.log == 0 && !at.IsZero() {
				// Times have no seconds. The order of main's calls settles what
				// happened first within a minute.
				at = at.Add(time.Duration(call.call+1) * time.Microsecond)
				begun[i+1], before[call.call] = at, at
			}
		}
		s.addAgent(agent)
	}
	for i, log := range logs {
		s.cursorTouches(log, i, workspace, begun[i], before)
	}
	s.finish()
	return s, nil
}

func readCursor(ctx context.Context, path string) (*cursorLog, error) {
	log := &cursorLog{path: path, id: strings.TrimSuffix(filepath.Base(path), ".jsonl"), turns: []time.Time{{}}}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	log.mod = info.ModTime()
	first := true
	err = eachLine(ctx, path, func(line []byte) {
		var record cursorRecord
		if json.Unmarshal(line, &record) != nil {
			log.bad++
			return
		}
		var blocks []cursorBlock
		if json.Unmarshal(record.Message.Content, &blocks) != nil {
			return
		}
		for _, block := range blocks {
			switch {
			case block.Type == "tool_use" && record.Role == "assistant":
				log.calls = append(log.calls, cursorCall{block, len(log.turns) - 1})
			case block.Type == "text" && record.Role == "user":
				if at, ok := cursorClock(block.Text); ok && !at.Before(log.turns[len(log.turns)-1]) && !at.After(log.mod.Add(time.Minute)) {
					log.turns = append(log.turns, at)
				}
				if first {
					if m := cursorQuery.FindStringSubmatch(block.Text); m != nil {
						log.prompt, first = strings.Join(strings.Fields(m[1]), " "), false
					}
				}
			}
		}
	})
	return log, err
}

// start is the first time the transcript gives, zero when it gives none.
func (l *cursorLog) start() time.Time {
	if len(l.turns) > 1 {
		return l.turns[1]
	}
	return time.Time{}
}

// cursorWorkspace recovers the directory the project folder is named after.
// The name cannot be turned back into a path, so it is matched against the
// parents of the paths the agents used.
func cursorWorkspace(logs []*cursorLog) string {
	for _, log := range logs {
		slug := ""
		for dir := filepath.Dir(log.path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if filepath.Base(dir) == "agent-transcripts" {
				slug = filepath.Base(filepath.Dir(dir))
				break
			}
		}
		if slug == "" || cursorNoPath.MatchString(slug) {
			continue
		}
		seen := map[string]bool{}
		for _, call := range log.calls {
			for _, path := range []string{call.block.Input.WorkingDirectory, call.block.Input.Path} {
				if !filepath.IsAbs(path) {
					continue
				}
				for dir := filepath.Clean(path); !seen[dir]; dir = filepath.Dir(dir) {
					seen[dir] = true
					if cursorSlug(dir) == slug {
						return dir
					}
				}
			}
		}
	}
	return ""
}

// cursorTouches turns one agent's calls into touches. A call happened between
// its turn's message and the next one, or the last write of the file.
func (s *Session) cursorTouches(log *cursorLog, agent int, dir string, begun time.Time, before map[int]time.Time) {
	who := &s.Agents[agent]
	who.saw(log.start())
	who.saw(log.mod)
	s.Skipped += log.bad
	for i, call := range log.calls {
		block := call.block
		if block.Name == "Shell" && block.Input.WorkingDirectory != "" {
			dir = block.Input.WorkingDirectory
		}
		touches := s.cursorTouch(block, dir)
		if block.Name == "Shell" {
			// The shell keeps its directory from one call to the next.
			if to := cdBefore(block.Input.Command); strings.HasPrefix(to, "~") {
				home, _ := os.UserHomeDir()
				dir = filepath.Join(home, to[1:])
			} else if to != "" {
				dir = absDir(dir, to)
			}
		}
		at, from, until := log.turns[call.turn], log.turns[call.turn], log.mod
		if call.turn+1 < len(log.turns) {
			until = log.turns[call.turn+1].Add(time.Minute)
		}
		if at.IsZero() {
			// No time in the file: it was written last at, and began unknown.
			at, from = firstTime(log.start(), log.mod), time.Unix(0, 0)
		}
		if begun.After(from) {
			from = begun
		}
		if agent == 0 {
			for j := i + 1; j < len(log.calls); j++ {
				if started, ok := before[j]; ok {
					if started = started.Add(-time.Nanosecond); started.Before(until) {
						until = started
					}
					break
				}
			}
		}
		at = at.Add(time.Duration(i) * time.Microsecond) // keeps the calls in order
		for _, touch := range touches {
			touch.Dir, touch.Agent, touch.At, touch.From, touch.Until = absDir(dir, touch.Dir), agent, at, from, until
			s.Touches = append(s.Touches, touch)
		}
	}
}

func firstTime(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value
		}
	}
	return time.Time{}
}

func (s *Session) cursorTouch(block cursorBlock, dir string) []Touch {
	in := block.Input
	switch block.Name {
	case "Read", "ReadFile":
		return []Touch{{Path: in.Path, Kind: Opened}}
	case "StrReplace", "Write", "Delete":
		if in.Path == "" {
			return nil // Cursor rejects such a call
		}
		return []Touch{{Path: in.Path, Kind: Edited, Removed: in.OldString, Added: in.NewString, Whole: block.Name != "StrReplace"}}
	case "Grep", "rg":
		if in.Path != "" {
			return []Touch{{Path: in.Path, Kind: Named, MustExist: true}}
		}
	case "Shell":
		return s.shell(in.Command, dir)
	default:
		if !cursorNoFiles[block.Name] {
			s.Unread[block.Name]++
		}
	}
	return nil
}
