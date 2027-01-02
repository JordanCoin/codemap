package scanner

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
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
	ix.parse("A.cs", csharpTokens([]byte(src)))
	if len(ix.types["Run"]) != 1 || ix.types["Run"][0].arity != 1 || len(ix.types["Task"]) != 0 {
		t.Fatalf("delegate declarations = %v", ix.types)
	}
}

// Searches that start over at each token stop after csharpLookahead tokens.
// Without that, parsing took time quadratic in the input (#329 review). This
// checks where they stop, not seconds, which vary too much between machines.
func TestCSharpSearchesStopAtLookahead(t *testing.T) {
	parse := func(src string) *csharpIndex {
		ix := &csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
		ix.parse("A.cs", csharpTokens([]byte(src)))
		return ix
	}
	list := func(n int) string { return "<" + strings.Repeat("T,", n-1) + "T>" }
	for name, found := range map[string]func(n int) bool{
		"type arguments": func(n int) bool {
			return csharpArity(csharpTokens([]byte(list(n))), 0) == n
		},
		"delegate name": func(n int) bool {
			return len(parse("delegate " + strings.Repeat("a ", n) + "Run(int x);").types["Run"]) == 1
		},
		"type parameters before a name": func(n int) bool {
			return len(parse("static class C { void Ext" + list(n) + "(this int x) {} }").extensions["Ext"]) == 1
		},
		"qualified name": func(n int) bool {
			namespace := strings.Repeat("N.", n-1) + "N"
			ix := csharpIndex{types: map[string][]csharpType{"T": {{namespace: namespace, path: "T.cs"}}}}
			return ix.references(ix.parse("A.cs", csharpTokens([]byte("class A : "+namespace+".T {}"))), nil)["T.cs"]
		},
	} {
		if !found(10) {
			t.Errorf("%s: a short one was not read", name)
		}
		if found(csharpLookahead + 10) {
			t.Errorf("%s: read past %d tokens", name, csharpLookahead)
		}
	}
}

// A .NET call such as Count() must not link a same-named extension method.
func TestCSharpStandardMethodNamesLinkNoExtension(t *testing.T) {
	ix := csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
	ix.parse("Ext.cs", csharpTokens([]byte("namespace A; static class Ext { public static int Count(this int x) => x; public static int Twice(this int x) => x; }")))
	for call, linked := range map[string]bool{"Count": false, "Twice": true} {
		caller := ix.parse("B.cs", csharpTokens([]byte("namespace A; class B { int M(int y) => y."+call+"(); }")))
		if got := ix.references(caller, nil)["Ext.cs"]; got != linked {
			t.Errorf("%s: linked = %v, want %v", call, got, linked)
		}
	}
}

// The splitter replaced this expression, which took a third of a graph build.
func TestCSharpTokensMatchTheExpressionTheyReplaced(t *testing.T) {
	pattern := regexp.MustCompile(`[\p{L}_][\p{L}\p{N}_]*|\S`)
	for _, src := range []string{
		"", " ", "a", "a1_b é2 ²x ٣", "class A<T> : B.C, D { int x = 1; }", "x\v\f\u0085\u00a0y", "bad \xff\xfe byte", "日本 = ñ?.a[0]",
	} {
		want := pattern.FindAllString(string(blankCSharp([]byte(src))), -1)
		if got := csharpTokens([]byte(src)); !slices.Equal(got, want) {
			t.Errorf("csharpTokens(%q) = %q, want %q", src, got, want)
		}
	}
}
