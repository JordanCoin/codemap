package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"codemap/scanner"
)

const electronRules = `{
  "layers": [
    {"name": "main", "paths": ["electron/main/**"]},
    {"name": "renderer", "paths": ["electron/renderer/**"]}
  ],
  "forbid": [{"from": "renderer", "to": "main", "transitive": true, "reason": "git blocks the renderer thread"}],
  "ignore_tests": true
}`

func checkCommand(args []string, root string, stdout, stderr *bytes.Buffer) int {
	return runCheckSubcommand(args, root, stdout, stderr)
}

func checkJSON(t *testing.T, root string, args ...string) (int, checkReport) {
	t.Helper()
	code, out, stderr := runSub(t, checkCommand, root, append(args, "--json")...)
	var report checkReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("not JSON: %v\n%s%s", err, out, stderr)
	}
	return code, report
}

func porcelain(t *testing.T, root string) string {
	t.Helper()
	command := exec.Command("git", "status", "--porcelain")
	command.Dir = root
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestCheckPrintsTheChainThroughAliasAndReexport(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules})

	code, out, stderr := runSub(t, checkCommand, root)
	if code != checkExitViolation {
		t.Errorf("exit = %d, want 1\n%s%s", code, out, stderr)
	}
	for _, want := range []string{
		"FAIL renderer -> main: electron/renderer/app.ts reaches electron/main/git.ts through 1 other file(s)",
		"  chain: electron/renderer/app.ts:2 -> electron/shared/ipc.ts:1 -> electron/main/git.ts",
		"  rule: renderer -> main, transitive (git blocks the renderer thread)",
		"FAIL: 1 violation(s). Rules: 1 import (1 transitive), 0 symbol.",
		"Coverage: complete",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// The same rule without transitive is about app.ts's own imports.
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": strings.Replace(electronRules, `"transitive": true, `, "", 1)})
	if code, out, _ = runSub(t, checkCommand, root, "--strict"); code != checkExitPass || !strings.Contains(out, "PASS: 0 violation(s). Rules: 1 import (0 transitive), 0 symbol.") {
		t.Errorf("direct rule: exit %d\n%s", code, out)
	}
	writeCheckFiles(t, root, map[string]string{"electron/renderer/app.ts": "import type { status } from '../main/git'\n"})
	if code, out, _ = runSub(t, checkCommand, root); code != checkExitViolation || !strings.Contains(out, "FAIL renderer -> main: electron/renderer/app.ts:1 imports electron/main/git.ts (type-only)") {
		t.Errorf("direct violation: exit %d\n%s", code, out)
	}
}

func TestCheckGoPackageIsOneViolation(t *testing.T) {
	if !scanner.NewAstGrepAnalyzer().Available() {
		t.Skip("ast-grep not available")
	}
	root := t.TempDir()
	writeCheckFiles(t, root, map[string]string{
		"go.mod":                   "module example.com/m\n",
		"store/a.go":               "package store\n\nconst A = 1\n",
		"store/b.go":               "package store\n\nconst B = 1\n",
		"domain/d.go":              "package domain\n\nimport \"example.com/m/store\"\n\nconst D = store.A\n",
		".codemap/boundaries.json": `{"layers":[{"name":"domain","paths":["domain"]},{"name":"store","paths":["store"]}],"forbid":[{"from":"domain","to":"store"}]}`,
	})
	code, report := checkJSON(t, root)
	if code != checkExitViolation || len(report.Violations) != 1 {
		t.Fatalf("exit %d, %+v, want one violation for one import", code, report)
	}
	if v := report.Violations[0]; v.To != "store/" || v.Package != "example.com/m/store" || v.Line != 3 || !v.Direct {
		t.Errorf("violation = %+v", v)
	}
	if report.Schema != checkSchema || report.Status != "fail" || report.Edges != 1 || report.Files != 1 || report.Outside != 2 {
		t.Errorf("report = %+v", report)
	}
}

