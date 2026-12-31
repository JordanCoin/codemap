package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func cursorUser(clock, text string) string {
	body := "<user_query>\n" + text + "\n</user_query>"
	if clock != "" {
		body = "<timestamp>Friday, Jan 2, 2026, " + clock + "</timestamp>\n" + body
	}
	return cursorLine("user", map[string]any{"type": "text", "text": body})
}

func cursorTool(name string, input map[string]any) string {
	return cursorLine("assistant", map[string]any{"type": "tool_use", "name": name, "input": input})
}

func cursorLine(role string, block map[string]any) string {
	line, _ := json.Marshal(map[string]any{"role": role, "message": map[string]any{"content": []any{block}}})
	return string(line) + "\n"
}

func cursorFile(t *testing.T, home, slug, id, child, body string, changed time.Time) string {
	t.Helper()
	path := filepath.Join(home, "projects", slug, "agent-transcripts", id, id+".jsonl")
	if child != "" {
		path = filepath.Join(filepath.Dir(path), "subagents", child+".jsonl")
	}
	write(t, path, body)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCursorSessionWithSubagents(t *testing.T) {
	root, tree := fixtureRepo(t)
	home, slug := t.TempDir(), cursorSlug(root)
	in := func(name string) string { return filepath.Join(root, name) }
	end := time.Date(2026, 1, 2, 18, 0, 0, 0, time.UTC)

	main := cursorUser("10:00 AM (UTC-5)", "change the parser") +
		cursorTool("Read", map[string]any{"path": in("parse.go"), "limit": 10}) +
		cursorTool("ReadFile", map[string]any{"path": in("a.go")}) +
		cursorTool("Task", map[string]any{"description": "Rename hook", "prompt": "Rename   parseHook\nplease"}) +
		cursorTool("StrReplace", map[string]any{"old_string": "x", "new_string": "y"}) +
		cursorTool("Shell", map[string]any{"command": "cat b.go"}) +
		cursorTool("Shell", map[string]any{"command": "cat other.go", "working_directory": tree}) +
		cursorTool("NewTool", map[string]any{}) +
		cursorUser("12:30 PM (UTC-5)", "now finish") +
		cursorTool("Delete", map[string]any{"path": in("c.go")}) +
		"not json\n"
	path := cursorFile(t, home, slug, "agent-main", "", main, end)
	cursorFile(t, home, slug, "agent-main", "child-1",
		cursorUser("4:00 PM (UTC)", "Rename parseHook please")+
			cursorTool("StrReplace", map[string]any{"path": in("parse.go"), "old_string": "func parseHook(", "new_string": "func parseInput("})+
			cursorTool("Write", map[string]any{"path": in("a.go"), "contents": "package p\n"}), end)
	// The same session under another folder: an older main, a sub-agent only
	// there, and an older copy of the first one.
	other := "somewhere-else"
	cursorFile(t, home, other, "agent-main", "", cursorUser("10:00 AM (UTC-5)", "change the parser"), end.Add(-time.Hour))
	cursorFile(t, home, other, "agent-main", "child-1", cursorTool("Write", map[string]any{"path": in("other.go")}), end.Add(-time.Hour))
	cursorFile(t, home, other, "agent-main", "child-2", cursorUser("", "no such task"), end)

	found := Find(Homes{Cursor: home}, []string{root})
	if len(found) != 1 || found[0].Source != SourceCursor || found[0].ID != "agent-main" || !found[0].Own {
		t.Fatalf("candidates = %+v", found)
	}
	s, err := found[0].Load()
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(context.Background(), path); err != nil || opened.Source != SourceCursor {
		t.Fatalf("Open = %+v, %v", opened, err)
	}
	if len(s.Agents) != 3 || s.Agents[1].Name != "Rename hook" && s.Agents[2].Name != "Rename hook" {
		t.Fatalf("agents = %+v", s.Agents)
	}
	if s.Skipped != 1 || !reflect.DeepEqual(s.Unread, map[string]int{"NewTool": 1}) {
		t.Errorf("skipped %d, unread %v", s.Skipped, s.Unread)
	}
	m := Build(context.Background(), s, []Worktree{{Path: root}, {Name: "wt-sub", Path: tree}})
	var edits []string
	for _, edit := range m.Edits {
		edits = append(edits, edit.Path+" "+edit.By[0].Agent)
	}
	if want := []string{"c.go main", "a.go Rename hook", "parse.go Rename hook"}; !reflect.DeepEqual(edits, want) {
		t.Errorf("edits = %q, want %q", edits, want)
	}
	var stale []string
	for _, row := range m.Stale {
		stale = append(stale, row.Agent+" "+row.Path)
	}
	if want := []string{"main a.go", "main parse.go"}; !reflect.DeepEqual(stale, want) {
		t.Errorf("stale = %q, want %q", stale, want)
	}
	if !m.Unconfirmed || !m.Start.Equal(time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("unconfirmed %v, start %v", m.Unconfirmed, m.Start)
	}
	where := map[string]string{}
	for _, touch := range s.Touches {
		if touch.Kind != Edited && touch.Agent == 0 {
			if abs, ok := touch.abs(); ok {
				where[filepath.Base(abs)] = filepath.Dir(abs)
			}
		}
	}
	if where["b.go"] != root || where["other.go"] != tree {
		t.Errorf("shell files looked up in %v", where)
	}
}

// Two agents at work in the same turn leave no order to read off.
func TestCursorClaimsNoOrderItCannotKnow(t *testing.T) {
	root, _ := fixtureRepo(t)
	home := t.TempDir()
	parse, b := filepath.Join(root, "parse.go"), filepath.Join(root, "b.go")
	end := time.Date(2026, 1, 2, 17, 0, 0, 0, time.UTC)
	path := cursorFile(t, home, cursorSlug(root), "one", "",
		cursorUser("3:00 PM (UTC)", "go")+
			cursorTool("Task", map[string]any{"description": "Edit it", "prompt": "edit"})+
			cursorTool("Read", map[string]any{"path": parse})+
			cursorTool("Read", map[string]any{"path": b}), end)
	cursorFile(t, home, cursorSlug(root), "one", "kid",
		cursorUser("3:00 PM (UTC)", "edit")+
			cursorTool("StrReplace", map[string]any{"path": parse, "old_string": "func parseHook(", "new_string": "func parseInput("}), end)
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	m := Build(context.Background(), s, []Worktree{{Path: root}})
	if len(m.Stale) != 0 {
		t.Errorf("stale = %+v", m.Stale)
	}
	m.FindChecks(context.Background(), []string{"parse.go", "a.go", "b.go"}, func(string) []string { return nil })
	if check := find(m.Checks, "b.go"); check == nil || check.Record != RecordOpened {
		t.Errorf("b.go = %+v", check)
	}
	if check := find(m.Checks, "a.go"); check == nil || check.Record != RecordNone {
		t.Errorf("a.go = %+v", check)
	}
}

func TestCursorClock(t *testing.T) {
	for zone, want := range map[string]string{"UTC": "14:05", "UTC-4": "18:05", "UTC+5:30": "08:35", "UTC-3:30": "17:35"} {
		at, ok := cursorClock(fmt.Sprintf("<timestamp>Tuesday, Mar 3, 2026, 2:05 PM (%s)</timestamp>", zone))
		if !ok || at.Format("15:04") != want {
			t.Errorf("%s = %v %v, want %s", zone, at, ok, want)
		}
	}
	if _, ok := cursorClock("<timestamp>soon</timestamp>"); ok {
		t.Error("read a time that is not there")
	}
}

func TestCursorFindsWindowsWithNoFolder(t *testing.T) {
	root, _ := fixtureRepo(t)
	home := t.TempDir()
	now := time.Now()
	body := strings.Repeat(cursorTool("Read", map[string]any{"path": filepath.Join(root, "a.go")}), 2)
	for _, folder := range []string{"empty-window", "1767000000000", "another-project"} {
		cursorFile(t, home, folder, "in-"+folder, "", body, now)
	}
	found := Find(Homes{Cursor: home}, []string{root})
	if len(found) != 2 {
		t.Fatalf("found %+v", found)
	}
	for _, c := range found {
		if c.Own || !c.Mentions([]string{root}) {
			t.Errorf("%s: own %v", c.ID, c.Own)
		}
	}
}
