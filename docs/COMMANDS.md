# Commands

This doc answers: what does every codemap command, flag and mode do?

```bash
codemap .              # structure view (respects .codemap/config.json)
codemap --diff         # what changed vs main
codemap --deps .       # dependency flow
codemap --importers f  # who imports a file
codemap blast-radius   # review bundle: diff + deps + importers
codemap collide        # rank open PRs by shared-file merge-order hazard
codemap find "<query>" # where is X handled: files ranked by path, names and text, with the best line and importer counts
codemap layers         # layers the paths encode, and the imports between them (docs/BOUNDARIES.md)
codemap session        # prototype: map one agent session onto the repository
codemap check          # enforce .codemap/boundaries.json; exit 1 names each forbidden import or symbol
codemap comments       # comments that name a workaround or sit next to a banned symbol; --diff for added ones
codemap handoff .      # save layered handoff for cross-agent continuation
codemap context        # machine-readable project context JSON
codemap doctor         # validate agent integrations
codemap skill list     # available agent skills
codemap watch start    # background daemon for live graph state
codemap serve          # HTTP API for non-MCP integrations
codemap mcp            # MCP server on stdio
codemap --version
```

## Options

Standard linked Git worktrees automatically reuse the primary worktree's
`.codemap/config.json` and project skills. Create the worktree with Git, an IDE,
or any manager that uses standard linked-worktree metadata, then give the agent
its absolute path:

```bash
git worktree add <path> -b <branch> <base>
codemap -C /tmp/feature-worktree context
```

Normal CLI and plugin MCP calls need no `--setup-root`: central config and skills
come from the primary worktree, while handoffs, watcher files, and hook/session
state remain in the linked worktree. Independent clones have no trusted Git
metadata linking them, so sharing setup between them still requires an explicit
override:

```bash
codemap -C /tmp/independent-clone --setup-root /path/to/original context
```

`-C`/`--project-root` operates on exactly the named directory, like `git -C`;
it may be a subdirectory of a repository, and storage and config discovery still
walk up to the git root. `--setup-root` explicitly reuses `<repository>/.codemap`
policy and runtime state from another checkout. Both accept a repository or
subdirectory; relative setup paths resolve from the project root.

