package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCSharpRoslynFailureFallsBackToNames(t *testing.T) {
	if scanner, err := NewAstGrepScanner(); err != nil {
		t.Skip("ast-grep not available")
	} else {
		scanner.Close()
	}
	// A file where the cache directory should be makes the helper build fail.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, blocked)
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	graph, err := BuildFileGraph(context.Background(), "../testdata/symbol-imports-csharp", Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Importers["src/Shop.Domain/Money.cs"]) == 0 {
		t.Fatal("a failing helper left the C# graph empty")
	}
}

// Needs a .NET SDK, and no network: the build must not download anything.
func TestCSharpRoslynHelper(t *testing.T) {
	if s, err := NewAstGrepScanner(); err != nil {
		t.Skip("ast-grep not available")
	} else {
		s.Close()
	}
	toolchain, err := findRoslyn(context.Background())
	if err != nil {
		t.Skip(err)
	}
	// An empty cache and an empty NuGet folder, as on an offline machine.
	empty := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", empty)
	t.Setenv("NUGET_PACKAGES", filepath.Join(empty, "packages"))
	command, err := buildCSharpRoslyn(context.Background(), toolchain)
	if err != nil {
		t.Fatalf("cannot build the helper with %s: %v", toolchain, err)
	}

	root := t.TempDir()
	for name, text := range map[string]string{
		"app.csproj": `<Project><ItemGroup><Using Include="Shop" /></ItemGroup></Project>`,
		"A.cs":       "class A { B b; }",
		"B.cs":       "namespace Shop; public class B {}",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Two links back up the tree once made the project file search run forever.
	for _, name := range []string{"up1", "up2"} {
		if err := os.Symlink(".", filepath.Join(root, name)); err != nil {
			t.Logf("no symlinks here: %v", err)
		}
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	var graph *FileGraph
	byRoslyn := func() bool { return strings.Contains(fmt.Sprint(graph.Coverage), "Roslyn from .NET SDK") }
	graph, err = BuildFileGraph(context.Background(), root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(graph.Imports["A.cs"], "B.cs") || !byRoslyn() {
		t.Fatalf("imports = %v, coverage = %+v", graph.Imports, graph.Coverage)
	}

	// Closing stdin, as the death of codemap does, ends the helper at once.
	cmd := exec.Command(command[0], append(command[1:], root)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, "A.cs\nB.cs\n\n"); err != nil {
		t.Fatal(err)
	}
	stdin.Close()
	if err := cmd.Wait(); err == nil {
		t.Fatal("the helper ran to the end with stdin closed")
	}

	old := csharpRoslynTimeout
	csharpRoslynTimeout = time.Nanosecond
	defer func() { csharpRoslynTimeout = old }()
	graph, err = BuildFileGraph(context.Background(), root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if byRoslyn() {
		t.Fatal("the helper outlived its time limit")
	}
}

// Names that no declaration spells the usual way must still bind.
func TestCSharpRoslynIndirectNames(t *testing.T) {
	if s, err := NewAstGrepScanner(); err != nil {
		t.Skip("ast-grep not available")
	} else {
		s.Close()
	}
	if _, err := findRoslyn(context.Background()); err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	for name, text := range map[string]string{
		"B.cs":       "namespace Shop { public class B {} }",
		"Global.cs":  "global using Renamed = Shop.B;",
		"UsesIt.cs":  "class UsesIt { object o = new Renamed(); }",
		"Main.cs":    "System.Console.WriteLine();",
		"UsesTop.cs": "class UsesTop { Program p; }",
		"Handler.cs": "public delegate void Handler(int x);",
		"Holder.cs":  "class Holder { public Handler H; }",
		"Calls.cs":   "class Calls { void M(Holder b) { b.H.Invoke(1); } }",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	graph, err := BuildFileGraph(context.Background(), root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{"UsesIt.cs": "B.cs", "UsesTop.cs": "Main.cs", "Calls.cs": "Handler.cs"} {
		if !slices.Contains(graph.Imports[from], to) {
			t.Errorf("%s -> %s missing: %v", from, to, graph.Imports)
		}
	}
}

// Nobody reads the result of a cancelled call, but the time limit is worth a line.
func TestCSharpRoslynSaysWhyItStopped(t *testing.T) {
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	stderrOf := func(ctx context.Context) string {
		path := filepath.Join(t.TempDir(), "stderr")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stderr
		os.Stderr = file
		defer func() { os.Stderr = old }()
		if _, ok := addCSharpRoslynEdges(ctx, t.TempDir(), []FileInfo{{Path: "A.cs", Ext: ".cs"}}, &FileGraph{}); ok {
			t.Error("a stopped run returned a graph")
		}
		file.Close()
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := stderrOf(cancelled); got != "" {
		t.Errorf("a cancelled call printed %q", got)
	}

	old := csharpRoslynTimeout
	csharpRoslynTimeout = time.Nanosecond
	defer func() { csharpRoslynTimeout = old }()
	if got := stderrOf(context.Background()); !strings.Contains(got, "Roslyn failed (context deadline exceeded)") {
		t.Errorf("the time limit printed %q", got)
	}
}

func TestCSharpRoslynNotFound(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	t.Setenv("ProgramFiles(x86)", empty)
	if _, err := findRoslyn(context.Background()); !errors.Is(err, errNoRoslyn) {
		t.Fatalf("err = %v", err)
	}
}

// Runs on the Windows CI runner, which has Visual Studio.
func TestCSharpRoslynVisualStudio(t *testing.T) {
	toolchain, ok := findVisualStudio(context.Background())
	if !ok {
		t.Skip("no Visual Studio")
	}
	command, err := buildCSharpRoslyn(context.Background(), toolchain)
	if err != nil {
		t.Fatalf("cannot build the helper with %s: %v", toolchain, err)
	}
	root := t.TempDir()
	for name, text := range map[string]string{"A.cs": "class A { B b; }", "B.cs": "public class B {}"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runCSharpRoslyn(context.Background(), toolchain, root, "A.cs\nB.cs\n\n")
	if err != nil || !strings.Contains(string(out), "A.cs\tB.cs") {
		t.Fatalf("%s: %q, %v (%v)", toolchain, out, err, command)
	}
}

// A Roslyn older than the code would give fewer links than name matching.
func TestCSharpRoslynUnreadableSyntax(t *testing.T) {
	if _, err := findRoslyn(context.Background()); err != nil {
		t.Skip(err)
	}
	if s, err := NewAstGrepScanner(); err != nil {
		t.Skip("ast-grep not available")
	} else {
		s.Close()
	}
	root := t.TempDir()
	for name, text := range map[string]string{
		"A.cs": "class A { B b; }",
		"B.cs": "public class B {}",
		// Stands for syntax from a later C#.
		"C.cs": "class C { void M() { <<< later >>> } }",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEMAP_TRY_ROSLYN", "true")
	graph, err := BuildFileGraph(context.Background(), root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(graph.Coverage), "Roslyn") || !slices.Contains(graph.Imports["A.cs"], "B.cs") {
		t.Fatalf("imports = %v, coverage = %+v", graph.Imports, graph.Coverage)
	}
}
