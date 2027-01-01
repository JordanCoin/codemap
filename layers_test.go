package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/boundaries"
	"codemap/scanner"
)

func writeCheckFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// makeElectronRepo is the situation the command exists for: git code reaches
// the renderer through a shared barrel, an alias hides it, and nothing in
// app.ts names the main process.
func makeElectronRepo(t *testing.T) string {
	t.Helper()
	if !scanner.NewAstGrepAnalyzer().Available() {
		t.Skip("ast-grep not available")
	}
	root := t.TempDir()
	runGitMainTestCmd(t, root, "init")
	runGitMainTestCmd(t, root, "symbolic-ref", "HEAD", "refs/heads/main")
	writeCheckFiles(t, root, map[string]string{
		"tsconfig.json":                 `{"compilerOptions":{"baseUrl":".","paths":{"@shared/*":["electron/shared/*"]}}}`,
		"electron/main/git.ts":          "export const status = () => 1\n",
		"electron/main/window.ts":       "import { status } from './git'\nexport const w = status\n",
		"electron/shared/ipc.ts":        "export { status } from '../main/git'\n",
		"electron/shared/format.ts":     "export const f = 1\n",
		"electron/renderer/app.ts":      "// app\nimport { status } from '@shared/ipc'\nexport const app = status\n",
		"electron/renderer/list.tsx":    "import { f } from '@shared/format'\nexport const list = f\n",
		"electron/renderer/app.test.ts": "import '../main/git'\n",
	})
	commitAllMainTest(t, root)
	return root
}

func runSub(t *testing.T, run func([]string, string, *bytes.Buffer, *bytes.Buffer) int, root string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, root, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func layersCommand(args []string, root string, stdout, stderr *bytes.Buffer) int {
	return runLayersSubcommand(args, root, stdout, stderr)
}

func TestLayersCommand(t *testing.T) {
	root := makeElectronRepo(t)
	code, out, stderr := runSub(t, layersCommand, root)
	for _, want := range []string{
		"test files left out",
		"electron/main 2",
		"electron/renderer -> electron/shared  2, back 0",
		"electron/shared -> electron/main  1, back 0",
		"Coverage: complete",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s%s", want, out, stderr)
		}
	}
	if code != 0 {
		t.Errorf("exit = %d", code)
	}

	code, out, _ = runSub(t, layersCommand, root, "--json")
	var report layersReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 0 || report.Schema != layersSchema || len(report.Crossings) != 2 {
		t.Errorf("json: exit %d, err %v, report %+v", code, err, report)
	}
	// No pair has the three imports a draft needs.
	if code, out, stderr = runSub(t, layersCommand, root, "--suggest"); code != 2 || out != "" || !strings.Contains(stderr, "No draft") {
		t.Errorf("suggest: exit %d\n%s%s", code, out, stderr)
	}
	if code, _, _ = runSub(t, layersCommand, root, "extra"); code != 2 {
		t.Errorf("extra argument: exit %d, want 2", code)
	}
}

// A draft has to be a file codemap check accepts, with only JSON on stdout.
func TestLayersSuggestPrintsAValidConfig(t *testing.T) {
	root := makeElectronRepo(t)
	writeCheckFiles(t, root, map[string]string{"electron/renderer/more.ts": "import '@shared/ipc'\n"})
	code, out, stderr := runSub(t, layersCommand, root, "--suggest")
	if code != 0 || !strings.Contains(stderr, "Draft only") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	draft, err := boundaries.Parse([]byte(out))
	if err != nil {
		t.Fatalf("draft does not parse: %v\n%s", err, out)
	}
	if len(draft.Forbid) != 1 || draft.Forbid[0].From != "electron/shared" || draft.Forbid[0].To != "electron/renderer" {
		t.Errorf("forbid = %+v", draft.Forbid)
	}
}

func TestLayersIsDispatched(t *testing.T) {
	root := makeElectronRepo(t)
	if out, _, err := runCodemapWithInput("", "-C", root, "layers"); err != nil || !strings.Contains(out, "=== Layers") {
		t.Errorf("layers: %v\n%s", err, out)
	}
}
