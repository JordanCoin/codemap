// Package session reads what coding agents did in one session (which files
// each agent opened, named or edited, and when) from the transcripts Claude
// Code, Codex and Cursor keep on disk. It reports only what a transcript records: a
// file with no record is unknown, not unopened.
package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Kind is how strongly a record says an agent dealt with a file.
type Kind string

const (
	// Named: a search or command named the file without showing its content.
	Named Kind = "named"
	// Opened: a read tool or a command such as cat or sed -n showed content.
	Opened Kind = "opened"
	// Edited: an edit tool or a command such as sed -i wrote the file.
	Edited Kind = "edited"
)

const (
	SourceClaude = "claude"
	SourceCodex  = "codex"
	SourceCursor = "cursor"
	SourceGit    = "git"
)

// Touch is one record of one agent and one file.
type Touch struct {
	Path  string // absolute, or relative to the agent's directory at the time
	Dir   string // the agent's directory at the time
	Kind  Kind
	Agent int // index into Session.Agents
	At    time.Time
	// From and Until bound the time when the transcript does not give it to the
	// second; both are zero when At is exact.
	From, Until time.Time
	// Compactions is how many times the agent's context had been compacted.
	Compactions int
	// Removed and Added hold the text an edit tool replaced and wrote. Both
	// are empty when the transcript does not say (a whole-file write, a shell
	// command), and Whole tells the two cases apart from an empty edit.
	Removed, Added string
	Whole          bool
	// Shell marks a touch inferred from a command line.
	Shell bool
	// MustExist drops the touch unless the path is a file: shell words are
	// only candidates.
	MustExist bool
	// Tree: the command takes directories whole, as rm -r and mv do.
	Tree bool
	// To is where mv put Path, when that is known.
	To string
	// Glob: Path is a pattern whose files only the shell knew.
	Glob bool
	call string // tool call id
}

// AddedTree is a git worktree add the session ran in Dir.
type AddedTree struct{ Path, Dir string }

// Agent is one context window: the main agent or a sub-agent.
type Agent struct {
	ID          string    `json:"id,omitempty"`
	Name        string    `json:"name"`
	Main        bool      `json:"main,omitempty"`
	Compactions int       `json:"compactions,omitempty"`
	Worktree    string    `json:"worktree,omitempty"`
	Start       time.Time `json:"start"`
	Last        time.Time `json:"last"`
}

// Session is everything the transcripts of one session record about files.
type Session struct {
	Source  string
	ID      string
	Path    string
	Agents  []Agent
	Touches []Touch
	// Failed are the edits that an error or the person stopped (Claude Code only).
	Failed []Touch
	// Unread counts tool calls, by tool, whose file use codemap cannot see.
	Unread map[string]int
	// Scripts counts commands (python -c, node <<EOF, sed -i *.go) that write files
	// codemap could not name.
	Scripts int
	// Missing counts sub-agents the transcript says were started and whose own
	// transcript is not on disk.
	Missing int
	// Unfinished counts sub-agent transcripts left unread when time ran out.
	Unfinished int
	// Unconfirmed: edits are requests, with no record of which succeeded.
	Unconfirmed bool
	// Added are the directories git worktree add was given, in order.
	Added []AddedTree
	// Skipped counts transcript lines that could not be parsed, and sub-agent
	// transcripts that could not be read.
	Skipped int

	seen    map[string]bool // tool call ids; a forked transcript repeats its parent's
	child   bool            // read on its own, to be joined to its parent
	started map[string]bool // Codex threads this session spawned
}

func newSession(source, id, path string) *Session {
	return &Session{Source: source, ID: id, Path: path, Unread: map[string]int{}, seen: map[string]bool{}, started: map[string]bool{}}
}

// Start and Last bound the recorded activity.
func (s *Session) Start() time.Time {
	var start time.Time
	for _, a := range s.Agents {
		if !a.Start.IsZero() && (start.IsZero() || a.Start.Before(start)) {
			start = a.Start
		}
	}
	return start
}

func (s *Session) Last() time.Time {
	var last time.Time
	for _, a := range s.Agents {
		if a.Last.After(last) {
			last = a.Last
		}
	}
	return last
}

func (a *Agent) saw(at time.Time) {
	if at.IsZero() {
		return
	}
	if a.Start.IsZero() || at.Before(a.Start) {
		a.Start = at
	}
	if at.After(a.Last) {
		a.Last = at
	}
}

