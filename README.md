# codemap 🗺️

> **codemap — structural ground truth for coding agents.**
> Resolves what your code actually imports, tells you what breaks if you change it, and is explicit about what it couldn't figure out.

![License](https://img.shields.io/badge/license-MIT-blue.svg)
![Go](https://img.shields.io/badge/go-1.24+-00ADD8.svg)
![Coverage](https://img.shields.io/endpoint?url=https://gist.githubusercontent.com/JordanCoin/6ffe3276ddb8a7a7f08d50d649e567bd/raw/codemap-coverage.json)
[![Run in Smithery](https://smithery.ai/badge/skills/jordancoin)](https://smithery.ai/skills?ns=jordancoin&utm_source=github&utm_medium=badge)

![codemap . typed in a terminal, scrolling through the tree to the hub list](assets/codemap.gif)

## Your agent's first minute

```bash
brew tap JordanCoin/tap && brew install codemap   # one static binary
cd your-repo && codemap setup                      # hooks, MCP, and skills for the agents it finds
codemap doctor                                     # verify the wiring
```

Other MCP clients can launch `codemap mcp` (stdio) directly.

After `codemap setup`, the agent gets three answers it cannot get from the source text, at session start, before an edit, and on request.

**Where things are.** `codemap .`

```
╭─────────────────────────────── codemap ────────────────────────────────╮
│ Files: 372 (all types, after ignore rules and filters) | Size: 2.9MB   │
│ Top Extensions: .go (293), .md (45), .yml (29), .sh (3), .ps1 (1)      │
╰────────────────────────────────────────────────────────────────────────╯
codemap
├──   analysis/ (2 files, 4.1KB, all .go)
│   └── ⭐️ contracts.go ←45 (+1 test)
├──   ⭐️ cmd/ ←6 (59 files, 533.1KB, all .go)
│   ...
├──   config/ (2 files, 25.1KB, all .go)
│   └── ⭐️ config.go 328L ←42 (+1 test)
...
⭐️ ←N = imported by N files, 3+ of them non-test (Go: package count, on its dir); NL = lines, shown at 100+ (text files up to 2MB)
Hubs (top 10 of 15, by importers):
  ←79  scanner/
  ←48  internal/projectpath/
  ←45  analysis/contracts.go
  ...
Next: codemap --deps · codemap --importers scanner/astgrep.go
```

**Who depends on this.** `codemap --importers config/config.go`

```
⚠️  HUB FILE: config/config.go
   Imported by 42 files (package codemap/config: Go imports name packages, not files) - changes have wide impact!

   Dependents:
   • blast_radius.go
   • blast_radius_fixes_test.go
   • cmd/config.go
   • cmd/config_more_test.go
   • cmd/config_test.go
   … 37 more lines, one per dependent
   Imports 2 hub(s): internal/projectpath/ (2 files), limits/ (2 files)
Coverage: complete
```

**Where is X defined.** `codemap find "hub importers"` ranks files by path and function/type names, then by body text; hits that matched only in a body are tagged `(body)`. For an exact bug symptom, grep too.

```
importers_go_package_test.go
  matched: importers_go_package_test.go, TestImportersCLIReportsGoPackageGranularity, TestImportersCLIGoPackageHubIsNotAFileHub, TestImportersCommandListsMultiFilePackageImporter
  importers: 0 (of package codemap)
cmd/hooks_test.go
  matched: TestHubInfoIsHub, TestCheckFileImportersOutput, formatFileImportersOutput, TestHubInfoWithMultipleHubs, TestGetHubInfoNoDeps
  importers: 0 (of package codemap/cmd)
main.go
  matched: resolveImportersInvocation, buildImportersReport, runImportersMode, isGitHubURL
  importers: 0 (of package codemap)
...
Coverage: complete
```

Ranked by path and symbol match, each hit tagged with its importer count. Lexical only, and it says so.

**And the one line every answer carries.** Every dependency answer reports a coverage status: `complete`, `partial`, or `unavailable`, with the source that could not be trusted. A partial graph never reads as a complete one, so "nothing imports this" and "I couldn't tell" are different answers. The full contract is in [docs/RESOLUTION.md](docs/RESOLUTION.md#the-coverage-contract).

## Rules a check enforces

An agent can skip a sentence in AGENTS.md. A rule in `.codemap/boundaries.json` is checked against the resolved imports and the syntax tree, and the failure says what to do instead. `codemap check`:

```
FAIL ui -> db: src/ui/pane.ts:2 imports src/db/client.ts
  rule: ui-no-db
  fix: read through src/data
FAIL no-timers: src/ui/pane.ts:6 calls setTimeout
  rule: no-timers
  fix: derive the state during render
FAIL: 2 violation(s). Rules: 1 import (0 transitive), 1 symbol. Checked 1 files and 2 imports; no rule covers 2 source files.
Coverage: complete
```

- `codemap check --diff` fails only for violations the branch added, so you can run it in CI on a codebase that already has some.
- `codemap check --baseline write` records today's violations, and `--debt` lists them most imported file first, because those are the ones that get copied.
- `codemap comments --diff` shows new comments that sit next to a banned function, usually to excuse it.
- `codemap layers --suggest` drafts the first rules from the imports you already have.

Import rules cover every language codemap resolves. Function rules cover TypeScript, JavaScript and Go, and the output names files it could not check. [docs/BOUNDARIES.md](docs/BOUNDARIES.md)

## What it's for

An agent reading your repo can see what a file *says*. It can't cheaply see what depends on that file. That answer lives in `go.mod`, Cargo workspace membership, `package.json` `exports` maps, and `tsconfig` path aliases, not in the source text.

codemap computes four things:

| | |
|---|---|
| **Orientation** | A structure map with the most-imported files called out. Cheap cold start, useful when an agent has no memory of the last hour. |
| **Dependency graph** | Imports resolved through each ecosystem's real rules, not string matching. |
| **Blast radius** | Who breaks if you change this file. |
| **Boundaries** | Which imports and functions break the rules you wrote, with file and line. |

## Install

```bash
# macOS/Linux
brew tap JordanCoin/tap && brew install codemap

# Windows
scoop bucket add codemap https://github.com/JordanCoin/scoop-codemap
scoop install codemap
```

Tarballs, CI, and what `codemap setup` writes: [docs/INSTALL.md](docs/INSTALL.md).

## Commands

```bash
codemap .                   # structure view
codemap --diff              # what changed vs main
codemap --deps .            # dependency flow
codemap --importers <file>  # who imports a file
codemap blast-radius        # review bundle: diff + deps + importers
codemap check               # fail on forbidden imports and functions, with file and line
codemap layers              # layers the paths encode, and the imports between them
codemap comments --diff     # comments this branch added, and which excuse a banned function
codemap find "<query>"      # where is X defined
codemap ask "<question>"    # EXPERIMENTAL: smallest-sufficient cards or NO_MATCH
codemap handoff .           # save a handoff for the next agent
codemap doctor              # validate agent integrations
```

### Experimental: `codemap ask` (bartender)

Opt-in prototype of [bartender](https://github.com/everoo/bartender) ideas from [everoo](https://github.com/everoo): compact, deduplicated summary cards from codemap's map, Adaptive Fuzzy Retrieval-style shortlisting, and an explicit `NO_MATCH` when nothing is reliable enough. Default commands are unchanged. Design map and open questions: [docs/design/BARTENDER-ASK.md](docs/design/BARTENDER-ASK.md).

## Agent integration

- **Hooks**: automatic context at session start, before and after edits, and at compaction. [docs/HOOKS.md](docs/HOOKS.md)
- **MCP**: `codemap mcp` serves 20 tools over stdio (including experimental `ask`). [docs/MCP.md](docs/MCP.md)
- **Codex**: `codemap setup` configures it; trust the hooks once from `/hooks`. [docs/MCP.md](docs/MCP.md#codex)

## Go deeper

| I want to | Read |
|-----------|------|
| install in CI or from a tarball | [docs/INSTALL.md](docs/INSTALL.md) |
| wire up my agent | [docs/HOOKS.md](docs/HOOKS.md) |
| trust the dependency numbers | [docs/RESOLUTION.md](docs/RESOLUTION.md) |
| forbid imports or functions | [docs/BOUNDARIES.md](docs/BOUNDARIES.md) |
| see every flag and mode | [docs/COMMANDS.md](docs/COMMANDS.md) |
| tune what the agent sees | [docs/CONFIG.md](docs/CONFIG.md) |
| use the MCP tools or Codex | [docs/MCP.md](docs/MCP.md) |
| try experimental ask / bartender cards | [docs/design/BARTENDER-ASK.md](docs/design/BARTENDER-ASK.md) |
| add a language | [CONTRIBUTING.md](CONTRIBUTING.md#adding-a-new-language) |

## Roadmap

Shipped: diff/skyline/deps modes, project config, Claude + Codex hooks and MCP, cross-agent handoff, remote repos, intent routing, skills framework, context protocol, HTTP API, build-system-aware resolution for Go/Rust/JS/TS, the versioned coverage contract, and import and function boundaries.

Next:

- [ ] Per-query coverage — report only the gaps that affect *this* answer, not the whole scan ([#111](https://github.com/JordanCoin/codemap/issues/111))
- [ ] Per-edge provenance — which resolver produced each edge, so "why does codemap think A imports B?" is answerable
- [ ] Community skill registry (`codemap skill add <name>`)
- [ ] Enhanced analysis (entry points, key types)

## Peers

[sem](https://github.com/Ataraxy-Labs/sem) does symbol-level impact analysis. [serena](https://github.com/oraios/serena) and [codebase-memory-mcp](https://github.com/DeusData/codebase-memory-mcp) are broader MCP servers with semantic retrieval, and [zvec-grep](https://github.com/zvec-ai/zvec-grep) is hybrid search. codemap's difference: imports resolved through each ecosystem's real rules, a coverage status on every answer, and hub warnings before an edit.

## Contributing

Fork → branch → commit → PR. See [CONTRIBUTING.md](CONTRIBUTING.md) before adding a new language. Coding agents read [AGENTS.md](AGENTS.md).

## License

MIT
