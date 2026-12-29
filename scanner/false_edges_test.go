package scanner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func falseEdgeGraph(t *testing.T, files map[string]string) *FileGraph {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	graph, err := BuildFileGraph(context.Background(), dir, Filters{})
	if err != nil {
		t.Fatalf("build graph: %v", err)
	}
	return graph
}

func assertImports(t *testing.T, graph *FileGraph, from string, want ...string) {
	t.Helper()
	got := slices.Clone(graph.Imports[from])
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s imports = %v, want %v", from, got, want)
	}
}

func TestCAngleIncludeOfStandardHeaderStaysExternal(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"src/fs.c":           "#include <errno.h>\n#include <uv/errno.h>\n#include <uv.h>\n",
		"include/uv.h":       "#include <errno.h>\n",
		"include/uv/errno.h": "int e;\n",
	})
	assertImports(t, graph, "src/fs.c", "include/uv/errno.h", "include/uv.h")
	assertImports(t, graph, "include/uv.h")
}

func TestCQuotedIncludeFindsSameNamedProjectHeader(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"src/compat.c": "#include \"errno.h\"\n",
		"src/errno.h":  "int e;\n",
		"src/both.c":   "#ifdef A\n#include <errno.h>\n#else\n#include \"errno.h\"\n#endif\n",
	})
	assertImports(t, graph, "src/compat.c", "src/errno.h")
	assertImports(t, graph, "src/both.c", "src/errno.h")
}

func TestCppExtensionlessIncludeNeverGainsAnExtension(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"absl/strings/str.h":     "#include <memory>\n#include <utility>\n#include <absl/memory/memory.h>\n#include \"absl/utility/utility.h\"\n",
		"absl/memory/memory.h":   "int m;\n",
		"absl/utility/utility.h": "int u;\n",
		"memory/other.cc":        "int o;\n",
	})
	assertImports(t, graph, "absl/strings/str.h", "absl/memory/memory.h", "absl/utility/utility.h")
}

func TestCQuotedIncludePrefersIncluderDirectoryThenClosest(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"internal.h":          "int r;\n",
		"src/unix/internal.h": "int u;\n",
		"src/win/internal.h":  "int w;\n",
		"src/unix/process.c":  "#include \"internal.h\"\n",
		"src/unix/sub/deep.c": "#include \"internal.h\"\n",
		"src/common.c":        "#include \"../src/win/internal.h\"\n",
		"lib/a/x.c":           "#include \"thing.h\"\n",
		"lib/a/b/thing.h":     "int near;\n",
		"other/thing.h":       "int far;\n",
		"lib/y.c":             "#include \"plat.h\"\n",
		"lib/win/plat.h":      "int w;\n",
		"lib/unix/plat.h":     "int u;\n",
		"tool/z.c":            "#include \"sdk/api.h\"\n",
		"sdk/api.h":           "int root;\n",
		"vendor/sdk/api.h":    "int vendored;\n",
	})
	assertImports(t, graph, "src/unix/process.c", "src/unix/internal.h")
	assertImports(t, graph, "src/unix/sub/deep.c", "src/unix/internal.h")
	assertImports(t, graph, "src/common.c", "src/win/internal.h")
	assertImports(t, graph, "lib/a/x.c", "lib/a/b/thing.h")
	// No way to pick without the -I order: an edge to each is the honest answer.
	assertImports(t, graph, "lib/y.c", "lib/win/plat.h", "lib/unix/plat.h")
	assertImports(t, graph, "tool/z.c", "sdk/api.h")
}

func TestCIncludeOfDifferentlyCasedNameIsNotTheIncluder(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"include/freertos.h": "#include \"FreeRTOS.h\"\n",
		"src/a.c":            "#include \"FreeRTOS.h\"\n",
	})
	assertImports(t, graph, "include/freertos.h")
	assertImports(t, graph, "src/a.c")
}

func TestFileNeverImportsItself(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"pkg/__init__.py": "from pkg import helper\nimport pkg\n",
		"pkg/helper.py":   "x = 1\n",
		"a.h":             "#include \"a.h\"\n",
		"lua/mod.lua":     "local m = require(\"mod\")\n",
	})
	assertImports(t, graph, "a.h")
	assertImports(t, graph, "lua/mod.lua")
	if slices.Contains(graph.Imports["pkg/__init__.py"], "pkg/__init__.py") {
		t.Fatalf("self edge: %v", graph.Imports["pkg/__init__.py"])
	}
}

