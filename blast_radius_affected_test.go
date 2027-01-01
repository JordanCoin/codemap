package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const affectedFixtureFiles = 40

func affectedFixturePath(i int) string { return fmt.Sprintf("app/use%02d/use%02d.go", i, i) }

// makeBlastRadiusWideRepo has one changed package with more importers than any
// of the bundle's other caps.
func makeBlastRadiusWideRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/wide\n\ngo 1.22\n")
	write("core/a.go", "package core\n\nfunc A() int { return 1 }\n")
	write("core/b.go", "package core\n\nfunc B() int { return 1 }\n")
	for i := 0; i < affectedFixtureFiles; i++ {
		write(affectedFixturePath(i), fmt.Sprintf("package use%02d\n\nimport \"example.com/wide/core\"\n\nfunc Run() int { return core.A() }\n", i))
	}
	runGitMainTestCmd(t, root, "init")
	runGitMainTestCmd(t, root, "add", ".")
	runGitMainTestCmd(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "init")
	write("core/a.go", "package core\n\nfunc A() int { return 2 }\n")
	write("core/b.go", "package core\n\nfunc B() int { return 2 }\n")
	return root
}

func runBlastRadiusForTest(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, err := runCodemapWithInput("", append([]string{"blast-radius", "--ref", "HEAD"}, args...)...)
	if err != nil {
		t.Fatalf("blast-radius %v failed: %v\nstderr=%s", args, err, stderr)
	}
	return out
}

func TestBlastRadiusListsEveryAffectedFileByDefault(t *testing.T) {
	requireBlastRadiusTools(t)
	root := makeBlastRadiusWideRepo(t)

	md := runBlastRadiusForTest(t, root)
	text := runBlastRadiusForTest(t, "--text", root)
	var bundle blastRadiusBundle
	if err := json.Unmarshal([]byte(runBlastRadiusForTest(t, "--json", root)), &bundle); err != nil {
		t.Fatal(err)
	}
	inJSON := make(map[string]bool)
	for _, relation := range bundle.ImpactedOutsideDiff {
		inJSON[relation.Path] = true
	}
	for i := 0; i < affectedFixtureFiles; i++ {
		p := affectedFixturePath(i)
		if n := strings.Count(md, "  - `"+p+"`\n"); n != 1 {
			t.Errorf("markdown lists %s %d times, want once", p, n)
		}
		if n := strings.Count(text, p+" <= core/ (2 files)\n"); n != 1 {
			t.Errorf("text lists %s %d times, want once", p, n)
		}
		if !inJSON[p] {
			t.Errorf("json lacks %s", p)
		}
	}
	for _, want := range []string{
		"- Affected files outside diff: 40\n",
		"- 40 files depend on changed files `core/ (2 files)`:\n",
		"- Output budgets: total 24000 chars plus the affected-file list,",
		"## Diff",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
}

func TestBlastRadiusCutsAffectedOnlyOnRequestAndCountsIt(t *testing.T) {
	requireBlastRadiusTools(t)
	root := makeBlastRadiusWideRepo(t)

	for _, format := range []string{"--markdown", "--text"} {
		// Both changed files count as one affected file, not two entries.
		out := runBlastRadiusForTest(t, format, "--max-affected", "3", root)
		if want := "... 37 of 40 affected files not listed (--max-affected 3)\n"; !strings.Contains(out, want) {
			t.Errorf("%s: lacks %q:\n%s", format, want, out)
		}

		out = runBlastRadiusForTest(t, format, "--max-total-chars", "1500", root)
		if n := runeLen(out); n > 1500 {
			t.Errorf("%s: %d chars, want at most the 1500 the caller set", format, n)
		}
		section := out[strings.Index(strings.ToLower(out), "affected_outside_diff")+1:]
		if format == "--markdown" {
			section = out[strings.Index(out, "## Affected Outside Diff"):]
		}
		listed := strings.Count(section, "app/use")
		want := fmt.Sprintf("... %d of 40 affected files not listed (--max-total-chars 1500)\n", 40-listed)
		if listed == 0 || !strings.HasSuffix(out, want) {
			t.Errorf("%s: listed %d, want the output to end with %q:\n%s", format, listed, want, out)
		}
	}
}

func TestBlastRadiusEnvTotalCapIsHard(t *testing.T) {
	requireBlastRadiusTools(t)
	root := makeBlastRadiusWideRepo(t)
	t.Setenv("CODEMAP_BLAST_MAX_TOTAL_CHARS", "1500")
	if n := runeLen(runBlastRadiusForTest(t, root)); n > 1500 {
		t.Fatalf("%d chars, want at most the 1500 the environment set", n)
	}
}

// The attribution is bounded; the affected file never is.
func TestAffectedLinesBoundChangedFileNames(t *testing.T) {
	var relations []blastRadiusRelation
	for i := 0; i < 8; i++ {
		relations = append(relations, blastRadiusRelation{Path: "app.ts", Via: fmt.Sprintf("lib/%d.ts", i)})
	}
	md := affectedMarkdownLines(relations)
	if want := "- `app.ts` depends on changed files `lib/0.ts`, `lib/1.ts`, `lib/2.ts`, `lib/3.ts`, `lib/4.ts` and 3 more\n"; len(md) != 1 || md[0].text != want {
		t.Fatalf("markdown = %+v, want %q", md, want)
	}
	text := affectedTextLines(relations)
	if want := "app.ts <= lib/0.ts, lib/1.ts, lib/2.ts, lib/3.ts, lib/4.ts (+3 more)\n"; len(text) != 1 || text[0].text != want {
		t.Fatalf("text = %+v, want %q", text, want)
	}
}