func TestCheckDiffReportsOnlyNewViolations(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules})
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "checkout", "-b", "feature")

	// The old violation is there, moved down a line and renamed.
	runGitMainTestCmd(t, root, "mv", "electron/renderer/app.ts", "electron/renderer/shell.ts")
	writeCheckFiles(t, root, map[string]string{"electron/renderer/shell.ts": "// app\n// moved\nimport { status } from '@shared/ipc'\nexport const app = status\n"})
	runGitMainTestCmd(t, root, "add", "-A")
	before := porcelain(t, root)
	code, report := checkJSON(t, root, "--diff")
	if code != checkExitPass || report.Status != "pass" || len(report.Violations) != 0 || len(report.Preexisting) != 1 || report.DiffRef != "main" {
		t.Errorf("old violation only: exit %d, %+v", code, report)
	}
	if after := porcelain(t, root); after != before {
		t.Errorf("--diff changed the checkout or index:\nbefore %q\nafter  %q", before, after)
	}

	// format.ts was harmless. The file that now breaks the rule, list.tsx, is
	// not in the diff at all: only the graph shows it.
	writeCheckFiles(t, root, map[string]string{"electron/shared/format.ts": "export { status as f } from '../main/git'\n"})
	code, report = checkJSON(t, root, "--diff", "--ref", "main")
	if code != checkExitViolation || len(report.Violations) != 1 || report.Violations[0].From != "electron/renderer/list.tsx" || len(report.Preexisting) != 1 {
		t.Errorf("new violation: exit %d, %+v", code, report)
	}
	_, out, _ := runSub(t, checkCommand, root, "--diff")
	if !strings.Contains(out, "FAIL: 1 new violation(s) since main (") || !strings.Contains(out, "1 already there") {
		t.Errorf("text:\n%s", out)
	}
}

