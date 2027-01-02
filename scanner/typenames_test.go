package scanner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// typeNameImports writes files, runs the resolver and returns what from imports.
func typeNameImports(t *testing.T, from string, files map[string]string) []string {
	t.Helper()
	root := t.TempDir()
	var infos []FileInfo
	for name, body := range files {
		writeWorkspaceFile(t, root, name, body)
		infos = append(infos, FileInfo{Path: name})
	}
	fg := &FileGraph{Imports: map[string][]string{}, Importers: map[string][]string{}}
	addTypeNameEdges(root, infos, fg)
	got := slices.Clone(fg.Imports[from])
	slices.Sort(got)
	return got
}

func TestTypeNameEdges(t *testing.T) {
	tests := []struct {
		name, from string
		files      map[string]string
		want       []string
	}{
		{"java import, own package, wildcard, static, nested, full name", "src/a/App.java", map[string]string{
			"src/a/App.java": "package a;\nimport b.Explicit;\nimport static c.Statics.run;\nimport d.*;\nimport e.Outer.Inner;\n" +
				"class App extends Near { Explicit x; Wild w; Inner i; java.util.List l = f.Full.of(); }",
			"src/a/Near.java":     "package a;\nclass Near {}",
			"src/b/Explicit.java": "package b;\npublic class Explicit {}",
			"src/c/Statics.java":  "package c;\npublic class Statics { public static void run() {} }",
			"src/d/Wild.java":     "package d;\npublic record Wild(int a) {}",
			"src/d/Unused.java":   "package d;\npublic class Unused {}",
			"src/e/Outer.java":    "package e;\npublic class Outer { public static class Inner {} }",
			"src/f/Full.java":     "package f;\npublic class Full {}",
		}, []string{"src/a/Near.java", "src/b/Explicit.java", "src/c/Statics.java", "src/d/Wild.java", "src/e/Outer.java", "src/f/Full.java"}},
		{"an import beats a class of the same name in the own package", "a/App.java", map[string]string{
			"a/App.java":  "package a;\nimport b.Node;\nclass App { Node n; }",
			"a/Node.java": "package a;\nclass Node {}",
			"b/Node.java": "package b;\npublic class Node {}",
		}, []string{"b/Node.java"}},
		{"names in comments, strings, text blocks and characters are not uses", "a/App.java", map[string]string{
			"a/App.java":   "package a;\n/* Other */ // Other\nclass App { char q = '\"'; String s = \"Other \\\" Other\"; String b = \"\"\"\n Other \\\"\"\" Other\n\"\"\"; char e = '\\''; Real r; }",
			"a/Other.java": "package a;\nclass Other {}",
			"a/Real.java":  "package a;\nclass Real {}",
		}, []string{"a/Real.java"}},
		{"the nearest of two declarations", "x/src/main/a/App.java", map[string]string{
			"x/src/main/a/App.java":  "package a;\nimport b.Node;\nclass App {}",
			"x/src/main/b/Node.java": "package b;\npublic class Node {}",
			"y/src/main/b/Node.java": "package b;\npublic class Node {}",
		}, []string{"x/src/main/b/Node.java"}},
		{"java calls kotlin's top-level functions through the file's class", "a/App.java", map[string]string{
			"a/App.java":  "package a;\nclass App { int x = UtilKt.twice(1); }",
			"a/util.kt":   "package a\nfun twice(n: Int) = n * 2",
			"a/Other.kt":  "package a\nclass Other",
			"a/Third.txt": "UtilKt",
		}, []string{"a/util.kt"}},
		{"kotlin functions, alias, template", "a/App.kt", map[string]string{
			"a/App.kt":   "package a\nimport b.Long as Short\nimport b.shout\nfun main() { helper(); \"\".shout(); println(\"${Templated.X} Quoted\") }\nval s: Short? = null",
			"a/Help.kt":  "package a\nfun helper() {}",
			"a/T.kt":     "package a\nobject Templated { const val X = 1 }",
			"a/Q.kt":     "package a\nclass Quoted",
			"b/Long.kt":  "package b\nclass Long",
			"b/Shout.kt": "package b\nfun String.shout() = uppercase()",
		}, []string{"a/Help.kt", "a/T.kt", "b/Long.kt", "b/Shout.kt"}},
		{"a plain kotlin call does not reach an extension of the package", "a/App.kt", map[string]string{
			"a/App.kt": "package a\nclass App : ArrayList<Int>() { fun has() = contains(1) }",
			"a/Ext.kt": "package a\nfun <T> List<T>.contains(x: T, y: T) = true",
		}, nil},
		{"scala selectors, enclosing package, package object, imported package", "a/b/App.scala", map[string]string{
			"a/b/App.scala":     "package a\npackage b\nimport a.c.{One, Two => Deux, _}\nimport a.d\nclass App(val hidden: Int) extends Up { new Three; new d.Four; shared(1) }",
			"a/c/One.scala":     "package a.c\nclass One",
			"a/c/Two.scala":     "package a.c\ntrait Two",
			"a/c/Three.scala":   "package a.c\nclass Three",
			"a/c/Not.scala":     "package a.c\nclass Not",
			"a/d/Four.scala":    "package a.d\nclass Four",
			"a/Up.scala":        "package a\nclass Up",
			"a/b/package.scala": "package a\npackage object b { def shared(x: Int) = x }",
			"a/b/Hid.scala":     "package a.b\nclass Hid(val println: Int)",
		}, []string{"a/Up.scala", "a/b/package.scala", "a/c/One.scala", "a/c/Three.scala", "a/c/Two.scala", "a/d/Four.scala"}},
		{"php use, group, alias, own namespace, full name, attribute, function", "src/App.php", map[string]string{
			"src/App.php": "<?php\nnamespace App;\nuse Lib\\{One, Two as Zwei};\nuse function Lib\\run;\n" +
				"#[Attr(1)]\nclass App extends \\Other\\Base { function f(near $x) { run(); global_help(); return new Zwei(One::class); } }\n",
			"lib/One.php":    "<?php\nnamespace Lib;\nclass One {}",
			"lib/Two.php":    "<?php\nnamespace Lib;\ninterface Two {}",
			"lib/run.php":    "<?php\nnamespace Lib;\nfunction run() {}",
			"lib/Base.php":   "<?php\nnamespace Other;\nabstract class Base {}",
			"src/Near.php":   "<?php\nnamespace App;\nenum Near {}",
			"src/Attr.php":   "<?php\nnamespace App;\nclass Attr {}",
			"help.php":       "<?php\nfunction global_help() {}",
			"src/Unused.php": "<?php\nnamespace App;\nclass Unused {}",
		}, []string{"help.php", "lib/Base.php", "lib/One.php", "lib/Two.php", "lib/run.php", "src/Attr.php", "src/Near.php"}},
		{"php text outside tags, heredocs and strings are not uses", "a.php", map[string]string{
			"a.php":     "<h1>new Other()</h1><?php // Other\n$a = <<<EOT\nnew Other()\nEOT;\n$b = 'new Other()'; # new Other()\n$c = new Real(); ?> new Other() ",
			"other.php": "<?php class Other {}",
			"real.php":  "<?php class Real {}",
		}, []string{"real.php"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := typeNameImports(t, test.from, test.files); !slices.Equal(got, test.want) {
				t.Errorf("imports of %s\n got %q\nwant %q", test.from, got, test.want)
			}
		})
	}
}

