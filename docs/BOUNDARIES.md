# Boundaries

This doc answers: how do I make "this code must not import that code" or "do not use this function here" a command that fails?

A rule in AGENTS.md is a sentence an agent may or may not have read. A rule in `.codemap/boundaries.json` is checked against the resolved import graph, so tsconfig aliases, re-exports and Go packages count, and the answer names the file and line.

```bash
codemap layers                                  # layers the paths already encode, and the imports between them
mkdir -p .codemap
codemap layers --suggest > .codemap/boundaries.json   # draft rules; delete the ones you would not defend
codemap check                                   # exit 1 names each forbidden import
codemap check --diff                            # exit 1 only for violations this branch added
codemap check --explain src/app.ts              # the rules that cover a file, before you edit it
```

## Rules

```json
{
  "layers": [
    {"name": "main", "paths": ["electron/main/**", "**/*.main.*"]},
    {"name": "renderer", "paths": ["electron/renderer/**", "**/*.client.*"]}
  ],
  "forbid": [
    {"from": "renderer", "to": "main", "transitive": true, "reason": "git blocks the renderer thread",
     "fix": "move the call behind IPC in electron/shared"}
  ],
  "forbid_symbols": [
    {"id": "no-timers", "symbol": ["setTimeout", "requestAnimationFrame"], "in": ["electron/renderer/**"],
     "except": ["electron/renderer/scheduler.ts"], "reason": "timers hide render bugs", "fix": "derive the state during render"}
  ],
  "allow": [
    {"from": "electron/renderer/legacy.ts", "to": "electron/main/**", "reason": "removed with the v2 shell"}
  ],
  "ignore_tests": true
}
```

| Field | Meaning |
|-------|---------|
| `layers[].paths` | Patterns relative to the repository root. `*` and `?` stay in one directory, `**` crosses them, `{a,b}` is either. A pattern with none of these is a file or a whole directory. `[` and `]` are literal. A file may be in several layers |
| `forbid[]` | Files of layer `from` must not import files of layer `to`. A file in both layers is exempt as a target |
| `transitive` | Also forbid reaching `to` through files in neither layer. Off by default |
| `ignore_type_imports` | Skip TypeScript `import type` and `export type ... from`, which are erased. Off by default |
| `id` | The rule's name in output, `--explain` and the baseline. Defaults to `from -> to`. Two rules cannot share one |
| `reason`, `fix` | Printed with the violation. `fix` says what to do instead. `reason` is required on `allow` |
| `forbid_symbols[]` | Files matching `in` and not `except` must not use `symbol`, a name or a list of names. `id` is required |
| `allow[]` | Exempt one import (symbol rules use `except`). `from` and `to` are path patterns, not layer names. An entry that exempts nothing is reported |
| `ignore_tests` | Do not check test files |

codemap checks itself in CI with [its own rules](../.codemap/boundaries.json): engine packages do not import the rendering code or the commands, and packages under the MCP server do not print to stdout.

An unknown field is an error, because a misspelled key would turn a rule off in silence.

**Direct or transitive?** "UI must not import the database" is usually direct: UI reaches the database through a service on purpose. "Main-process code must not end up on the renderer thread" is transitive: any route puts it there.

### What counts as using a symbol

Symbol rules read the syntax tree of TypeScript, JavaScript and Go files. Strings, comments, object keys, type positions, and local variables or parameters that happen to share the name do not count.

| You write | JS and TS | Go |
|-----------|-----------|----|
| `useEffect` | The global, an import of that name from any module (also renamed: `useEffect as fx`), `React.useEffect` on an imported or required module, and members of `window`, `globalThis`, `self` and `global` | A builtin such as `panic`, or a name of the same package |
| `Date.now` | `now` on any expression that ends in `Date` | |
| `time.Sleep` | | The package member, under any import alias. `math/rand.Intn` names the full path; `rand.Intn` is that member of any package named `rand` |

Passing or re-exporting the symbol counts and prints `uses`; calling it prints `calls`. Importing it without using it does not count.

A file codemap cannot read for this is never a pass. The `Not checked:` line counts it (another language, a `.vue`, `.svelte` or `.astro` component, a syntax error, a line over 16 KiB, files past `max_files`, a Go import whose package name its path does not show) and the status is `UNKNOWN`. Narrow `in` to the languages you mean, such as `src/**/*.{ts,tsx}`.

## Output

```
FAIL renderer -> main: electron/renderer/app.ts reaches electron/main/git.ts through 1 other file(s)
  chain: electron/renderer/app.ts:2 -> electron/shared/ipc.ts:1 -> electron/main/git.ts
  rule: renderer -> main, transitive (git blocks the renderer thread)
  fix: move the call behind IPC in electron/shared
FAIL no-timers: electron/renderer/list.tsx:12 calls setTimeout
  rule: no-timers (timers hide render bugs)
  fix: derive the state during render
FAIL: 2 violation(s). Rules: 1 import (1 transitive), 1 symbol. Checked 2 files and 2 imports; no rule covers 4 source files.
Coverage: complete
```