// finish drops failed calls and orders what is left.
func (s *Session) finish() {
	sort.SliceStable(s.Touches, func(i, j int) bool { return s.Touches[i].At.Before(s.Touches[j].At) })
}

// Candidate is a transcript that may belong to a repository.
type Candidate struct {
	Source  string
	ID      string
	Path    string
	ModTime time.Time
	// Own: started in the directory asked about, not in a parent of it.
	Own bool
}

// Load reads a candidate and every sub-agent transcript that hangs off it.
func (c Candidate) Load() (*Session, error) {
	ctx := context.Background()
	switch c.Source {
	case SourceCodex:
		return loadCodex(ctx, c.Path)
	case SourceCursor:
		return loadCursor(ctx, c.Path)
	}
	return loadClaude(ctx, c.Path)
}

// Open reads the transcript at path, whichever agent wrote it. When ctx ends
// it returns the main agent and the sub-agents read so far, newest first, and
// counts the others in Unfinished; it fails when even the main agent's own
// transcript was not read to the end.
func Open(ctx context.Context, path string) (*Session, error) {
	line, err := firstLine(path)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(line, []byte(`"session_meta"`)) {
		return loadCodex(ctx, path)
	}
	var head cursorRecord
	if json.Unmarshal(line, &head) == nil && head.Role != "" && head.Type == "" {
		return loadCursor(ctx, path)
	}
	return loadClaude(ctx, path)
}

// Homes are the directories the agents keep their state in.
type Homes struct{ Claude, Codex, Cursor string }

// DefaultHomes honours the variables each agent uses to move its directory.
func DefaultHomes(getenv func(string) string) Homes {
	home, _ := os.UserHomeDir()
	pick := func(env, dir string) string {
		if value := getenv(env); env != "" && value != "" {
			return value
		}
		if home == "" {
			return ""
		}
		return filepath.Join(home, dir)
	}
	return Homes{Claude: pick("CLAUDE_CONFIG_DIR", ".claude"), Codex: pick("CODEX_HOME", ".codex"), Cursor: pick("", ".cursor")}
}

// Find lists the transcripts started in any of dirs or a parent of one,
// newest first. A session started above the repository may still have worked
// in it, so the caller checks what a transcript touched.
func Find(homes Homes, dirs []string) []Candidate {
	all := map[string]bool{} // directory -> asked about, not a parent
	for _, dir := range dirs {
		all[filepath.Clean(dir)] = true
	}
	for _, dir := range dirs {
		for dir = filepath.Clean(dir); ; {
			if _, known := all[dir]; !known {
				all[dir] = false
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	found := append(findClaude(homes.Claude, all), findCodex(homes.Codex, all)...)
	found = append(found, findCursor(homes.Cursor, all)...)
	sort.Slice(found, func(i, j int) bool {
		if !found[i].ModTime.Equal(found[j].ModTime) {
			return found[i].ModTime.After(found[j].ModTime)
		}
		return found[i].Path < found[j].Path
	})
	return found
}

// Mentions reports whether a transcript holds any of the paths as text. It is
// a cheap test for whether a session started in a parent directory worked in
// the repository; one that only ever used relative paths is missed.
func (c Candidate) Mentions(paths []string) bool {
	f, err := os.Open(c.Path)
	if err != nil {
		return false
	}
	defer f.Close()
	var needles [][]byte
	longest := 0
	for _, path := range paths {
		quoted, _ := json.Marshal(path)
		needle := bytes.Trim(quoted, `"`)
		needles = append(needles, needle)
		longest = max(longest, len(needle))
	}
	buf := make([]byte, 1<<20+longest)
	kept := 0
	for {
		n, err := f.Read(buf[kept:])
		window := buf[:kept+n]
		for _, needle := range needles {
			if bytes.Contains(window, needle) {
				return true
			}
		}
		if err != nil {
			return false
		}
		kept = copy(buf, window[max(0, len(window)-longest):])
	}
}

func firstLine(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err == io.EOF {
		err = nil
	}
	return line, err
}

// eachLine calls fn for every non-empty line, however long: one tool result
// can be megabytes.
func eachLine(ctx context.Context, path string, fn func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 1<<20)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := reader.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			fn(line)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
