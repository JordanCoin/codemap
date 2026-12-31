package scanner

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

// expected-edges.txt was resolved by Roslyn, so this measures the resolver
// against the compiler without needing .NET.
func TestCSharpGraphAgainstRoslynEdges(t *testing.T) {
	if scanner, err := NewAstGrepScanner(); err != nil {
		t.Skip("ast-grep not available")
	} else {
		scanner.Close()
	}
	const root = "../testdata/symbol-imports-csharp"
	data, err := os.ReadFile(root + "/expected-edges.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
			want[line] = true
		}
	}
	graph, err := BuildFileGraph(context.Background(), root, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	var found, total int
	var extra []string
	got := map[string]bool{}
	for from, targets := range graph.Imports {
		for _, to := range targets {
			total++
			edge := from + " -> " + to
			got[edge] = true
			if want[edge] {
				found++
			} else {
				extra = append(extra, edge)
			}
		}
	}
	var missed []string
	for edge := range want {
		if !got[edge] {
			missed = append(missed, edge)
		}
	}
	recall, precision := float64(found)/float64(len(want)), float64(found)/float64(total)
	t.Logf("recall %.3f precision %.3f\nmissed %s\nextra %s", recall, precision, strings.Join(missed, "\n  "), strings.Join(extra, "\n  "))
	if recall < 0.9 || precision < 0.9 {
		t.Errorf("recall %.3f, precision %.3f; want both >= 0.9", recall, precision)
	}
}

func TestCSharpTypeNames(t *testing.T) {
	src := `var a = "Hidden"; var b = @"x""Hidden"; var c = $"{{Hidden}} {Shown.Value:N2}";
var d = """ Hidden """; // Hidden
/* Hidden */ char e = '"';
#pragma warning disable Hidden
delegate Task<T> Run<T>(T x);`
	got := string(blankCSharp([]byte(src)))
	if strings.Contains(got, "Hidden") || !strings.Contains(got, "Shown.Value") {
		t.Fatalf("blanked source = %q", got)
	}
	ix := csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
	ix.parse("A.cs", []byte(src))
	if len(ix.types["Run"]) != 1 || ix.types["Run"][0].arity != 1 || len(ix.types["Task"]) != 0 {
		t.Fatalf("delegate declarations = %v", ix.types)
	}
}

// Each input once took time quadratic in its length (#329 review). Growth is
// compared, not seconds, so a slow or race-instrumented run does not fail:
// four times the input takes 4 to 5 times as long, or 16 if quadratic.
func TestCSharpParseStaysLinear(t *testing.T) {
	const n = 2 * csharpLookahead
	for name, input := range map[string]func(int) string{
		"open generics":  func(n int) string { return strings.Repeat("a<b,", n) },
		"closing angles": func(n int) string { return "static class C {" + strings.Repeat("a>(this ", n) + "}" },
		"dotted chain":   func(n int) string { return strings.Repeat("a.", n) + "a" },
		"dotted using":   func(n int) string { return "using " + strings.Repeat("a.", n) + "a;" },
		"delegates":      func(n int) string { return strings.Repeat("delegate ", n) },
		"mid-line hash":  func(n int) string { return strings.Repeat("x # ", n) },
	} {
		// The fastest of three runs drops pauses from other work.
		fastest := func(src []byte) time.Duration {
			best := time.Duration(math.MaxInt64)
			for range 3 {
				ix := csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
				start := time.Now()
				ix.references(ix.parse("A.cs", src), nil)
				best = min(best, time.Since(start))
			}
			return best
		}
		small, large := fastest([]byte(input(n))), fastest([]byte(input(4*n)))
		// Below this, timer noise decides the ratio and nothing is slow.
		if large > 10*time.Millisecond && large > 9*small {
			t.Errorf("%s: 4x the input took %.1fx as long (%s, then %s)", name, float64(large)/float64(small), small, large)
		}
	}
}

// A .NET call such as Count() must not link a same-named extension method.
func TestCSharpStandardMethodNamesLinkNoExtension(t *testing.T) {
	ix := csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
	ix.parse("Ext.cs", []byte("namespace A; static class Ext { public static int Count(this int x) => x; public static int Twice(this int x) => x; }"))
	for call, linked := range map[string]bool{"Count": false, "Twice": true} {
		caller := ix.parse("B.cs", []byte("namespace A; class B { int M(int y) => y."+call+"(); }"))
		if got := ix.references(caller, nil)["Ext.cs"]; got != linked {
			t.Errorf("%s: linked = %v, want %v", call, got, linked)
		}
	}
}
