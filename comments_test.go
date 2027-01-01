package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"codemap/scanner"
)

func commentsCommand(args []string, root string, stdout, stderr *bytes.Buffer) int {
	return runCommentsSubcommand(args, root, stdout, stderr)
}

func commentsJSON(t *testing.T, root string, args ...string) commentsReport {
	t.Helper()
	code, out, stderr := runSub(t, commentsCommand, root, append(args, "--json")...)
	var report commentsReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 0 {
		t.Fatalf("exit %d, %v\n%s%s", code, err, out, stderr)
	}
	return report
}

func TestCommentsPairsTheExcuseWithTheBannedSymbol(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json":    timerRules,
		"electron/renderer/app.ts":    "// TODO: far from any timer\nconst a = '// not a comment'\n\n\n// Layout is stale here,\n// so wait a frame.\nrequestAnimationFrame(f)\n",
		"electron/renderer/list.tsx":  "export const l = <div>{/* see https://example.com/1 */}</div>\nsetTimeout(f, 0) // for now\n",
		"electron/main/git.ts":        "export const status = () => 1\n// setTimeout is allowed here\nsetTimeout(status, 1)\n",
		"electron/main/native.swift":  "// x\n",
		"electron/renderer/evil.ts":   "/* HACK \u202e\x1b[31m */\n",
		"electron/renderer/zz_min.js": "// x\n" + strings.Repeat("a();", 5000) + "\n",
	})
	code, out, stderr := runSub(t, commentsCommand, root)
	for _, want := range []string{
		"=== Comments: 7 line(s) in 4 file(s), 6 without a URL ===",
		`  electron/renderer/app.ts:5 "Layout is stale here," next to requestAnimationFrame at line 7 (rule no-timers)`,
		`  electron/renderer/list.tsx:2 "for now" next to setTimeout at line 2 (rule no-timers)`,
		"Names a workaround:\n  electron/renderer/app.ts:1 \"TODO: far from any timer\"\n",
		"Not checked: 1 .swift file(s); 1 file(s) with a line over 16 KiB (first: electron/renderer/zz_min.js)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s%s", want, out, stderr)
		}
	}
	if code != 0 || strings.ContainsAny(out, "\x1b\u202e") || strings.Contains(out, "git.ts:2") || strings.Contains(out, "list.tsx:1") {
		t.Errorf("exit %d\n%q", code, out)
	}
}

func TestCommentsDiffListsOnlyAddedLines(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{
		"electron/renderer/app.ts": "// old one\nexport const app = 1\n// old two\n",
		"electron/main/a b.ts":     "export const x = 1\n",
	})
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "checkout", "-b", "feature")
	writeCheckFiles(t, root, map[string]string{
		// The added text looks like a patch header.
		"electron/renderer/app.ts": "// old one\n// HACK new\nexport const app = 1\n// old two\nconst s = `\n++ b/other.ts\n@@ -1 +1 @@\n`\n",
		"electron/main/a b.ts":     "export const x = 1 // FIXME spaced\n",
		"electron/main/new.go":     "//go:build linux\n\n// for now\npackage main\n",
	})
	runGitMainTestCmd(t, root, "mv", "electron/main/window.ts", "electron/main/win.ts")
	report := commentsJSON(t, root, "--diff")
	var got []string
	for _, marked := range report.Marked {
		got = append(got, marked.File+" "+marked.Text)
	}
	if want := "electron/main/a b.ts FIXME spaced|electron/main/new.go for now|electron/renderer/app.ts HACK new"; strings.Join(got, "|") != want || report.Lines != 3 || report.DiffRef != "main" {
		t.Errorf("got %q, %d line(s)", got, report.Lines)
	}
	if code, _, _ := runSub(t, commentsCommand, root, "--ref", "main"); code != 2 {
		t.Errorf("--ref alone: exit %d, want 2", code)
	}
	if out, _, err := runCodemapWithInput("", "-C", root, "comments", "--diff"); err != nil || !strings.Contains(out, "=== Comments added since main (") {
		t.Errorf("dispatch: %v\n%s", err, out)
	}
}

func TestAddedPartKeepsTheNumbers(t *testing.T) {
	comment := scanner.Comment{File: "a.go", Line: 4, Lines: []string{"// a", "// b", "// c"}}
	if part, ok := addedPart(comment, map[int]bool{5: true}); !ok || part.Line != 5 || len(part.Lines) != 1 {
		t.Errorf("part = %+v", part)
	}
	if _, ok := addedPart(comment, map[int]bool{9: true}); ok {
		t.Error("an untouched comment was kept")
	}
}

func TestCommentsSaysWhatItDidNotRead(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{"src/T.vue": "<script>\n// HACK\n</script>\n"})
	if got := strings.Join(commentsJSON(t, root).NotChecked, "|"); !strings.Contains(got, "1 .vue file(s)") {
		t.Errorf("vue: not checked %q", got)
	}
	writeCheckFiles(t, root, map[string]string{".codemap/config.json": `{"max_files": 1}`})
	if got := strings.Join(commentsJSON(t, root).NotChecked, "|"); !strings.Contains(got, "files, past max_files") {
		t.Errorf("max_files: not checked %q", got)
	}
}