| Flag | Description |
|------|-------------|
| `-C, --project-root <dir>` | Operate on exactly `<dir>` (may be a subdirectory of a repository; storage and config discovery still walk up to the git root) |
| `--setup-root <repo>` | Explicitly reuse policy and runtime state from `<repo>/.codemap` |
| `--depth, -d <n>` | Tree depth, `0` = everything, any size. Without it the config `depth` applies, and piped or captured output is [cut to 28,000 bytes](#large-repos) |
| `--only <exts>` | Only include files with these extensions |
| `--exclude <patterns>` | Exclude files matching patterns |
| `--max-files <n>` | Scan bound: files kept by the tree, and the largest repo a dependency scan runs on (default 100000, or config `max_files`; `-1` = unbounded). Above it the output says `bounded: scanned N of M files` instead of presenting a prefix as the repo |
| `--diff` | Show files changed vs main, or vs the repository's default branch when there is no `main` |
| `--ref <branch>` | Branch to compare against (with `--diff`) |
| `--include-untracked` | With `--diff --ref`: also list untracked files |
| `--deps` | Dependency flow mode |
| `--stdin` | Read JSON file manifest from stdin (use with `--deps`) |
| `--importers <file>` | Check who imports a file |
| `--hubs` | List hub files (3+ importers) |
| `--hotspots` | Rank files by lines x fan-out, top 10 (see [Hotspots](#hotspots)) |
| `--file <file>` | Imports, importers, and hub status for one file |
| `--topology` | Project/module dependency topology |
| `--module <id\|name>` | Context for one module ID or unique name |
| `--module-file <file>` | Context for the module owning a file |
| `--ecosystem <provider>` | Filter topology by provider |
| `--skyline` | City skyline visualization |
| `--animate` | Animate the skyline (with `--skyline`) |
| `--json` | Output JSON (with the tree, `--diff`, `--deps`, `--importers`, `--file`, `--hubs`, `--hotspots` and topology modes) |
| `--debug` | Show scanner and path diagnostics |
| `--color <mode>` | `auto` (default): ANSI colour only when stdout is a terminal and `NO_COLOR` is unset; `always` keeps colour when piping into `less -R`; `never` turns it off |

> Flags can come before or after the path/URL: `codemap . --deps` and `codemap --deps .` are the same

**Pattern matching** needs no quotes: `.png` matches any `.png` file, `Fonts` matches any `/Fonts/` directory, `*Test*` is a glob.

## Large repos

Four or more sibling directories holding the same file names print once, with
every directory named (up to 600 bytes of names, then a count):

```
├── locale/ (270 files, 3.0MB)
│   ├── 8 directories, same file names in each: de_CH, en_CA, en_IE, es_NI, es_PR, fr_BE, fr_CA, fr_CH (16 files, 8.7KB)
│   │   └── __init__.py  formats.py
```

A directory that holds a hub or is untracked always keeps its own line. Sizes and
line counts inside a folded entry are left out because they differ per directory.

When output is piped or captured, as it is for an agent, and no `--depth` is
given, `codemap .` also stays under 28,000 bytes. It gives up the insides of tests
directories first, then depth, and uses the space left to open the smallest closed
directories. The hub list stays whole and the last line says what was cut. A
terminal gets the uncut tree; `--depth 0` lifts the limit anywhere, for example in
`codemap --depth 0 . > tree.txt`.

Folding and the limit only shape the printed tree. `only` and `exclude` in
[the config](CONFIG.md) are different: they remove files from every command.

## Modes

### Diff

```bash
codemap --diff
codemap --diff --ref develop
```

```
╭─────────────────────────── myproject ──────────────────────────╮
│ Changed: 4 files | +156 -23 lines vs main                      │
╰────────────────────────────────────────────────────────────────╯
├── api/
│   └── (new) auth.go         ✎ handlers.go (+45 -12)
└── ✎ main.go (+29 -3)

⚠ api/handlers.go is used by 3 other files
Renamed (1): api/util.go -> api/helpers.go
Deleted (1): api/legacy.go
Not shown: 1 changed, ignored or left out by only/exclude (git diff --stat main)
Impact coverage: complete
```

The importer counts come from the same graph as `--importers`; a multi-file Go
package gets one row (`api/`). `--json` carries the same facts as `renamed_from`
(per file), `deleted`, `changed_not_scanned`, `impact`, `coverage_status` and
`coverage_notes`, and prints an object with an empty `files` when nothing changed.
A `--ref` that starts with `-` is rejected.

### Dependency flow

```bash
codemap --deps .
```

```
╭──────────────────────────────────────────────────────────────╮
│                    MyApp - Dependency Flow                   │
├──────────────────────────────────────────────────────────────┤
│ Go: chi, zap, testify                                        │
╰──────────────────────────────────────────────────────────────╯

Backend ════════════════════════════════════════════════════
  server ───▶ validate ───▶ rules, config
  api ───▶ handlers, middleware

HUBS: config (12←), api (8←), utils (5←)
```

### Blast radius

Who breaks if you change a file:

```bash
codemap --importers config/config.go
```

```
⚠️  HUB FILE: config/config.go
   Imported by 42 files (package codemap/config: Go imports name packages, not files) - changes have wide impact!

   Dependents:
   • blast_radius.go
   • blast_radius_fixes_test.go
   ...
```

For a review bundle in one command, as Markdown, text, or a single JSON object:

```bash
codemap blast-radius --ref main .
codemap blast-radius --json --ref main .
codemap blast-radius --text --ref main .
```

It lists every file outside the diff that imports a changed file, one path each:

```
- 2 files depend on changed file `pkg/math/math.go`:
  - `internal/service/service.go`
  - `internal/worker/worker.go`
```

The list does not count toward `--max-total-chars` unless you set that flag, or
`CODEMAP_BLAST_MAX_TOTAL_CHARS`, yourself. `--max-affected N` caps the list at N
files. Either cut states how many affected files it left out.
In `--json`, `impacted_outside_diff` holds one entry per affected and changed
file pair.

### Roslyn mode for C#

By default codemap links C# files by matching type names. With Roslyn, the C#
compiler, it finds more of the real links and reports fewer false ones, but takes
longer and uses more memory: see the [measurements](../bench/results/csharp-roslyn.md).
It is off unless `CODEMAP_TRY_ROSLYN` is exactly `true`:

```bash
CODEMAP_TRY_ROSLYN=true codemap --deps .        # one command
export CODEMAP_TRY_ROSLYN=true                  # this shell
```

```powershell
$env:CODEMAP_TRY_ROSLYN = "true"                # PowerShell
```

It works with every command that uses C# links, such as `--deps`, `--importers`,
`--hubs` and `blast-radius`. Other languages are not affected. Hooks, the MCP server
and `codemap watch` read the variable from the environment they start in, so restart
them after changing it.

**What you need.** The .NET SDK 2.1 or later or, on Windows, Visual Studio or Build
Tools 2015 or later. `dotnet --list-sdks` shows your SDKs; codemap uses the newest.
It downloads nothing, and does not restore or build your repository.

**First run.** codemap compiles a small helper and keeps it in your cache directory,
in a `csharp-roslyn-*` folder under `~/.cache/codemap` (Linux),
`~/Library/Caches/codemap` (macOS) or `%LocalAppData%\codemap` (Windows). You can
delete these folders; the next run builds the helper again.

**Later runs.** codemap keeps the links in its state directory (`state dir:` in
`codemap doctor`) and asks Roslyn only for what changed:

| Since the last run | What Roslyn does |
|---|---|
| No C# file changed | It is not started |
| Only code inside methods, constructors, properties or comments changed | It links those files again and keeps the other links |
| Anything else: a declaration, a `using`, a field, a top-level statement, a directive such as `#if` in a method, a syntax error, or a file added or deleted | It analyzes the whole repository again |

A change to `<Using>` in a project file, another .NET SDK or another codemap also
starts from scratch. A project that has no state directory yet, such as a small one
codemap has not mapped before, is analyzed in full each time; `codemap .` in a git
repository creates the directory.

**Check which mode ran.** The `Coverage:` line says `resolved by Roslyn from .NET SDK
11.0.101` in Roslyn mode, and `matched by type name` otherwise.

If Roslyn cannot be used, codemap prints one of these lines to stderr and uses name
matching instead:

| Message | What to do |
|---|---|
| `no Roslyn found` | Install the .NET SDK. A .NET runtime alone is not enough |
| `N of M C# files use syntax this Roslyn cannot read` | Install a newer .NET SDK |
| `Roslyn failed (context deadline exceeded)` | It took over 2 minutes. Exclude folders you do not need in [the config](CONFIG.md), or unset the variable |
| `Roslyn failed (building the helper: ...)` | The rest of the line is the compiler's error |

A hook has its own, shorter time limit, which a large repository can exceed in this
mode. What Roslyn mode cannot see is listed in [RESOLUTION.md](RESOLUTION.md#c).

### Session map (prototype)

What one agent session did to this repository, for an agent that lost the thread or a person checking on several:

```bash
codemap session                 # this session inside Claude Code or Codex, else the newest that touched the repo (Cursor too)
codemap session --list          # the sessions to choose from
codemap session --id 1382adcc   # one of them
codemap session --ref main      # no transcript: map the git changes instead, for any other agent
```

It reads the transcripts Claude Code, Codex and Cursor keep on this machine, sub-agents included, and sends nothing. It prints:

- the files each agent edited, when, and in which worktree
- edits that were undone since, and edits that failed with no edit of the file after them (failures: Claude Code only)
- files one agent looked at and another changed while the first was still working
- files edited in more than one worktree whose copies differ now
- files changed on disk that no recorded edit explains
- files nobody edited that use a name the edits touched, and whether anyone opened them; a session with more than 20 edited files is judged by the 20 edited last

A transcript records tool calls, not attention. "No record of anyone opening it" means no read tool call and no `cat`, `sed`, `head` or similar command named the file; a script could still have read it. Tool calls codemap cannot interpret are counted on a `Not seen` line. A shared name is a place to look, not a proven break. The transcript formats are not documented as stable, and the output will change.

Cursor records less than the others: not whether an edit succeeded, and a time only on the user's messages. An edit in its map is one the agent asked for, a time marked `~` is that of the message it was working on, and a file is listed as out of date only when the order is certain. Compactions are not recorded.

### Hotspots

Which files carry the most size and the most connections, top 10:

```bash
codemap --hotspots
codemap --hotspots --json
```

```
=== Hotspots (top 2 of 2 non-test source files) ===
  1. Views/Home.swift  2310 lines · fan-out 41 · fan-in 3 · types 6 · state 22
  2. Model/Store.swift  640 lines · fan-out 12 · fan-in 38 · types 2 · state 0
```

Files are ranked by lines x max(fan-out, 1). A count codemap does not have is left out, in the text and in the JSON; it is not 0.

| Field | JSON key | Meaning |
|-------|----------|---------|
| lines | `lines` | Physical lines |
| fan-out | `fan_out` | Distinct files it references. A Go import counts every non-test file of the package |
| fan-in | `fan_in` | Files that import it. For Go, files that import its package |
| types | `types` | Distinct type names declared (Swift only) |
| state | `state` | Lines declaring SwiftUI `@State`/`@StateObject` (`.swift`) or calling React `useState` (`.tsx`, `.jsx`), matched by pattern |
| | `score` | The rank value |

Test files, ignored directories and gitignored files are skipped. The JSON also has `total_files`, `uncounted_files` (binary, unreadable or over 2MB), `coverage_status` and `coverage_notes`.

### Layers, check and comments

```bash
codemap layers             # directories and filename roles (.client, .server), with imports between them
codemap layers --suggest   # draft .codemap/boundaries.json on stdout
codemap check              # enforce it: exit 0 no violation, 1 violation, 2 could not evaluate
codemap check --diff       # only violations this branch added (merge base with main, or --ref)
codemap check --strict     # also exit 2 when an import edge is missing or a file was not checked
codemap check --baseline write   # record old violations so only NEW ones fail; prune drops fixed ones
codemap check --debt       # the recorded ones, most imported file first
codemap check --explain X  # a rule by id, or the rules that cover file X; checks nothing
```

```bash
codemap comments           # comment counts, workaround markers, comments next to a symbol check bans
codemap comments --diff    # only lines this branch added
```

All three take `--json`. Rules, exit codes, CI and limits: [BOUNDARIES.md](BOUNDARIES.md).

### Skyline

```bash
codemap --skyline --animate
```

![codemap skyline](../assets/skyline-animated.gif)

### Remote repos

Analyze any public GitHub or GitLab repo without cloning it yourself:

```bash
codemap github.com/anthropics/anthropic-cookbook
codemap gitlab.com/user/repo
```

Shallow-clones to a temp directory and cleans up. If you already have the repo locally, codemap uses your copy.

Next: [tune what the agent sees](CONFIG.md)
