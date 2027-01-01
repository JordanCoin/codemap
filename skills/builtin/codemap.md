---
name: codemap
description: Analyze codebase structure, dependencies, changes, cross-agent handoffs, and get code-aware intelligence. Use when user asks about project structure, where code is located, how files connect, what changed, how to resume work, or what a change may break.
priority: 1
# No keywords or languages on purpose: hosts surface this skill themselves; the hook matcher must not.
---

# Codemap

Codemap gives you instant architectural context about any codebase. It classifies your intent, detects risk, matches relevant skills, and tracks your working set, all automatically via hooks.

Start with the question you have:

- **Which files handle this?** `codemap find "<what it does>"`
- **What breaks if I change this file?** `codemap --importers <file>`, or `codemap blast-radius` for a whole change
- **What is this repo?** `codemap .`

## Commands

```bash
codemap find "<what it does>"   # Files that handle it, best first, with the line that matches
codemap .                       # Project structure and top files
codemap --deps                  # Dependency flow (imports/functions/hubs)
codemap --diff                  # Changes vs main branch
codemap --diff --ref <branch>   # Changes vs specific branch
codemap --importers <file>      # Who imports this file? Is it a hub?
codemap blast-radius            # Every file a change can affect
codemap layers                  # Layers the paths encode and the imports between them
codemap check --diff            # Did this change add a forbidden import or function? (.codemap/boundaries.json)
codemap check --explain <file>  # Rules that cover a file, before you edit it
codemap check --debt            # Recorded old violations, most imported file first
codemap comments --diff         # Comments this change added, and which excuse a banned function
codemap handoff .               # Build + save handoff artifact
codemap handoff --latest .      # Read latest saved handoff
codemap handoff --json .        # Machine-readable handoff payload
codemap skill list              # Show available skills with descriptions
codemap skill show <name>       # Get full skill instructions
codemap skill init              # Create custom skill template
codemap skill export <dir>      # Write every builtin as <dir>/<name>/SKILL.md for a host
codemap config show             # Show current project config
codemap context                 # Universal JSON context envelope
codemap context --for "prompt"  # With pre-classified intent + matched skills
codemap context --compact       # Minimal for token-constrained agents
codemap serve --port 9471       # HTTP API for non-MCP integrations
```

## Config

Codemap works without a config, so do the user's task first. Offer to tune `.codemap/config.json` (`codemap skill show config-setup`) only when noise hides the source: screenshots, PDFs, fixtures, generated files, models or vendor directories filling the tree. A repo with no `.codemap/` folder was never set up: leave it that way unless the user asks.

## When to Use

### Run `codemap find "<what it does>"` when:
- The task describes behavior and you don't know the files: give it the words of the task
- User asks "where is X?" or "what files handle Y?"
- It ranks words, not meaning. The right file is often not the first, so check the ones below it. If you know the exact name or message, grep does as well

### Run `codemap .` when:
- User asks about project structure or organization
- The repo is new to you and the session-start hook did not already print the tree

### Run `codemap --deps` when:
- You need the whole import graph, or the most-imported files. It is long on a large repo; for one file, `--importers` is shorter

### Run `codemap --diff` when:
- User asks "what changed?" or "what did I modify?"
- Reviewing changes before commit
- Summarizing work done on a branch

### Run `codemap --importers <file>` when:
- About to change what a file exports or how it behaves
- Need to know the blast radius of a change
- Deciding whether to refactor or leave alone

### Run `codemap check --diff` when:
- The repo has `.codemap/boundaries.json` and you are about to commit
- It exits 1 for a violation this change added, and 2 when it could not evaluate the rules. Only 0 is a pass, and `UNKNOWN` names what to check by hand

### Run `codemap skill show <name>` when:
- The prompt-submit hook shows matched skills in `<!-- codemap:skills [...] -->`
- You need guidance for a specific task (hub editing, refactoring, testing)
- Risk level is medium or high

### Run `codemap skill show config-setup` when:
- The user asks for it, or agreed to it after you said codemap's output is cluttered by non-code directories

### Run `codemap context` when:
- Piping codemap intelligence to another tool
- Need a structured JSON summary of the project state
- Building automation that consumes code-aware context

### Run `codemap handoff` when:
- Switching between agents (Claude, Codex, Cursor)
- Resuming work after a break
- User asks "what should the next agent know?"

