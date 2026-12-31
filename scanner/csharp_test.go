package scanner

import (
	"context"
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

// Each input once took time quadratic in its length (#329 review).
func TestCSharpParseStaysLinear(t *testing.T) {
	const n = 50000
	for name, src := range map[string]string{
		"open generics":  strings.Repeat("a<b,", n),
		"closing angles": "static class C {" + strings.Repeat("a>(this ", n) + "}",
		"dotted chain":   strings.Repeat("a.", n) + "a",
		"dotted using":   "using " + strings.Repeat("a.", n) + "a;",
		"delegates":      strings.Repeat("delegate ", n),
		"mid-line hash":  strings.Repeat("x # ", n),
	} {
		ix := csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
		start := time.Now()
		ix.references(ix.parse("A.cs", []byte(src)), nil)
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: %s for %d bytes", name, took, len(src))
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
