package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codemap/scanner"
)

func hotspotFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, content := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func requireAstGrep(t *testing.T) {
	t.Helper()
	s, err := scanner.NewAstGrepScanner()
	if err != nil {
		t.Skip("ast-grep not available")
	}
	s.Close()
}

func TestHotspotsRankingAndJSONShape(t *testing.T) {
	requireAstGrep(t)
	pad := func(n int) string { return strings.Repeat("// pad\n", n) }
	root := hotspotFixture(t, map[string]string{
		// 25 lines x 2 outranks 40 lines x 0; ties break on path.
		"src/App.tsx": "import { a } from './a'\nimport { b } from './b'\n" +
			"const [x, setX] = useState<Map<string, number>>(new Map())\nconst [y] = React.useState(0)\n" + pad(21),
		"src/long.ts":            "export const long = 1\n" + pad(39),
		"src/a.ts":               "export const a = 1\n",
		"src/b.ts":               "export const b = 1\n",
		"src/App.test.tsx":       "import { a } from './a'\n" + pad(500),
		"src/tests/helper.ts":    pad(500),
		"node_modules/dep/d.ts":  pad(500),
		"generated/schema.ts":    pad(500),
		".gitignore":             "generated/\n",
		"README.md":              pad(500),
		"ios/Home.swift":         "import SwiftUI\nstruct Home: View {\n  @State private var on = false\n  @StateObject var m = Model()\n  // @State gone\n}\nenum Tab { case one }\n",
		"ios/Model.swift":        "class Model {}\nextension Model {}\n",
		"AppTests/Fixture.swift": "class Fixture {}\n" + pad(500),
	})

	stdout, stderr, err := runCodemapIn(t, root, "--hotspots", "--json")
	if err != nil {
		t.Fatalf("--hotspots --json failed: %v\n%s", err, stderr)
	}
	var got struct {
		Root           string
		Mode           string
		Files          []map[string]any
		TotalFiles     int    `json:"total_files"`
		CoverageStatus string `json:"coverage_status"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout)
	}
	if got.Root == "" || got.Mode != "hotspots" || got.TotalFiles != 6 || got.CoverageStatus == "" {
		t.Fatalf("envelope: %+v", got)
	}
	want := []map[string]any{
		{"path": "src/App.tsx", "lines": 25.0, "fan_out": 2.0, "fan_in": 0.0, "state": 2.0, "score": 50.0},
		{"path": "src/long.ts", "lines": 40.0, "fan_out": 0.0, "fan_in": 0.0, "score": 40.0},
		{"path": "ios/Home.swift", "lines": 7.0, "fan_out": 1.0, "fan_in": 0.0, "types": 2.0, "state": 2.0, "score": 7.0},
		{"path": "ios/Model.swift", "lines": 2.0, "fan_out": 0.0, "fan_in": 1.0, "types": 1.0, "state": 0.0, "score": 2.0},
		{"path": "src/a.ts", "lines": 1.0, "fan_out": 0.0, "fan_in": 2.0, "score": 1.0},
		{"path": "src/b.ts", "lines": 1.0, "fan_out": 0.0, "fan_in": 1.0, "score": 1.0},
	}
	gotJSON, _ := json.Marshal(got.Files)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("files:\n got %s\nwant %s", gotJSON, wantJSON)
	}

	text, stderr, err := runCodemapIn(t, root, "--hotspots")
	if err != nil {
		t.Fatalf("--hotspots failed: %v\n%s", err, stderr)
	}
	for _, line := range []string{
		"  1. src/App.tsx  25 lines · fan-out 2 · fan-in 0 · state 2\n",
		"  2. src/long.ts  40 lines · fan-out 0 · fan-in 0\n",
		"  3. ios/Home.swift  7 lines · fan-out 1 · fan-in 0 · types 2 · state 2\n",
	} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q in:\n%s", line, text)
		}
	}
}

func TestHotspotsNoSourceFiles(t *testing.T) {
	requireAstGrep(t)
	root := hotspotFixture(t, map[string]string{"README.md": "docs\n"})
	stdout, stderr, err := runCodemapIn(t, root, "--hotspots")
	if err != nil || !strings.Contains(stdout, "No hotspots:") {
		t.Fatalf("err %v\n%s%s", err, stdout, stderr)
	}
	stdout, stderr, err = runCodemapIn(t, root, "--hotspots", "--json")
	if err != nil || !strings.Contains(stdout, `"files":[]`) {
		t.Fatalf("err %v\n%s%s", err, stdout, stderr)
	}
}

func TestHotspotsShowsTenAndOmitsUnknownFanCounts(t *testing.T) {
	requireAstGrep(t)
	files := map[string]string{}
	for _, name := range strings.Split("abcdefghijkl", "") {
		files[name+".go"] = "package main\n"
	}
	root := hotspotFixture(t, files)
	report, err := buildHotspots(root, scanner.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Files) != 10 || report.TotalFiles != 12 {
		t.Fatalf("shown %d of %d, want 10 of 12", len(report.Files), report.TotalFiles)
	}
	// Above the scan bound no dependency scan runs, so a 0 would be a claim.
	report, err = buildHotspots(root, scanner.Filters{MaxFiles: 2})
	if err != nil {
		t.Fatal(err)
	}
	if h := report.Files[0]; h.FanOut != nil || h.FanIn != nil || h.Lines != 1 {
		t.Fatalf("fan counts must be omitted without a scan: %+v", h)
	}
}

func TestViewStateLinePatterns(t *testing.T) {
	for _, tc := range []struct {
		ext, src string
		want     int
	}{
		{".swift", "@State var a = 1\n  @State private var b: Int\n@StateObject private var c = M()\nprivate @State var d = 0\n", 4},
		{".swift", "// @State var a\n/// uses @StateObject\nlet s = \"@State\"\n@StateRestoration var x\n@Binding var y: Int\n", 0},
		{".tsx", "const [a, setA] = useState(0)\nconst [b] = React.useState<string | null>(null)\nconst [u] = useState('http://x')\n", 3},
		{".jsx", "import { useState } from 'react'\n// useState(0)\nconst s = useStateful()\nconst r = useRef(0)\n", 0},
		{".tsx", "", 0},
	} {
		if got := len(viewStateLine[tc.ext].FindAllString(tc.src, -1)); got != tc.want {
			t.Errorf("%s: got %d, want %d in %q", tc.ext, got, tc.want, tc.src)
		}
	}
}

func TestHotspotsOmitsTypesOfALongLineSwiftFile(t *testing.T) {
	requireAstGrep(t)
	root := hotspotFixture(t, map[string]string{
		"Home.swift":  "struct A {}\nstruct B {}\nlet blob = \"" + strings.Repeat("x", 20000) + "\"\n",
		"Model.swift": "struct Model {}\n",
	})
	report, err := buildHotspots(root, scanner.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range report.Files {
		if want := h.Path == "Model.swift"; (h.Types != nil) != want {
			t.Fatalf("%s: types = %v, want present = %v", h.Path, h.Types, want)
		}
	}
}

func TestHotspotsSuggestedCommandIsSafeToRun(t *testing.T) {
	for path, want := range map[string]string{
		"cmd/hooks.go":      " cmd/hooks.go",
		"a b.ts":            "='a b.ts'",
		"-rf.go":            "='-rf.go'",
		"x; rm -rf ~.go":    "='x; rm -rf ~.go'",
		"it's $(whoami).go": `='it'\''s $(whoami).go'`,
		"a\nrm -rf ~.go":    "",
	} {
		if got := shellArg(path); got != want {
			t.Errorf("shellArg(%q) = %q, want %q", path, got, want)
		}
	}
	var out strings.Builder
	renderHotspots(&out, hotspotsReport{Files: []hotspot{{Path: "a\x1b[2Jb.go", Lines: 1}}, TotalFiles: 1})
	if strings.ContainsRune(out.String(), '\x1b') || strings.Contains(out.String(), "Next:") {
		t.Errorf("control character reached the output: %q", out.String())
	}
}