func TestCheckExitsTwoWhenItCannotAnswer(t *testing.T) {
	root := makeElectronRepo(t)
	expect := func(name, wantErr string, args ...string) {
		t.Helper()
		if code, out, stderr := runSub(t, checkCommand, root, args...); code != checkExitUnanswered || !strings.Contains(out+stderr, wantErr) {
			t.Errorf("%s: exit %d, want 2 and %q\n%s%s", name, code, wantErr, out, stderr)
		}
	}
	expect("no rules", "codemap layers --suggest")
	if code, report := checkJSON(t, root); code != checkExitUnanswered || report.Status != "unknown" || report.Error == "" {
		t.Errorf("no rules as JSON: exit %d, %+v", code, report)
	}
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": `{"layerz":[]}`})
	expect("misspelled key", "layerz")
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": strings.Replace(electronRules, "electron/renderer/**", "electron/rendererr/**", 1)})
	expect("typo in a path", "layer renderer matches no scanned source file")

	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules})
	expect("file argument", "unexpected argument", "electron/renderer/app.ts")
	expect("ref alone", "--ref needs --diff", "--ref", "main")
	expect("option as ref", "invalid git ref", "--diff", "--ref=--output=x")
	expect("missing ref", "found no commit for nope", "--diff", "--ref", "nope")
	if _, err := os.Stat(filepath.Join(root, "x")); err == nil {
		t.Error("a ref was run as a git option")
	}
}

func TestCheckSaysWhatItCouldNotSee(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json": electronRules,
		// `only` must not hide the file with the violation; exclude is named.
		".codemap/config.json":       `{"only":["go"],"exclude":["vendored"]}`,
		".codemap/.gitignore":        "*\n!config.json\n",
		"electron/renderer/app.ts":   "export const app = 1\n",
		"electron/renderer/lost.tsx": "import x from './missing'\n",
	})
	code, out, stderr := runSub(t, checkCommand, root)
	for _, want := range []string{
		"UNKNOWN: 0 violation(s)",
		"Coverage: partial",
		"unresolved imports in checked files: 1 (first: electron/renderer/lost.tsx",
		"not scanned: paths matching exclude in .codemap/config.json (vendored)",
		".codemap/boundaries.json is ignored by git",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s%s", want, out, stderr)
		}
	}
	if code != checkExitPass {
		t.Errorf("exit = %d, want 0 without --strict", code)
	}
	if code, _, _ = runSub(t, checkCommand, root, "--strict"); code != checkExitUnanswered {
		t.Errorf("--strict exit = %d, want 2", code)
	}
}

// The rules belong to the branch: a linked worktree must not be judged by the
// primary checkout's copy.
func TestCheckReadsTheWorktreesOwnRules(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules})
	commitAllMainTest(t, root)
	linked := filepath.Join(t.TempDir(), "linked")
	runGitMainTestCmd(t, root, "worktree", "add", "-b", "feature", linked)
	writeCheckFiles(t, linked, map[string]string{".codemap/boundaries.json": strings.Replace(electronRules, `"transitive": true, `, "", 1)})
	if code, report := checkJSON(t, linked); code != checkExitPass || report.Transitive != 0 {
		t.Errorf("exit %d, %+v, want the worktree's direct rule", code, report)
	}
	if code, _ := checkJSON(t, root); code != checkExitViolation {
		t.Errorf("primary: exit %d, want 1", code)
	}
}

func TestCheckIsDispatched(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules})
	out, _, err := runCodemapWithInput("", "-C", root, "check")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != checkExitViolation || !strings.Contains(out, "FAIL renderer -> main") {
		t.Errorf("check: %v\n%s", err, out)
	}
}

const timerRules = `{
  "layers": [{"name": "main", "paths": ["electron/main/**"]}, {"name": "renderer", "paths": ["electron/renderer/**"]}],
  "forbid": [{"id": "renderer-imports-main", "from": "renderer", "to": "main", "fix": "move the call behind IPC"}],
  "forbid_symbols": [
    {"id": "no-timers", "symbol": ["setTimeout", "requestAnimationFrame"], "in": ["electron/renderer/**"], "except": ["electron/renderer/clock.ts"], "reason": "timers patch over a render bug", "fix": "derive the state during render"}
  ],
  "ignore_tests": true
}`

func TestCheckForbidsSymbols(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json":       timerRules,
		"electron/renderer/app.ts":       "// setTimeout is fine in a comment\nexport const app = () => {\n  setTimeout(app, 0)\n  return requestAnimationFrame\n}\n",
		"electron/renderer/clock.ts":     "export const tick = (f: () => void) => setTimeout(f, 1000)\n",
		"electron/renderer/app.test.ts":  "setTimeout(() => {}, 0)\n",
		"electron/main/window.ts":        "setTimeout(() => {}, 0)\n",
		"electron/renderer/native.swift": "setTimeout()\n",
	})
	code, out, stderr := runSub(t, checkCommand, root)
	for _, want := range []string{
		"FAIL no-timers: electron/renderer/app.ts:3 calls setTimeout\n  rule: no-timers (timers patch over a render bug)\n  fix: derive the state during render\n",
		"FAIL no-timers: electron/renderer/app.ts:4 uses requestAnimationFrame\n",
		"FAIL: 2 violation(s). Rules: 1 import (0 transitive), 1 symbol.",
		"Not checked: symbol rules in 1 .swift file(s)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s%s", want, out, stderr)
		}
	}
	if code != checkExitViolation {
		t.Errorf("exit = %d, want 1", code)
	}

	// A file nobody could read never turns into a pass.
	writeCheckFiles(t, root, map[string]string{"electron/renderer/app.ts": "export const app = 1\n"})
	if code, report := checkJSON(t, root, "--strict"); code != checkExitUnanswered || report.Status != "unknown" || len(report.NotChecked) != 1 {
		t.Errorf("unread file with --strict: exit %d, %+v", code, report)
	}
	// Symbol rules alone need no import graph.
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": `{"forbid_symbols":[{"id":"x","symbol":"setTimeout","in":["electron/main"]}]}`})
	if code, report := checkJSON(t, root, "--strict"); code != checkExitViolation || len(report.Violations) != 1 || report.Violations[0].Line != 1 || report.Edges != 0 {
		t.Errorf("symbol rules alone: exit %d, %+v", code, report)
	}
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": `{"forbid_symbols":[{"id":"x","symbol":"setTimeout","in":["electron/mian"]}]}`})
	if code, report := checkJSON(t, root); code != checkExitUnanswered || len(report.Unevaluated) != 1 {
		t.Errorf("typo in a path: exit %d, %+v", code, report)
	}
}

func TestCheckDiffCountsSymbolUses(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json": timerRules,
		"electron/renderer/app.ts": "setTimeout(() => {}, 0)\n",
	})
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "checkout", "-b", "feature")
	writeCheckFiles(t, root, map[string]string{"electron/renderer/app.ts": "// moved\nsetTimeout(() => {}, 5)\n"})
	if code, report := checkJSON(t, root, "--diff"); code != checkExitPass || len(report.Preexisting) != 1 {
		t.Errorf("edited use: exit %d, %+v", code, report)
	}
	writeCheckFiles(t, root, map[string]string{"electron/renderer/app.ts": "setTimeout(() => {}, 0)\nsetTimeout(() => {}, 1)\n"})
	if code, report := checkJSON(t, root, "--diff"); code != checkExitViolation || len(report.Violations) != 1 || report.Violations[0].Line != 2 || len(report.Preexisting) != 1 {
		t.Errorf("second use: exit %d, %+v", code, report)
	}
}

func TestCheckExplain(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": timerRules})
	expect := func(what string, wantCode int, wants ...string) {
		t.Helper()
		code, out, stderr := runSub(t, checkCommand, root, "--explain", what)
		if code != wantCode {
			t.Errorf("%s: exit %d, want %d", what, code, wantCode)
		}
		for _, want := range wants {
			if !strings.Contains(out+stderr, want) {
				t.Errorf("%s: lacks %q:\n%s%s", what, want, out, stderr)
			}
		}
	}
	expect("no-timers", 0, "setTimeout, requestAnimationFrame must not be used in electron/renderer/** except electron/renderer/clock.ts", "reason: timers", "fix: derive", "boundaries.json")
	expect("renderer-imports-main", 0, "renderer (electron/renderer/**) must not import main (electron/main/**), directly\n")
	expect("electron/renderer/app.ts", 0, "2 of 2 rules cover this file", "no-timers", "renderer-imports-main")
	expect("electron/renderer/app.test.ts", 0, "0 of 2 rules cover this file")
	expect("nope", checkExitUnanswered, "rule ids: renderer-imports-main, no-timers")

	_, out, _ := runSub(t, checkCommand, root, "--explain", "no-timers", "--json")
	var report explainReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || len(report.ForbidSymbols) != 1 || len(report.Forbid) != 0 {
		t.Errorf("json: %v\n%s", err, out)
	}
}

func TestCheckBaseline(t *testing.T) {
	root := makeElectronRepo(t)
	const app = "electron/renderer/app.ts"
	file := filepath.Join(root, ".codemap", "boundaries-baseline.json")
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json":   timerRules,
		app:                          "import '../main/git'\nsetTimeout(() => {}, 0)\n",
		"electron/renderer/list.tsx": "import './app'\nsetTimeout(() => {}, 0)\n",
	})
	if code, _, stderr := runSub(t, checkCommand, root, "--baseline", "prune"); code != checkExitUnanswered || !strings.Contains(stderr, "no baseline at") {
		t.Errorf("prune without a baseline: exit %d, %s", code, stderr)
	}
	code, out, stderr := runSub(t, checkCommand, root, "--baseline", "write")
	if code != checkExitPass || !strings.Contains(stderr, "3 violation(s), 3 added, 0 removed") || !strings.Contains(out, "PASS: 0 new violation(s), 3 baseline (codemap check --debt lists them)") {
		t.Fatalf("write: exit %d\n%s%s", code, out, stderr)
	}
	first, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	// An old violation that moved is still old; a second one is new.
	writeCheckFiles(t, root, map[string]string{app: "// moved\nimport '../main/git'\nsetTimeout(() => {}, 0)\nsetTimeout(() => {}, 9)\n"})
	code, out, _ = runSub(t, checkCommand, root)
	if code != checkExitViolation || !strings.Contains(out, "NEW no-timers: "+app+":4 calls setTimeout") || strings.Contains(out, app+":3") || !strings.Contains(out, "FAIL: 1 new violation(s), 3 baseline") {
		t.Errorf("one new: exit %d\n%s", code, out)
	}
	// Pruning never accepts a violation.
	if code, _, stderr = runSub(t, checkCommand, root, "--baseline", "prune"); code != checkExitViolation || !strings.Contains(stderr, "0 removed; 1 new violation(s) not added") {
		t.Errorf("prune with a new one: exit %d, %s", code, stderr)
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(first, after) {
		t.Errorf("prune changed the entries:\n%s\n%s", first, after)
	}

	// Debt ranks app.ts first: list.tsx imports it.
	code, out, _ = runSub(t, checkCommand, root, "--debt")
	want := "no-timers: 2 in 2 file(s)\n  " + app + ":3 · 1 importer(s)\n  electron/renderer/list.tsx:2 · 0 importer(s)\nrenderer-imports-main: 1 in 1 file(s)\n  " + app + ":2 · 1 importer(s)\nNot listed: 1 new violation(s)"
	if code != checkExitPass || !strings.Contains(out, want) {
		t.Errorf("debt: exit %d\n%s", code, out)
	}

	writeCheckFiles(t, root, map[string]string{app: "export const a = 1\n"})
	if code, out, _ = runSub(t, checkCommand, root); code != checkExitPass || !strings.Contains(out, "Fixed since the baseline: 2; drop them with: codemap check --baseline prune") {
		t.Errorf("fixed: exit %d\n%s", code, out)
	}
	if code, out, _ = runSub(t, checkCommand, root, "--strict-baseline"); code != checkExitViolation || !strings.Contains(out, "BASELINE no-timers: electron/renderer/list.tsx:2") || !strings.Contains(out, "FAIL: 0 new") {
		t.Errorf("--strict-baseline: exit %d\n%s", code, out)
	}
	if code, _, stderr = runSub(t, checkCommand, root, "--baseline", "prune"); code != checkExitPass || !strings.Contains(stderr, "1 violation(s), 2 removed") {
		t.Errorf("prune: exit %d, %s", code, stderr)
	}
}

// A branch must not pass by recording the violation it adds.
func TestCheckDiffIgnoresTheBaseline(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": timerRules})
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "checkout", "-b", "feature")
	writeCheckFiles(t, root, map[string]string{"electron/renderer/app.ts": "setTimeout(() => {}, 0)\n"})
	if code, _, stderr := runSub(t, checkCommand, root, "--baseline", "write"); code != checkExitPass {
		t.Fatalf("write: exit %d, %s", code, stderr)
	}
	if code, out, _ := runSub(t, checkCommand, root, "--diff"); code != checkExitViolation || !strings.Contains(out, "NEW no-timers") {
		t.Errorf("--diff: exit %d\n%s", code, out)
	}
	for _, args := range [][]string{{"--diff", "--debt"}, {"--diff", "--baseline", "write"}, {"--baseline", "wriet"}, {"--baseline-file", "missing.json"}, {"--baseline", "write", "--debt"}} {
		if code, _, _ := runSub(t, checkCommand, root, args...); code != checkExitUnanswered {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries-baseline.json": `{"violations":[]}`})
	if code, _, stderr := runSub(t, checkCommand, root); code != checkExitUnanswered || !strings.Contains(stderr, "schema") {
		t.Errorf("damaged baseline: exit %d, %s", code, stderr)
	}
}

// A second file in a Go package, or a renamed package directory, changes how
// the target prints. Neither makes the old import a new violation.
func TestCheckDiffKeepsGoPackageIdentity(t *testing.T) {
	if !scanner.NewAstGrepAnalyzer().Available() {
		t.Skip("ast-grep not available")
	}
	root := t.TempDir()
	runGitMainTestCmd(t, root, "init", "-b", "main")
	domain := "package domain\n\nimport \"example.com/m/STORE\"\n\nconst D = store.A\n"
	writeCheckFiles(t, root, map[string]string{
		"go.mod":                   "module example.com/m\n",
		"store/a.go":               "package store\n\n// A is long enough for git to see the rename.\nconst A = 1\n",
		"domain/d.go":              strings.Replace(domain, "STORE", "store", 1),
		".codemap/boundaries.json": `{"layers":[{"name":"domain","paths":["domain"]},{"name":"store","paths":["store","kept"]}],"forbid":[{"from":"domain","to":"store"}]}`,
	})
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "checkout", "-b", "feature")

	writeCheckFiles(t, root, map[string]string{"store/b.go": "package store\n\nconst B = 1\n"})
	if code, report := checkJSON(t, root, "--diff"); code != checkExitPass || len(report.Preexisting) != 1 || report.Preexisting[0].To != "store/" {
		t.Errorf("second file: exit %d, %+v", code, report)
	}
	runGitMainTestCmd(t, root, "add", "-A")
	runGitMainTestCmd(t, root, "mv", "store", "kept")
	writeCheckFiles(t, root, map[string]string{"domain/d.go": strings.Replace(domain, "STORE", "kept", 1)})
	if code, report := checkJSON(t, root, "--diff"); code != checkExitPass || len(report.Preexisting) != 1 || report.Preexisting[0].To != "kept/" {
		t.Errorf("renamed package: exit %d, %+v", code, report)
	}
}

// The base could not resolve the import that is a violation today.
func TestCheckDiffSaysWhatTheBaseMissed(t *testing.T) {
	root := makeElectronRepo(t)
	alias, err := os.ReadFile(filepath.Join(root, "tsconfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules, "tsconfig.json": "{}\n", "electron/renderer/app.ts": "import { status } from '../shared/nope'\nexport const app = status\n"})
	commitAllMainTest(t, root)
	runGitMainTestCmd(t, root, "checkout", "-b", "feature")
	writeCheckFiles(t, root, map[string]string{"tsconfig.json": string(alias), "electron/renderer/app.ts": "import { status } from '@shared/ipc'\nexport const app = status\n"})
	code, report := checkJSON(t, root, "--diff")
	if code != checkExitViolation || !strings.Contains(strings.Join(report.Notes, "\n"), "not read at main (") {
		t.Errorf("exit %d, %+v, want a note about the base", code, report)
	}
}

// A run that fails after the scan has no verdict.
func TestCheckErrorIsUnknownInJSON(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{".codemap/boundaries.json": electronRules})
	code, report := checkJSON(t, root, "--diff", "--ref", "nope")
	if code != checkExitUnanswered || report.Status != "unknown" || report.Error == "" || len(report.Violations) != 0 {
		t.Errorf("exit %d, %+v", code, report)
	}
}

// Two rules can name one function in different ways, and a rule that covers
// files nobody reads is not a pass.
func TestCheckSymbolRulesLeaveNoSilentGap(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json": `{"forbid_symbols":[
			{"id":"a","symbol":"setTimeout","in":["src/a"]},
			{"id":"b","symbol":["window.setTimeout","setTimeout"],"in":["src/b"]}]}`,
		"src/a/x.ts": "export const x = 1\n",
		"src/b/x.ts": "window.setTimeout(f)\n",
	})
	if code, report := checkJSON(t, root); code != checkExitViolation || len(report.Violations) != 1 || report.Violations[0].Rule.ID != "b" {
		t.Errorf("two spellings: exit %d, %+v", code, report)
	}
	writeCheckFiles(t, root, map[string]string{"src/b/x.ts": "export const x = 1\n", "src/b/T.vue": "<script>setTimeout(f)</script>\n"})
	if code, report := checkJSON(t, root, "--strict"); code != checkExitUnanswered || strings.Join(report.NotChecked, "") != "symbol rules in 1 .vue file(s)" {
		t.Errorf("vue: exit %d, %+v", code, report)
	}
	if err := os.Remove(filepath.Join(root, "src/b/T.vue")); err != nil {
		t.Fatal(err)
	}
	many := map[string]string{".codemap/config.json": `{"max_files": 12}`}
	for _, name := range []string{"1", "2", "3", "4", "5"} {
		many["src/b/z"+name+".ts"] = "export {}\n"
	}
	writeCheckFiles(t, root, many)
	if code, report := checkJSON(t, root, "--strict"); code != checkExitUnanswered || !strings.Contains(strings.Join(report.NotChecked, ""), "past max_files") {
		t.Errorf("max_files: exit %d, %+v", code, report)
	}
}

// Only a file that was read shows that a violation is fixed.
func TestCheckBaselineKeepsWhatWasNotRead(t *testing.T) {
	root := makeElectronRepo(t)
	const app = "electron/renderer/app.ts"
	file := filepath.Join(root, ".codemap", "boundaries-baseline.json")
	writeCheckFiles(t, root, map[string]string{
		".codemap/boundaries.json": timerRules,
		app:                        "import '../main/git'\nsetTimeout(() => {}, 0)\n",
	})
	if code, _, stderr := runSub(t, checkCommand, root, "--baseline", "write"); code != checkExitPass {
		t.Fatalf("write: exit %d, %s", code, stderr)
	}
	first, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	writeCheckFiles(t, root, map[string]string{app: "import '../main/git'\nsetTimeout(() => {}, 0) //" + strings.Repeat("x", 17<<10) + "\n"})
	for _, mode := range []string{"write", "prune"} {
		_, _, stderr := runSub(t, checkCommand, root, "--baseline", mode)
		if after, _ := os.ReadFile(file); !bytes.Equal(first, after) || !strings.Contains(stderr, "1 kept because their files were not read (first: "+app+")") {
			t.Errorf("%s with a line that is too long: %s\n%s", mode, stderr, after)
		}
	}
	writeCheckFiles(t, root, map[string]string{app: "import '../main/git'\nsetTimeout(() => {}, 0)\n", ".codemap/config.json": `{"max_files": 1}`})
	runSub(t, checkCommand, root, "--baseline", "write")
	if after, _ := os.ReadFile(file); !bytes.Equal(first, after) {
		t.Errorf("write past max_files:\n%s", after)
	}
	if err := os.Remove(filepath.Join(root, ".codemap/config.json")); err != nil {
		t.Fatal(err)
	}

	// Without ast-grep no import is read, and an empty result proves nothing.
	unavailable := t.TempDir()
	if git, err := exec.LookPath("git"); err != nil {
		t.Fatal(err)
	} else if err := os.Symlink(git, filepath.Join(unavailable, "git")); err != nil {
		t.Skip("symlinks not available")
	}
	t.Setenv("PATH", unavailable)
	if code, _, stderr := runSub(t, checkCommand, root, "--baseline", "write"); code != checkExitUnanswered {
		t.Errorf("write without ast-grep: exit %d, %s", code, stderr)
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(first, after) {
		t.Errorf("write without ast-grep:\n%s", after)
	}
}