func TestLuaModuleResolvesThroughPackagePathBeforeSuffix(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"plugin/telescope.lua":            "local t = require(\"telescope\")\n",
		"lua/telescope/init.lua":          "local u = require(\"telescope.utils\")\nlocal g = require(\"telescope.actions\")\n",
		"lua/telescope/utils.lua":         "return {}\n",
		"lua/telescope/actions/init.lua":  "return {}\n",
		"lua/telescope/actions/other.lua": "return {}\n",
		"app/main.lua":                    "local s = require(\"src.nested.mod\")\nlocal r = require(\"nested.mod\")\n",
		"src/nested/mod.lua":              "return {}\n",
	})
	assertImports(t, graph, "plugin/telescope.lua", "lua/telescope/init.lua")
	assertImports(t, graph, "lua/telescope/init.lua", "lua/telescope/utils.lua", "lua/telescope/actions/init.lua")
	assertImports(t, graph, "app/main.lua", "src/nested/mod.lua")
}

func TestPythonSuffixMatchRequiresARealImportRoot(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"src/_pytest/__init__.py":   "",
		"src/_pytest/pathlib.py":    "from pathlib import Path\nimport warnings\n",
		"src/_pytest/warnings.py":   "import warnings\n",
		"src/_pytest/nodes.py":      "from _pytest.pathlib import x\nfrom _pytest import warnings\n",
		"scripts/release.py":        "from pathlib import Path\nimport helper\n",
		"scripts/helper.py":         "",
		"examples/shop/__init__.py": "",
		"examples/shop/models.py":   "",
		"examples/run.py":           "from shop.models import Item\n",
	})
	assertImports(t, graph, "src/_pytest/pathlib.py")
	assertImports(t, graph, "src/_pytest/warnings.py")
	assertImports(t, graph, "src/_pytest/nodes.py", "src/_pytest/pathlib.py", "src/_pytest/warnings.py")
	assertImports(t, graph, "scripts/release.py", "scripts/helper.py")
	assertImports(t, graph, "examples/run.py", "examples/shop/models.py")
}

func TestSwiftReferencesInCommentsAndStringsAreNotEdges(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"Sources/Decl.swift": "struct CommentOnly {}\nstruct BlockOnly {}\nstruct StringOnly {}\nstruct RawOnly {}\nstruct TripleOnly {}\nstruct Interpolated {}\nstruct RawInterp {}\nstruct Plain {}\nstruct AfterStray {}\n",
		"Sources/Only.swift": strings.Join([]string{
			"func only() {}",
			"// CommentOnly",
			"/* BlockOnly /* nested */ BlockOnly */",
			`let a = "StringOnly"`,
			`let b = #"RawOnly \(RawOnly) "quoted" "#`,
			`let c = """`,
			`  TripleOnly "still inside"`,
			`  """`,
		}, "\n") + "\n",
		"Sources/Real.swift": strings.Join([]string{
			"func real() {}",
			`let d = "x \(Interpolated.make("StringOnly")) y"`,
			`let e = #"x \#(RawInterp.y) y"#`,
			`let url = "http://example.com" // CommentOnly`,
			`let p = Plain()`,
			`let stray = "unterminated`,
			`let q = AfterStray()`,
		}, "\n") + "\n",
	})
	assertImports(t, graph, "Sources/Only.swift")
	assertImports(t, graph, "Sources/Real.swift", "Sources/Decl.swift")
}

func TestSwiftNestedAndPrivateTypeNamesAreNotEdges(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"Sources/Client.swift": strings.Join([]string{
			"struct NetworkClient {",
			"  enum State { case idle }",
			"  enum Failure: Error { case offline }",
			"}",
			"private struct Helper {}",
			"fileprivate enum Hidden { struct Inner {} }",
			"struct Response {}",
		}, "\n") + "\n",
		"Sources/NetworkClient+Retry.swift": "extension NetworkClient {\n  struct RetryPolicy {}\n}\nprivate extension NetworkClient {\n  struct Secret {}\n}\n",
		// Shares only nested, private and redeclared names with Client.swift.
		"Sources/Format.swift":  "struct Response {}\nstruct TextFormat {\n  @State var s = 0\n  let r: Response\n  let f: Failure\n  let h: Helper\n  let i: (Hidden, Inner)\n  let p: RetryPolicy\n}\n",
		"Sources/Screen.swift":  "struct Screen { let s: NetworkClient.State }\n",
		"Sources/Runner.swift":  "struct Runner { let p: NetworkClient.RetryPolicy }\n",
		"Sources/Secret.swift":  "struct Vault { let c: NetworkClient; let s: Secret }\n",
		"Sources/Decoder.swift": "struct Decoder { let r: Response }\n",
	})
	assertImports(t, graph, "Sources/Format.swift")
	assertImports(t, graph, "Sources/Screen.swift", "Sources/Client.swift")
	assertImports(t, graph, "Sources/Runner.swift", "Sources/Client.swift", "Sources/NetworkClient+Retry.swift")
	assertImports(t, graph, "Sources/Secret.swift", "Sources/Client.swift")
	assertImports(t, graph, "Sources/Decoder.swift", "Sources/Client.swift", "Sources/Format.swift")
}