Each line number is where that file imports the next one. A transitive violation is reported at the last `from` file before the chain leaves the layer, with the shortest chain. Text lists the first 20 violations; `--json` lists all (schema `codemap.check/v1`).

## Exit codes

| Code | Status | Meaning |
|------|--------|---------|
| 0 | `pass` | No violation, the graph has every edge the rules needed, and every covered file was read |
| 0, or 2 with `--strict` | `unknown` | No violation found, but an edge is missing or a file was not checked. The last lines name it |
| 1 | `fail` | At least one violation that is not in the baseline |
| 2 | `unknown` | Could not evaluate: no or invalid rules, a layer or symbol rule that matches no file, no graph, or no ast-grep |

Coverage is judged on the files the rules read, not on the whole repository: an unresolved import elsewhere does not make a pass `unknown`. Rust, PHP and Ruby with autoloading, and Go imports of a nested module with an unrelated module path have known gaps, so with `--strict` they exit 2 ([RESOLUTION.md](RESOLUTION.md)).

## `--diff`

`codemap check --diff [--ref main]` compares with the merge base of `HEAD` and the ref, uncommitted changes included. It runs today's rules on both versions, so it catches a violation in a file the diff never touched, and adding a rule does not blame a branch for old violations. A renamed file keeps its history. The second scan only runs when there is a violation to sort.

A symbol use is matched by file, symbol and source line, then by count: editing the line keeps its history, and a second use in the same file is new.

One limit: a transitive violation is identified by the file and the nearest forbidden file it reaches. A file that already broke the rule can gain a longer second route without being reported as new.

## Baseline and debt

A rule added to an old codebase usually finds violations nobody will fix today. Record them, and only later ones fail:

```bash
codemap check --baseline write     # records today's violations in .codemap/boundaries-baseline.json
codemap check                      # NEW violations exit 1; baseline ones are counted
codemap check --debt               # baseline violations by rule, in the most imported files first
codemap check --baseline prune     # drops the ones that were fixed, never adds one
codemap check --strict-baseline    # fails on baseline violations too
```

Commit the baseline. A verdict has to be the same on every machine, and a baseline kept outside the repository would fail in CI or hide violations on one laptop. `--baseline-file <path>` uses another file. Its entries hold no line numbers: moving or editing a line keeps an entry, while a copy, a second use in the same file, or a file moved to a new path is `NEW`. An entry is dropped only when its file was read: with a line over 16 KiB, or past `max_files`, it is kept, and `--baseline` says how many it kept.

`--debt` puts the most imported files first because those are the ones people and agents read and copy. For a Go file the count is of its package's importers.

`--diff` does not read the baseline. Otherwise a branch could pass by recording the violation it adds. Use `--diff` on pull requests and plain `check` on the main branch.

## Comments that excuse a workaround

Agents, and people, often add a banned call together with a comment that defends it. `codemap comments` puts the two side by side:

```
=== Comments added since main (65d0ecd9010e): 3 line(s) in 1 file(s), 3 without a URL ===
Next to a banned symbol (remove the cause, not only the comment):
  src/pane.ts:88 "defer to next frame" next to requestAnimationFrame at line 90 (rule no-timers)
```

A comment pairs with a banned symbol on its own lines, or up to 2 lines below it. Other comments that say TODO, FIXME, HACK, "workaround", "for now" or similar are listed on their own. It reads Go, JS and TS, always exits 0, and never edits a file. `--diff [--ref main]` keeps it to lines the branch added.

## CI and pre-commit

```yaml
- uses: actions/checkout@v4
  with:
    fetch-depth: 0          # --diff needs the merge base
- run: codemap check --diff --ref origin/${{ github.base_ref }} --strict
```

Install codemap first ([INSTALL.md](INSTALL.md)). Commit `.codemap/boundaries.json`. A repository that ignores `.codemap/`, or a `.codemap/.gitignore` written by an older codemap, hides it from git: `check` says so, and `git add -f` fixes it.

`check` ignores the `only` filter, which is a display preference and can differ per machine. A committed `exclude` applies and is named in the output.

## What it does not see

- Imports of external packages, including runtime modules such as `electron` or `fs`.
- Imports whose path is computed at run time, such as `import(name)`.
- Python `if TYPE_CHECKING:` imports count as imports.
- The line of a Rust, Swift, C# or CUE import. The file is named without one.
- Whether an imported function is called. An import rule is about imports.
- A banned symbol behind another object (`ownerWindow.setTimeout`), unless you list it with that owner; a computed member (`React['useEffect']`); a Go method on a value.
- A wrapper: if `except` holds a file that re-exports `useEffect` as `useFx`, calls to `useFx` elsewhere pass.
- For Go, the compiler already rejects import cycles between packages, so a drafted rule that only reverses an existing import adds little until that import is gone.

Next: [every command and flag](COMMANDS.md)