## Hook Output

The prompt-submit hook fires on every message and provides:

```
<!-- codemap:intent {"category":"refactor","risk":"high",...} -->
<!-- codemap:skills [{"name":"hub-safety","score":5},...] -->
Skills matched: hub-safety, refactor - run `codemap skill show <name>` for guidance
```

- **Intent categories**: refactor, bugfix, feature, explore, test, docs
- **Risk levels**: low (no hubs), medium (1 hub), high (2+ hubs or 8+ importers)
- **Skills are pull-based**: only names are shown, run `codemap skill show` for full body
- **Suggestions** print only for a named file with dependency evidence; otherwise the marker has `"suggestions":[]`

The edit hooks print hub facts only (hub warning, dependents, `Imported by N`, `Imports N hub(s)`) and stay silent for files outside the project. A subagent gets the top-level directories and the hub list at start, since it never sees the session-start tree.

## Builtin Skills

| Skill | When to Pull |
|-------|-------------|
| `config-setup` | The user wants codemap's output tuned to the repo |
| `boundaries` | Changing code in a repo with `.codemap/boundaries.json`, or banning an import or function |
| `hub-safety` | Editing files imported by 3+ others |
| `refactor` | Restructuring, renaming, moving code |
| `test-first` | Writing tests, TDD workflows |
| `explore` | Understanding how code works |
| `handoff` | Switching between AI agents |

## Output Interpretation

### Tree View (`codemap .`)
- `⭐️ name ←N` marks a hub: N files import it (a Go package is marked on its directory); the legend under the tree says so
- `hooks.go 2535L` is the file's line count, shown at 100+ lines; read a range instead of the whole file
- `x.go (+3 tests)` folds same-directory tests into their source; `+N other tests` counts tests with no source beside them (a `tests/` dir lists its files)
- `page-*.yml ×9` collapses 4+ siblings that differ only in numbers or hashes; `dir/ (untracked, N files, SIZE)` is a wholly untracked directory
- Directories flattened when containing single subdirectory; a directory holding one file prints as `dir/FILE`
- After the tree: the legend, then `Hubs (top 10 of N, by importers):` with one hub per line (`←73  scanner/`, full path, line count when 100+), then the next commands

### Dependency Flow (`codemap --deps`)
- External dependencies grouped by language
- Internal import chains showing how files connect
- HUBS section shows most-imported files (3+ importers)

### Find (`codemap find`)
- `path ←N · names` then `:line  text`: N files import it, the names that match, and the best matching line
- `←N (its package)` counts importers of the whole Go package
- Tests, examples and generated files come after source that matches as well

### Diff Mode (`codemap --diff`)
- `(new)` = untracked, `✎` = modified, `(+N -M)` = lines changed
- Warning icons show hub files (high impact)

### Importers (`codemap --importers <file>`)
- Shows all files that import this file
- Flags hub status (3+ importers = high impact)

### Context Envelope (`codemap context`)
- JSON with project metadata, intent, working set, matched skills, handoff ref
- `--compact` strips skills and limits working set for token savings

## MCP Tools

If codemap MCP server is configured, these tools are available:

| Tool | Use For |
|------|---------|
| `get_structure` | Project tree |
| `get_dependencies` | Dependency flow + hubs |
| `get_diff` | Changed files with impact |
| `find` | Files that handle something, by path, names and text |
| `find_file` | Search by filename |
| `get_importers` | Who imports a file |
| `get_hubs` | List all hub files |
| `get_topology` | Projects and modules, and the dependencies between them |
| `get_module_context` | One module: files, dependencies, dependents |
| `get_file_context` | Full context for one file |
| `get_handoff` | Build/read handoff artifact |
| `get_working_set` | Files edited this session |
| `list_skills` | Available skills (metadata) |
| `get_skill` | Full skill instructions |
| `get_activity` | Recent coding activity |
| `start_watch` / `stop_watch` | Control daemon |
| `status` | Verify MCP connection |
| `list_projects` | Discover projects |

## HTTP API

When `codemap serve` is running:

| Endpoint | Returns |
|----------|---------|
| `GET /api/context?intent=...` | Context envelope |
| `GET /api/skills` | All skills metadata |
| `GET /api/skills/<name>` | Full skill body |
| `GET /api/working-set` | Current working set |
| `GET /api/health` | Server health |