// A scanned repo is untrusted: unfinished and repetitive source must neither
// panic nor take time that grows with the square of its size.
func TestNameLexerSurvivesHostileSource(t *testing.T) {
	pieces := []string{"\"", "'", "`", "\"\"\"", "${", "\"${", "/*", "<<<A\n", "<?php ", "?>", "<?", "{", "}", "(", "<", "fun <", "a.", "import a.{b,", "package a{", "class ", "\\", "use A\\{", "\xff", "$", "#[", "\\a"}
	parse := func(language, piece string, size int) time.Duration {
		src := strings.Repeat(piece, size/len(piece))
		if language == "php" {
			src = "<?php " + src
		}
		f := &nameFile{path: "a", language: language}
		start := time.Now()
		if tokens := nameTokens([]byte(src), nameDialects[language]); language == "php" {
			f.parsePHP(tokens)
		} else {
			f.parseJVM(tokens)
		}
		return time.Since(start)
	}
	for _, piece := range pieces {
		for language := range nameDialects {
			// 16 times the source takes about 16 times as long, or 256 if the
			// time grows with the square. Comparing the two keeps a slow
			// machine from failing the test.
			large := parse(language, piece, 80_000)
			if large < 200*time.Millisecond {
				continue
			}
			if small := parse(language, piece, 5_000); large > 80*small {
				t.Errorf("%s: %q repeated: 5 kB took %s, 80 kB %s", language, piece, small, large)
			}
		}
	}
}

func TestTypeNameEdgesIgnoreUnreadableFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "Gone.java"), 0o755); err != nil {
		t.Fatal(err)
	}
	fg := &FileGraph{Imports: map[string][]string{}, Importers: map[string][]string{}}
	if names := addTypeNameEdges(root, []FileInfo{{Path: "Gone.java"}, {Path: "missing.php"}}, fg); len(names.languages)+len(fg.Imports) > 0 {
		t.Errorf("got %v, %v", names.languages, fg.Imports)
	}
}