func TestSwiftPrivacyIsReadFromModifiersOnly(t *testing.T) {
	for text, want := range map[string]bool{
		`@available(*, deprecated, message: "private API (old), avoid") public struct Legacy {}`: false,
		"@_spi(private) public struct Legacy {}":                                                 false,
		"/* private */ struct Legacy {}":                                                         false,
		"@objc(Old) private final class Legacy {}":                                               true,
		"@MainActor\nfileprivate\nstruct Legacy {}":                                              true,
	} {
		decl, ok := parseSwiftDecl(text)
		if !ok || decl.name != "Legacy" || decl.private != want {
			t.Errorf("parseSwiftDecl(%q) = %+v, %v, want private %v", text, decl, ok, want)
		}
	}
	graph := falseEdgeGraph(t, map[string]string{
		"Legacy.swift": "@available(*, deprecated, message: \"private API, avoid\")\npublic struct LegacyClient { struct Options {} }\n@_spi(private) public struct Hook {}\n",
		"Client.swift": "struct User { let c: LegacyClient }\n",
		"Spi.swift":    "struct Other { let h: Hook }\n",
	})
	assertImports(t, graph, "Client.swift", "Legacy.swift")
	assertImports(t, graph, "Spi.swift", "Legacy.swift")
}

func TestSwiftOnlyTopLevelRedeclarationHidesAnotherFilesType(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"Response.swift": "struct Response {}\n",
		"Nested.swift":   "struct Wrapper { struct Response {} }\nstruct Decoder2 { let r: Response }\n",
		"Local.swift":    "func make() { struct Response {} }\nstruct Decoder3 { let r: Response }\n",
		"TopLevel.swift": "private struct Response {}\nstruct Decoder4 { let r: Response }\n",
	})
	assertImports(t, graph, "Nested.swift", "Response.swift")
	assertImports(t, graph, "Local.swift", "Response.swift")
	assertImports(t, graph, "TopLevel.swift")
}

func TestSwiftNestedTypeInheritedBySubclassIsAnEdge(t *testing.T) {
	graph := falseEdgeGraph(t, map[string]string{
		"BaseVC.swift":     "class BaseVC<T> { enum Mode { case one } }\n",
		"ChildVC.swift":    "class ChildVC<T: Equatable>: BaseVC<T> {}\n",
		"GrandVC.swift":    "final class GrandVC: ChildVC<Int>, Sendable {}\n",
		"ChildExt.swift":   "extension ChildVC { func go(_ m: Mode) {} }\n",
		"GrandExt.swift":   "extension GrandVC { func go(_ m: Mode) {} }\n",
		"Unrelated.swift":  "struct Unrelated { let m: Mode }\n",
		"ArrayExt.swift":   "extension Array { struct Chunker {} }\n",
		"NamesArray.swift": "struct Named { let c = Array<Int>.Chunker() }\n",
		// Known limit, stated in swiftTypeReferenceNote.
		"Sugar.swift": "struct Sugar { let c = [Int].Chunker() }\n",
	})
	assertImports(t, graph, "ChildExt.swift", "BaseVC.swift", "ChildVC.swift")
	assertImports(t, graph, "GrandExt.swift", "BaseVC.swift", "GrandVC.swift")
	assertImports(t, graph, "Unrelated.swift")
	assertImports(t, graph, "NamesArray.swift", "ArrayExt.swift")
	assertImports(t, graph, "Sugar.swift")
	if !strings.Contains(swiftTypeReferenceNote, "nested types used without naming their outer type") {
		t.Fatalf("coverage note does not state the nested type limit: %q", swiftTypeReferenceNote)
	}
}

func TestBlankSwiftLiteralsKeepsOnlyCode(t *testing.T) {
	cases := map[string]struct{ keep, drop string }{
		`/* a /* b */ c */ Keep`:             {"Keep", "a b c"},
		`"\(Keep("Gone")) Gone2"`:            {"Keep", "Gone Gone2"},
		`#"\(Gone) \#(Keep) "Gone2" "# Keep`: {"Keep", "Gone Gone2"},
		"\"\"\"\nGone \\(Keep)\n\"\"\" Keep": {"Keep", "Gone"},
		"\"Gone\nKeep":                       {"Keep", "Gone"},
		`#if DEBUG // Gone`:                  {"DEBUG", "Gone"},
	}
	for src, c := range cases {
		out := string(blankSwiftLiterals([]byte(src)))
		if len(out) != len(src) || !strings.Contains(out, c.keep) {
			t.Errorf("blank(%q) = %q, want %q kept and length preserved", src, out, c.keep)
		}
		for _, gone := range strings.Fields(c.drop) {
			if strings.Contains(out, gone) {
				t.Errorf("blank(%q) = %q, still holds %q", src, out, gone)
			}
		}
	}
}
