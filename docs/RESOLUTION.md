# Dependency resolution

This doc answers: how does codemap decide what imports what, how much of each answer does it stand behind, and which languages does it cover?

`--deps` and `--importers` resolve imports using each ecosystem's own rules rather than guessing from paths:

| Ecosystem | Resolved via |
|-----------|--------------|
| **Go** | module path from the nearest `go.mod`, wherever it sits; imports between modules of one repository resolve too; stdlib and third-party imports are not fuzzy-matched into local files |
| **Rust** | `Cargo.toml` files, read directly so cargo need not be installed (the source is still called `cargo-metadata`): workspace membership, target kinds (lib/bin/test/bench/example/build), and `dev-dependencies` reachable from `#[cfg(test)]` blocks |
| **JS/TS** | `package.json` `exports`/`imports` maps, npm/pnpm/Bun workspaces, Deno import maps, and `tsconfig` `rootDir`/`outDir` remapping (including `extends`) |
| **Dart/Flutter** | `pubspec.yaml` package names and declared dependencies; `package:` URIs resolve within the owning package's `lib/`, while undeclared or duplicate package names fail closed |
| **C#** | type names matched within visible namespaces, or Roslyn when turned on. See [C#](#c) |
| **Java, Kotlin, Scala, PHP** | classes and top-level functions, by name. See [below](#java-kotlin-scala-and-php) |
| **Everything else** | ast-grep import extraction with suffix and directory matching |

## C#

A `using` names a namespace, not a file, so C# edges come from the names a file uses. Coverage is `partial`, and the C# source is `mixed`, in both modes.

**Name matching (default, no .NET needed).** A file links to every file declaring a type it names in a namespace it can see: its own and enclosing namespaces, `using`, `global using` and MSBuild `<Using>`. Generic arity counts, and extension method calls link to the declaring file, except names .NET already has (`Count`, `ToString`). It gets no edge for a member used without naming its type (`order.Total()` on a `var`) or through `using static`.

**Roslyn (opt-in).** How to use it: [Roslyn mode for C#](COMMANDS.md#roslyn-mode-for-c).

```bash
CODEMAP_TRY_ROSLYN=true codemap --deps .
```

- Uses the Roslyn already installed and downloads nothing. It needs the .NET SDK 2.1 or later, and uses the newest one, including releases that came out after codemap did. With no SDK on Windows, it uses Visual Studio or Build Tools 2015 or later.
- The first run compiles a small helper into the user cache directory against that SDK's Roslyn.
- Later runs keep the links and ask Roslyn only about C# files that changed, unless the change could move the links of other files. See [Later runs](COMMANDS.md#roslyn-mode-for-c).
- With no Roslyn (a .NET runtime alone, or .NET Framework without Visual Studio), codemap says so and uses name matching.
- An older SDK does not read newer C# syntax, so links from such code are missed. When more than a tenth of the files fail to parse, codemap says so and uses name matching.
- CI runs it with SDK 11 on Linux, macOS and Windows, and with Visual Studio 18.13 on Windows. SDK 2.1, 3.1, 8 and 10 were tested on Linux. Visual Studio 2015 to 2022 are untested.
- Reads the `.cs` files only: no restore or build of your repository. A name that needs a NuGet package or generated code to bind is missed.
- `#if` is read for a .NET build with no platform symbols such as `UNIX`.
- An ambiguous name links every candidate.
- It stops after 2 minutes, or when codemap exits.
- If it fails, codemap prints why and uses name matching. The `Coverage:` line says which mode ran.
- Only the value `true` turns it on. Hooks, MCP and `watch` read the same variable; restart a running watcher after setting it.

Measured accuracy and the causes of misses: [name matching](../bench/results/csharp-resolver.md), [Roslyn](../bench/results/csharp-roslyn.md).

## Java, Kotlin, Scala and PHP

An import here names a class, not a file, and a class of the file's own package needs no import. So a file links to the files declaring the classes it names, through its imports, wildcard imports, own package or namespace, and full names. Top-level functions count too. Java, Kotlin and Scala see each other's classes. Coverage is `partial`.

- When several files declare the same full name, the one in the same module wins, then the one sharing the most folders.
- No link: a member used without naming its type (`order.total()`), a Scala implicit, and a class named only in a string, a comment or a config file, such as a Spring or Laravel configuration.

Measured accuracy: [results](../bench/results/names-java-kotlin-scala-php.md).

## The coverage contract

Every dependency answer reports how much of it codemap actually stands behind:

```bash
codemap --json --deps . | jq .coverage
```

```json
{
  "status": "partial",
  "sources": [
    { "name": "ast-grep", "status": "authoritative",
      "languages": ["bash", "c", "cpp", "csharp", "dart", "elixir", "go", "java", "javascript", "kotlin", "lua", "php", "python", "ruby", "rust", "scala", "solidity", "swift", "typescript"] },
    { "name": "cargo-metadata", "status": "mixed",
      "detail": "2 of 5 Cargo manifests used fallback topology",
      "languages": ["rust"] }
  ],
  "issues": [
    { "code": "unresolved-import", "path": "src/app.ts",
      "message": "import ./gone resolved to no file in the project" }
  ]
}
```

`issues` lists each project-relative import that resolved to no file, one entry per reference. The key is omitted when there are none.

- `status` is `complete`, `partial`, or `unavailable`.
- Each source reports `authoritative`, `mixed`, `fallback`, `timeout`, `unavailable`, or `failed`.
- `languages` names the languages a source can affect. Per-file answers (`--importers`, `get_importers`, `get_file_context`, the importer sections of `blast-radius`) keep only the sources tagged with the file's language, plus untagged sources, which apply everywhere. A Go file in a Go+Rust repo reads `complete` with no Rust caveat; `--deps` keeps the scan-level rollup.
- A timed-out or failed scan returns an **empty result with provenance**, not a silent empty graph and not a hard error, so an agent can tell "nothing imports this" apart from "I couldn't tell".

The JSON payload is versioned (`schema_version: codemap.analysis/v1`) so consumers can depend on its shape.

## Supported languages

21 ast-grep language rules for dependency analysis: Go, Python, JavaScript, JSX, TypeScript, TSX, Rust, Ruby, C, C++, Java, Swift, Dart, Kotlin, C#, PHP, Bash, Lua, Scala, Elixir, Solidity. Dart projects, including Flutter apps and packages, also get `pubspec.yaml` dependency discovery. CUE files also contribute module-scoped package edges through lexical import extraction; CUE is not an ast-grep rule.

> Powered by [ast-grep](https://ast-grep.github.io/). Installed automatically with the Homebrew formula.

To add a language, see [CONTRIBUTING.md](../CONTRIBUTING.md#adding-a-new-language).

Next: [every command, flag and mode](COMMANDS.md)
