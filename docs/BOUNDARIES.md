# Boundaries

This doc answers: how do I make "this code must not import that code" a command that fails?

A rule in AGENTS.md is a sentence an agent may or may not have read. A rule in `.codemap/boundaries.json` is checked against the resolved import graph, so tsconfig aliases, re-exports and Go packages count, and the answer names the file and line.

```bash
codemap layers                                  # layers the paths already encode, and the imports between them
mkdir -p .codemap
codemap layers --suggest > .codemap/boundaries.json   # draft rules; delete the ones you would not defend
codemap check                                   # exit 1 names each forbidden import
codemap check --diff                            # exit 1 only for violations this branch added
```

## Rules

```json
{
  "layers": [
    {"name": "main", "paths": ["electron/main/**", "**/*.main.*"]},
    {"name": "renderer", "paths": ["electron/renderer/**", "**/*.client.*"]}
  ],
  "forbid": [
    {"from": "renderer", "to": "main", "transitive": true, "reason": "git blocks the renderer thread"}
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
| `reason` | Printed with the violation. Required on `allow` |
| `allow[]` | Exempt one import. `from` and `to` are path patterns, not layer names. An entry that exempts nothing is reported |
| `ignore_tests` | Do not check imports written in test files |

An unknown field is an error, because a misspelled key would turn a rule off in silence.

**Direct or transitive?** "UI must not import the database" is usually direct: UI reaches the database through a service on purpose. "Main-process code must not end up on the renderer thread" is transitive: any route puts it there.

## Output

```
FAIL renderer -> main: electron/renderer/app.ts reaches electron/main/git.ts through 1 other file(s)
  chain: electron/renderer/app.ts:2 -> electron/shared/ipc.ts:1 -> electron/main/git.ts
  rule: forbid transitive renderer -> main (git blocks the renderer thread)
FAIL: 1 violation(s). 1 rule(s), 1 of them transitive; 2 files and 2 imports checked, 3 source files in no rule's "from" layer.
Coverage: complete
```

Each line number is where that file imports the next one. A transitive violation is reported at the last `from` file before the chain leaves the layer, with the shortest chain. Text lists the first 20 violations; `--json` lists all (schema `codemap.check/v1`).

## Exit codes

| Code | Status | Meaning |
|------|--------|---------|
| 0 | `pass` | No violation, and the graph has every edge the rules needed |
| 0, or 2 with `--strict` | `unknown` | No violation found, but an edge is missing. The coverage line names it |
| 1 | `fail` | At least one violation |
| 2 | `unknown` | Could not evaluate: no or invalid rules, a layer that matches no file, or no graph |

Coverage is judged on the files the rules read, not on the whole repository: an unresolved import elsewhere does not make a pass `unknown`. Rust, PHP and Ruby with autoloading, and Go imports of a nested module with an unrelated module path have known gaps, so with `--strict` they exit 2 ([RESOLUTION.md](RESOLUTION.md)).

## `--diff`

`codemap check --diff [--ref main]` compares with the merge base of `HEAD` and the ref, uncommitted changes included. It runs today's rules on both versions, so it catches a violation in a file the diff never touched, and adding a rule does not blame a branch for old violations. A renamed file keeps its history. The second scan only runs when there is a violation to sort.

One limit: a transitive violation is identified by the file and the nearest forbidden file it reaches. A file that already broke the rule can gain a longer second route without being reported as new.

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
- The line of a Rust, Swift or CUE import. The file is named without one.
- Whether an imported function is called. A rule is about imports.
- For Go, the compiler already rejects import cycles between packages, so a drafted rule that only reverses an existing import adds little until that import is gone.

Next: [every command and flag](COMMANDS.md)
