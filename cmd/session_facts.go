package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"codemap/session"
)

const (
	// compactFactsRows bounds each list shown after a compaction. The agent
	// rereads the block on every later request.
	compactFactsRows = 6
	// compactStaleRows is lower: in replayed sessions about one row in five was
	// a file the agent went back to, and the newest ones most often.
	compactStaleRows = 3
	// compactFactsLimit bounds reading the transcript: the tree must still
	// fit in the hook's time.
	compactFactsLimit = 4 * time.Second
	// compactFactsBytes keeps the facts from crowding out the tree.
	compactFactsBytes = 3500
	// sessionEditors bounds the agents named beside one file, newest first.
	sessionEditors = 3
	// compactFactsRepos bounds a session that edited several repositories
	// under one parent directory.
	compactFactsRepos = 3
)

// sessionStartPayload is what a host says about why a session starts.
type sessionStartPayload struct {
	Source         string `json:"source"`
	TranscriptPath string `json:"transcript_path"`
	// AgentID is set when it is a sub-agent whose context was compacted. Claude
	// Code still sends the main agent's transcript then.
	AgentID string `json:"agent_id"`
}

func afterCompaction(payload []byte) bool {
	var start sessionStartPayload
	return json.Unmarshal(payload, &start) == nil && start.Source == "compact"
}

// startCompactFacts reads the session behind a compaction while the hook
// builds the tree. The returned function waits for the text, "" when this is
// not a compaction or the session edited nothing here. It only states what the
// transcript records; files worth checking stay in `codemap session`.
func startCompactFacts(ctx context.Context, payload []byte, roots []string) func() string {
	var start sessionStartPayload
	if json.Unmarshal(payload, &start) != nil || start.Source != "compact" {
		return func() string { return "" }
	}
	if start.TranscriptPath == "" {
		return func() string { return "ℹ️  No session map: the host sent no transcript path\n\n" }
	}
	limit := compactFactsLimit
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	done := make(chan string, 1)
	go func() { done <- compactFacts(ctx, limit, start, roots) }()
	return func() string {
		defer cancel()
		return awaitCompactFacts(ctx, done, limit)
	}
}

// awaitCompactFacts prefers facts that were ready in time over saying that time
// ran out: the tree can take longer than the limit, and a select with both
// ready picks either.
func awaitCompactFacts(ctx context.Context, done <-chan string, limit time.Duration) string {
	select {
	case facts := <-done:
		return facts
	default:
	}
	select {
	case facts := <-done:
		return facts
	case <-ctx.Done():
		return fmt.Sprintf("ℹ️  No session map: the transcript took longer than %s to read; run `codemap session` for what this session edited\n\n", limit.Round(100*time.Millisecond))
	}
}

func compactFacts(ctx context.Context, limit time.Duration, start sessionStartPayload, roots []string) string {
	// The rest of the time is for git and the disk. A session too long to read
	// in full still gets a map of its newest sub-agents.
	readCtx, cancel := context.WithTimeout(ctx, limit*6/10)
	s, err := session.Open(readCtx, start.TranscriptPath)
	late := readCtx.Err() != nil
	cancel()
	if err != nil && late {
		return "ℹ️  No session map: the transcript took too long to read; run `codemap session` for what this session edited\n\n"
	}
	if err != nil {
		return "ℹ️  No session map: the transcript could not be read; run `codemap session --list`\n\n"
	}
	var out strings.Builder
	shown := 0
	for _, root := range roots {
		// With several roots, ask git for worktrees only where there is an edit.
		if ctx.Err() != nil || (len(roots) > 1 && !session.Edits(s, []session.Worktree{{Path: root}})) {
			continue
		}
		m := session.Build(ctx, s, session.Worktrees(ctx, root))
		who := "main is this conversation, other names are its sub-agents"
		if start.AgentID != "" {
			name, ok := m.Of(start.AgentID)
			if ok {
				who = fmt.Sprintf("you are the sub-agent %q, main is the conversation that started you", name)
			} else if s.Source == session.SourceClaude {
				continue // main's edits would read as this sub-agent's own
			}
		}
		if len(m.Edits) == 0 && len(m.Stale) == 0 && len(m.Failed) == 0 {
			continue
		}
		if shown++; shown > compactFactsRepos {
			fmt.Fprintln(&out, "More repositories were edited: run `codemap session` in each")
			break
		}
		if shown == 1 {
			fmt.Fprintf(&out, "🧭 This conversation was just compacted. What its transcript records (%s):\n", who)
		}
		if len(roots) > 1 {
			fmt.Fprintf(&out, "In %s:\n", printable(filepath.Base(root)))
		}
		for i := range m.Edits {
			m.Edits[i].BeforeCompaction = false // true of every row here
		}
		WriteSessionFacts(&out, m, compactFactsRows, compactStaleRows)
	}
	if shown == 0 {
		return ""
	}
	if s.Unfinished > 0 {
		fmt.Fprintf(&out, "Not read in time: %s of %d, whose edits are missing here; run `codemap session` for all\n", Count(s.Unfinished, "sub-agent"), s.Unfinished+len(s.Agents)-1)
	}
	facts := cutAtLine(out.String(), compactFactsBytes, "... (cut: run `codemap session` for the rest)\n")
	return facts + "Next: open a file again before relying on it; `codemap session` also lists unedited files that use a changed name\n\n"
}

