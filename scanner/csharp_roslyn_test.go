package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"codemap/internal/projectpath"
)

// After each edit, kept links must be those of a run from scratch, and an edit
// that can move another file's links must not keep them.
func TestCSharpRoslynCache(t *testing.T) {
	toolchain, err := findRoslyn(context.Background())
	if err != nil {
		t.Skip(err)
	}
	command, err := buildCSharpRoslyn(context.Background(), toolchain)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	files := map[string]string{
		"Order.cs":  "namespace Shop { public class Order { public Money Total() { return null; } } }",
		"Money.cs":  "namespace Shop { public class Money { public int Cents; } }",
		"Price.cs":  "namespace Shop { public class Price { public int Cents; } }",
		"Report.cs": "namespace Shop { public class Report { int Sum(Order o) { return o.Total().Cents; } } }",
		"Other.cs":  "namespace Shop { public class Other { int Get() => 1; public int P { get { return 1; } } } }",
	}
	usings := []string{"System"}
	links := func(ctx context.Context, root string) (map[string][]string, error) {
		return csharpRoslynEdges(ctx, command, root, slices.Sorted(maps.Keys(files)), usings)
	}
	write := func(root, name string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(files[name]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name := range files {
		write(root, name)
	}
	cached := func() (cache roslynCache) {
		if !readCache(root, roslynCacheFile, &cache) {
			t.Fatal("nothing was cached")
		}
		return cache
	}
	if _, err := links(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codemap")); err == nil {
		t.Error("a project without state got some")
	}
	if _, err := projectpath.CheckedRuntimeCodemapDir(root); err != nil {
		t.Fatal(err)
	}
	if _, err := links(context.Background(), root); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name, file, text string // an empty text deletes the file
		reuses           bool   // the links of the other files
		from, to         string // a link that must be there afterwards
	}{
		{"method body", "Other.cs", "namespace Shop { public class Other { int Get() => new Price().Cents; public int P { get { return 1; } } } }", true, "Other.cs", "Price.cs"},
		{"accessor body", "Other.cs", "namespace Shop { public class Other { int Get() => 1; public int P { get { return new Money().Cents; } } } }", true, "Other.cs", "Money.cs"},
		{"comment", "Order.cs", "namespace Shop { /* new */ public class Order { public Money Total() { return null; } } }", true, "Report.cs", "Money.cs"},
		{"return type", "Order.cs", "namespace Shop { public class Order { public Price Total() { return null; } } }", false, "Report.cs", "Price.cs"},
		{"directive in a body", "Order.cs", "namespace Shop { public class Order { public Price Total() {\n#nullable enable\nreturn null; } } }", false, "Report.cs", "Price.cs"},
		{"new file", "Extra.cs", "namespace Shop { public class Extra { Order o; } }", false, "Extra.cs", "Order.cs"},
		{"top-level statement", "Extra.cs", "var o = new Shop.Order();", false, "Extra.cs", "Order.cs"},
		{"another top-level statement", "Extra.cs", "var o = new Shop.Other();", false, "Extra.cs", "Other.cs"},
		{"deleted file", "Extra.cs", "", false, "Report.cs", "Order.cs"},
	} {
		before := cached().Surface
		files[step.file] = step.text
		write(root, step.file)
		if step.text == "" {
			delete(files, step.file)
			if err := os.Remove(filepath.Join(root, step.file)); err != nil {
				t.Fatal(err)
			}
		}
		got, err := links(context.Background(), root)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if reused := cached().Surface == before; reused != step.reuses {
			t.Errorf("%s: reused the other files' links: %v, want %v", step.name, reused, step.reuses)
		}
		if !slices.Contains(got[step.from], step.to) {
			t.Errorf("%s: %s -> %s missing: %v", step.name, step.from, step.to, got)
		}
		if !step.reuses {
			continue // that run was one from scratch
		}
		scratch := t.TempDir()
		for name := range files {
			write(scratch, name)
		}
		if want, err := links(context.Background(), scratch); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: from the cache %v, from scratch %v, %v", step.name, got, want, err)
		}
	}

	// With a cancelled context the helper cannot start, so only an answer that
	// needs no helper comes back.
	time.Sleep(racyWindow + 100*time.Millisecond)
	want, err := links(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := links(cancelled, root); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("nothing changed: %v, %v, want %v", got, err, want)
	}
	usings = append(usings, "Shop")
	if _, err := links(cancelled, root); err == nil {
		t.Error("another global using was answered from the cache")
	}
	usings = usings[:1]
	delete(files, "Other.cs")
	if _, err := links(cancelled, root); err == nil {
		t.Error("a missing file was answered from the cache")
	}
}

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
	out, err := runCSharpRoslyn(context.Background(), command, root, "A.cs\nB.cs\n\n")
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