// WriteSessionHeader says which session a map is of and how it was picked.
func WriteSessionHeader(w io.Writer, m *session.Map, picked string) {
	if m.Source == session.SourceGit {
		fmt.Fprintf(w, "=== Changes since %s (from git; no transcript, so who edited or opened a file is unknown) ===\n", printable(m.ID))
		return
	}
	trees, compactions := map[string]bool{}, 0
	for _, edit := range m.Edits {
		trees[edit.Worktree] = true
	}
	for _, agent := range m.Agents {
		compactions += agent.Compactions
	}
	compacted := Count(compactions, "compaction")
	if m.Source == session.SourceCursor {
		compacted = "compactions not recorded"
	}
	fmt.Fprintf(w, "=== Session map: %s %.8s · %s to %s · %s · edits in %s · %s ===\n", m.Source, printable(m.ID),
		Clock(m.Start, time.Time{}), Clock(m.Last, m.Start), Count(len(m.Agents), "agent"), Count(len(trees), "worktree"), compacted)
	fmt.Fprintf(w, "Picked by: %s\n", picked)
}

// WriteSessionFacts prints what the transcript and the disk record: edits,
// out-of-date views, worktree copies that differ, and unexplained changes.
func WriteSessionFacts(w io.Writer, m *session.Map, rows, staleRows int) {
	git := m.Source == session.SourceGit
	more := func(total, rows int) {
		if total > rows {
			fmt.Fprintf(w, "  ... %d more: codemap session --all\n", total-rows)
		}
	}
	inTree := func(name string) string {
		if name == "" {
			return ""
		}
		for _, tree := range m.Worktrees {
			if tree.Gone && tree.Name == name {
				return " [removed worktree " + printable(name) + "]"
			}
		}
		return " [worktree " + printable(name) + "]"
	}
	if len(m.Edits) == 0 {
		fmt.Fprintf(w, "Edited: no edit recorded in this repository; %s opened\n", Count(m.Opened, "file"))
	} else {
		fmt.Fprintf(w, "Edited: %s\n", Count(len(m.Edits), "file"))
	}
	for _, edit := range m.Edits[:min(len(m.Edits), rows)] {
		line := "  " + printable(edit.Path) + inTree(edit.Worktree)
		if !git {
			var by []string
			editors := append([]session.Editor(nil), edit.By...)
			sort.SliceStable(editors, func(i, j int) bool { return editors[i].Last.After(editors[j].Last) })
			for _, e := range editors[:min(len(editors), sessionEditors)] {
				by = append(by, fmt.Sprintf("%s x%d %s", printable(e.Agent), e.Edits, SessionClock(m, e.Last)))
			}
			line += "  " + strings.Join(by, ", ")
			if n := len(editors) - sessionEditors; n > 0 {
				line += fmt.Sprintf(" +%s", Count(n, "agent"))
			}
		}
		if edit.Gone {
			line += " · no longer on disk"
		}
		if edit.Undone {
			line += " · no edit left: the file is as it was before this session"
		}
		if edit.BeforeCompaction {
			line += " · main has not opened it since its context was compacted"
		}
		fmt.Fprintln(w, line)
	}
	more(len(m.Edits), rows)
	if m.Ignored > 0 {
		fmt.Fprintf(w, "Left out: %s that git ignores\n", Count(m.Ignored, "edited file"))
	}

	if len(m.Stale) > 0 {
		fmt.Fprintln(w, "Out of date: changed by another agent after this one last opened it, while it was still working")
		for _, s := range m.Stale[:min(len(m.Stale), staleRows)] {
			fmt.Fprintf(w, "  %s%s  %s saw it %s, %s changed it %s\n", printable(s.Path), inTree(s.Worktree),
				printable(s.Agent), SessionClock(m, s.Seen), printable(s.ChangedBy), SessionClock(m, s.Changed))
		}
		more(len(m.Stale), staleRows)
	}
	if len(m.Failed) > 0 {
		fmt.Fprintln(w, "Edit failed, and no edit of the file is recorded after it")
		for _, f := range m.Failed[:min(len(m.Failed), staleRows)] {
			fmt.Fprintf(w, "  %s%s  %s %s\n", printable(f.Path), inTree(f.Worktree), printable(f.Agent), SessionClock(m, f.At))
		}
		more(len(m.Failed), staleRows)
	}
	if len(m.Overlaps) > 0 {
		fmt.Fprintln(w, "Edited in more than one worktree, and the copies differ now")
		for _, o := range m.Overlaps[:min(len(m.Overlaps), rows)] {
			var names []string
			for _, name := range o.Worktrees {
				if name == "" {
					name = "this checkout"
				}
				names = append(names, printable(name))
			}
			fmt.Fprintf(w, "  %s  %s\n", printable(o.Path), strings.Join(names, ", "))
		}
		more(len(m.Overlaps), rows)
	}
	if len(m.Unattributed) > 0 {
		fmt.Fprintln(w, "Changed on disk since the start, with no edit recorded (a script, a person or another session)")
		for _, path := range m.Unattributed[:min(len(m.Unattributed), rows)] {
			fmt.Fprintf(w, "  %s\n", printable(path))
		}
		more(len(m.Unattributed), rows)
	}
}

// Count writes a number with its noun: "1 file", "2 files".
func Count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// Clock prints a local time, with the date when it is not the day of ref.
func Clock(at, ref time.Time) string {
	if at.IsZero() {
		return "unknown time"
	}
	at = at.Local()
	if ref = ref.Local(); at.YearDay() == ref.YearDay() && at.Year() == ref.Year() {
		return at.Format("15:04")
	}
	return at.Format("Jan 2 15:04")
}

// SessionClock is Clock for a call in m's session, marked when the transcript
// gives only the time of the message the agent was working on.
func SessionClock(m *session.Map, at time.Time) string {
	if m.Unconfirmed {
		return "~" + Clock(at, m.Last)
	}
	return Clock(at, m.Last)
}

// printable quotes a name that would break a line or hide text.
func printable(name string) string {
	if strings.ContainsFunc(name, unicode.IsControl) {
		return strconv.Quote(name)
	}
	return name
}
