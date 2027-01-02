# Codemap Hooks

This doc answers: what does codemap show my agent automatically, when, and how do I configure it?

Hooks give Claude Code and Codex automatic codebase context throughout a session or task.

## The Full Experience

| When | What Happens |
|------|--------------|
| **Session starts** | Claude sees full project tree, hubs, branch diff, and last session context |
| **After compact** | The agent sees what this session edited, by whom and in which worktree, which files changed after another agent last opened them, and the tree again |
| **A subagent starts** | The subagent sees the top-level directories and the hub list |
| **You mention a file** | Claude gets intent analysis, hub context, risk level, working set, and suggestions |
| **Before editing** | Claude sees who imports the file AND what hubs it imports |
| **After editing** | Claude sees the impact of what was just changed |
| **Before memory clears** | Hub state is saved so Claude remembers what's important |
| **Session ends** | Timeline of all edits + saves layered handoff artifacts for next agent/session |

---

## Quick Setup

Recommended (project-local hooks + config):

```bash
# install codemap (no repo clone needed)
brew tap JordanCoin/tap && brew install codemap

cd /path/to/your/project
codemap setup
```

Global settings instead of project-local:

```bash
codemap setup --global
```

After an upgrade there is no need to run setup again: when a settings file already has codemap's session-start hook but lacks a newer one (`SubagentStart`), the session-start hook adds it and says so. It takes effect in the next session; Codex also asks you to trust the new hook from `/hooks` first, and only the global Codex hook file is repaired; for a project-local `.codex/hooks.json`, run `codemap setup` again. Hook files without codemap hooks are never touched.

This command:
- creates `.codemap/config.json` and `.codemap/.gitignore` when missing; machine state always lives in the per-user state dir, never in the repo (see [INSTALL.md](INSTALL.md#setup))
- merges codemap hooks into Claude and Codex settings without removing existing hooks
- keeps hook setup idempotent (safe to run more than once)

Use `--agent claude` or `--agent codex` to configure only one integration.
Managed commands use the verified absolute path of the running `codemap`; rerun
setup if that path changes. `codemap doctor` validates without rewriting; it checks project scope and falls back to user scope, reporting which one satisfied each check (`codemap doctor --global` checks user scope only).

Important: repo-scoped commands and managed hooks resolve the nearest git root
automatically, so starting Claude or Codex from a nested folder still finds
root-level setup and hook state.

Standard linked Git worktrees automatically inherit central config and project
skills from their primary worktree. Create one with Git, an IDE, or any manager
that writes standard linked-worktree metadata, then give the agent its absolute
path:

```bash
git worktree add <path> -b <branch> <base>
codemap -C /tmp/feature-worktree context
```

Normal CLI, hook, and plugin MCP calls need no `--setup-root`. Config and skills
come from the primary worktree, while daemon state, events, handoffs, and
session files stay per worktree, in the per-user state dir (never inside the
worktree, which gets no `.codemap/`). Tools built on standard
linked worktrees require no special Codemap integration.

Independent clones remain unrelated. Use `--setup-root /path/to/original`
explicitly when they must share both policy and runtime state. `-C` and
`--setup-root` may name repository roots or subdirectories; managed hook, MCP,
and daemon commands preserve an explicit setup override.

### Manual Hook JSON (advanced)

If you want to manage Claude settings manually, add this `hooks` object to `.claude/settings.local.json` (or `~/.claude/settings.json`):

```json
{
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook session-start"
          }
        ]
      }
    ],
    "PreToolUse": [
      {
        "matcher": "Edit|Write",
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook pre-edit"
          }
        ]
      }
    ],
    "PostToolUse": [
      {
        "matcher": "Edit|Write",
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook post-edit"
          }
        ]
      }
    ],
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook prompt-submit"
          }
        ]
      }
    ],
    "PreCompact": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook pre-compact"
          }
        ]
      }
    ],
    "SessionEnd": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook session-stop"
          }
        ]
      }
    ],
    "SubagentStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "codemap hook subagent-start"
          }
        ]
      }
    ]
  }
}
```

Restart Claude Code. You should immediately see project context at session start.

To preserve setup explicitly in a manually managed hook command:

```bash
codemap --setup-root /path/to/original hook session-start
```

If you intentionally want a hook to target a different repository than the
current nearest git root, pass that root explicitly:

```bash
codemap hook session-start "$(git rev-parse --show-toplevel)"
```

---

## Project Config

Hooks automatically respect `.codemap/config.json` when present. This lets you filter what Claude sees at session start without replacing the hook command.

```bash
codemap config init    # Auto-detect top extensions and create config
codemap config show    # View current config
```

Example `.codemap/config.json`:
```json
{
  "only": ["rs", "sh", "sql", "toml", "yml"],
  "exclude": ["docs/reference", "docs/research"],
  "depth": 4,
  "mode": "auto",
  "budgets": {
    "session_start_bytes": 30000,
    "diff_bytes": 15000,
    "max_hubs": 8
  },
  "routing": {
    "retrieval": { "strategy": "keyword", "top_k": 3 },
    "subsystems": [
      {
        "id": "watching",
        "paths": ["watch/**"],
        "keywords": ["hook", "daemon", "events"],
        "docs": ["docs/HOOKS.md"],
        "agents": ["codemap-hook-triage"],
        "instructions": "This subsystem manages file watching. Check daemon state before modifying events."
      }
    ]
  },
  "drift": {
    "enabled": true,
    "recent_commits": 10,
    "require_docs_for": ["watching"]
  }
}
```

All fields are optional. When set:
- `only` — session-start tree shows only files with these extensions
- `exclude` — hides matching paths from the tree
- `depth` — overrides the adaptive depth calculation
- `mode` — optional hook orchestration hint (`auto`, `structured`, `ad-hoc`)
- `hooks.off` — names of hooks to switch off in this repo, such as `["subagent-start"]`
- `budgets` — optional hook budgets (`session_start_bytes`, `diff_bytes`, `max_hubs`). Whatever these say, the whole session-start output is held to 10,000 bytes, Claude Code's hook output cap: the tree drops depth until it fits and says so. Set `CODEMAP_HOOK_OUTPUT_CAP` to change the cap for another host.
- `routing` — prompt-submit routing hints (keyword `strategy`, `top_k`, subsystem definitions)
  - `subsystems[].instructions` — markdown instructions injected when this subsystem matches (e.g., domain-specific guidance for Claude)
- `drift` — documentation drift detection
  - `enabled` — when true, prompt-submit checks if docs are stale relative to code changes
  - `recent_commits` — how far back to look in git history (default: 10)
  - `require_docs_for` — subsystem IDs whose documentation freshness should be checked

CLI flags (`--only`, `--exclude`, `--depth`) always override config values. The bare `codemap` command also respects this config.

---

## What Claude Sees

### After compact

Before the tree, the agent sees what the transcript records about its own session in this repository:

```
🧭 This conversation was just compacted. What its transcript records (main is this conversation, other names are its sub-agents):
Edited: 3 files
  cmd/hooks.go  port the hooks x2 14:10
  scanner/types.go  main x3 14:02
  scanner/types.go [worktree agent-x1]  port the hooks x1 13:58
Out of date: changed by another agent after this one last opened it, while it was still working
  cmd/hooks.go  main saw it 13:40, port the hooks changed it 14:10
Next: open a file again before relying on it; `codemap session` also lists unedited files that use a changed name
```

A session with no edit here gets no such block. A session too long to read within 4 seconds, or half the hook's remaining time, gets the main agent and its newest sub-agents, with a count of the ones left out.

When it is a sub-agent whose context was compacted, the block names that sub-agent and lists only the files it edited and the ones that changed under it. After a compaction, codemap does not ask the agent to finish its setup.

### At Session Start (and after compact)
```
📍 Project Context:

╭────────────────────────────── myproject ──────────────────────────────╮
│ Files: 85 | Size: 1.2MB                                               │
│ Top Extensions: .go (25), .yml (22), .md (10), .sh (8)                │
╰───────────────────────────────────────────────────────────────────────╯
myproject
├── cmd/
│   └── hooks      hooks_test
├── render/
│   └── colors     depgraph   skyline    tree
├── scanner/
│   └── astgrep    deps       filegraph  types      walker
└── main.go        go.mod     README.md

⚠️  High-impact files (hubs):
   ⚠️  HUB FILE: scanner/types.go (imported by 10 files)
   ⚠️  HUB FILE: scanner/walker.go (imported by 8 files)

📝 Changes on branch 'feature-x' vs main:
   M scanner/types.go (+15, -3)
   A cmd/new_feature.go

🕐 Last session worked on:
   • scanner/types.go (write)
   • main.go (write)
   • cmd/hooks.go (create)
```

### Before/After Editing a File

Claude Code passes tool-hook stdout to the model only as JSON, so `pre-edit` and `post-edit` print this text inside a `{"hookSpecificOutput":{"hookEventName":"PreToolUse"|"PostToolUse","additionalContext":"..."}}` envelope, and print nothing when there is nothing to say. Run by hand at a terminal, they print the plain text. A file that resolves outside the project root (symlinks resolved) gets no output, and `post-edit` does not record it as an agent edit.

```
📍 Before editing: cmd/hooks.go
   Imported by 1 file(s): main.go
   Imports 16 hub(s): scanner/types.go, scanner/walker.go, watch/daemon.go...
```

Or if it's a hub:
```
🛑 Before editing: scanner/types.go is a hub with 10 importers.
   Changes here have wide impact.

   Dependents:
   • main.go
   • mcp/main.go
   • watch/watch.go
   ... and 7 more
```

### When You Mention a File (Prompt Submit)

The prompt-submit hook performs **intent classification** and surfaces relevant code intelligence. Cached hub context may still be displayed, but hook risk is `unknown` unless a request has fresh dependency evidence.

```
<!-- codemap:intent {"category":"refactor","confidence":1,"risk":"high",...} -->

📍 Context for mentioned files:
   ⚠️  scanner/types.go is a HUB (imported by 10 files)

💡 Suggestions (risk: high):
   • [review-hub] scanner/types.go — hub file imported by 10 files — changes have wide impact
   • [check-deps] scanner/types.go — verify dependents still compile after changes
   • [run-tests] . — run full test suite after refactoring

<!-- codemap:routes [{"id":"scanning","score":3,"docs":["docs/MCP.md"]}] -->

📚 Suggested context routes:
   • scanning (score=3) docs=docs/MCP.md

🔧 Working set: 3 files (1 hubs)
   • scanner/types.go (5 edits, +15 lines ⚠️HUB)
   • cmd/hooks.go (3 edits, +42 lines)

📊 Session so far: 5 files edited, 2 hub edits
```

**Structured markers** (`<!-- codemap:intent -->`, `<!-- codemap:routes -->`) are machine-readable JSON that tools can parse. The human-readable output is always shown alongside them.

The `💡 Suggestions` block prints only for file-specific suggestions from dependency evidence. A prompt with no file or no graph gets none, and the intent marker carries `"suggestions":[]`.

#### Intent Categories

| Category | Triggered By | Extra Context |
|----------|-------------|---------------|
| `refactor` | refactor, rename, move, extract, split | Dependency checks, full test suite |
| `bugfix` | fix, bug, broken, error, crash | Test suggestions for affected package |
| `feature` | add, implement, create, new, build | Hub impact if touching hub files |
| `explore` | how does, where is, what uses | Subsystem routing suggestions |
| `test` | test, coverage, spec, benchmark | - |
| `docs` | document, readme, changelog | Drift warnings if enabled |

#### Risk Levels

| Level | Meaning |
|-------|---------|
| `unknown` | Fresh dependency evidence is unavailable |
| `low` | No hub files involved |
| `medium` | 1 hub file in scope |
| `high` | 2+ hub files, or a hub with 8+ importers |

#### Working Set

The **working set** tracks files you've edited during the current session. It shows edit count, net line delta, and hub status — giving Claude awareness of your active work context.

Edits are attributed by *provenance*, not by disk churn. The `PostToolUse` hook records the paths an agent wrote through its own tool calls into `agent_edits.jsonl` in the per-user state dir (`codemap doctor` prints it), so a branch switch, a build, or a `git` command that touches hundreds of files does not masquerade as work the agent did. When no agent edits have been recorded, the summary says so and falls back to reporting disk activity rather than conflating the two.

Provenance depends on the hook receiving a payload it understands: `tool_input.file_path` (Edit/Write), `tool_input.notebook_path` (NotebookEdit), or `tool_input.command` (Codex `apply_patch`).

### When a Subagent Starts

Claude Code does not fire `SessionStart` for subagents, so `codemap hook subagent-start` runs on `SubagentStart` (every agent type, no matcher). It reads the payload's `cwd`, so a subagent in its own worktree is oriented on that worktree, and answers with one `{"hookSpecificOutput":{"hookEventName":"SubagentStart","additionalContext":"..."}}` envelope capped at 2,500 characters:

```
📍 codemap orientation: top-level directories (⭐️ marks hubs), then the hub list. Run `codemap .` for the full tree.
codemap
├──   cmd/ (59 files, 535.1KB, all .go)
├──   ⭐️ scanner/ ←79 (95 files, 790.4KB, all .go)
└──   ⭐️ watch/ ←25 (33 files, 255.0KB, all .go)
⭐️ ←N = imported by N files, 3+ of them non-test (Go: package count, on its dir)
Hubs (top 10 of 15, by importers):
  ←79  scanner/
  ←25  watch/
Next: codemap find "<what it does>" · codemap --importers scanner/astgrep.go
```

Above the large-repo file limit the hub list is replaced by the tree's `No ⭐️ hub marks:` note, and so it is when the dependency graph takes longer than 3 seconds. Outside a git repository, or on any error, it prints nothing and exits 0 so a subagent never fails on it. `codemap setup` wires it for Claude Code and for Codex (which needs a Codex version with the `SubagentStart` hook event; 0.163.0 has it).

### At Session End
```
📊 Session Summary
==================

Edit Timeline:
  14:23:15 WRITE  scanner/types.go +15 ⚠️HUB
  14:25:42 WRITE  main.go +3
  14:30:11 CREATE cmd/new_feature.go +45

Stats: 8 events, 3 files touched, +63 lines, 1 hub edits
🤝 Saved handoff to <state dir>/handoff.latest.json
```

### Next Session Start (Handoff Resume)
If a recent handoff exists **for the current branch**, session start includes a compact resume block:
```
🤝 Recent handoff:
   Branch: feature-x
   Base ref: main
   Changed files: 6
   Top changes:
   • cmd/hooks.go
   • mcp/main.go
   Risk files:
   ⚠️  scanner/types.go (10 importers)
```

---

## Available Hooks

| Command | Claude Event | What It Shows |
|---------|--------------|---------------|
| `codemap hook session-start` | `SessionStart` | Full tree, hubs, branch diff, last session context |
| `codemap hook pre-edit` | `PreToolUse` (Edit\|Write) | Who imports file + what hubs it imports |
| `codemap hook post-edit` | `PostToolUse` (Edit\|Write) | Impact of changes (same as pre-edit), and records the edit's provenance |
| `codemap hook prompt-submit` | `UserPromptSubmit` | Intent classification, hub context, risk analysis, working set, route suggestions, drift warnings |
| `codemap hook pre-compact` | `PreCompact` | Saves hub state to `hubs.txt` in the state dir |
| `codemap hook session-stop` | `SessionEnd` | Edit timeline + writes `handoff.latest.json`, `handoff.prefix.json`, `handoff.delta.json` in the state dir |
| `codemap hook subagent-start` | `SubagentStart` | Top-level directories with hub marks, then the hub list |

---

## Handoff Command

Use handoff directly when switching between agents:

```bash
codemap handoff .             # build + save handoff
codemap handoff --latest .    # read latest saved handoff
codemap handoff --json .      # JSON payload for tooling
codemap handoff --prefix .    # stable prefix layer only
codemap handoff --delta .     # dynamic delta layer only
codemap handoff --detail a.go . # lazy-load full detail for one changed file
```

---

## Why This Matters

**Hub files** are imported by 3+ other files. When Claude edits them:
- More code paths are affected
- Bugs ripple further
- Tests may break in unexpected places

With these hooks, Claude:
1. **Knows** which files are hubs before touching them
2. **Sees** the blast radius after making changes
3. **Orients subagents** that never see the session-start tree
4. **Remembers** important files even after context compaction

---

## Prerequisites

```bash
# macOS/Linux
brew tap JordanCoin/tap && brew install codemap

# Windows
scoop bucket add codemap https://github.com/JordanCoin/scoop-codemap
scoop install codemap

# From source
git clone https://github.com/JordanCoin/codemap && cd codemap && go build .
```

---

## Performance

### Startup Latency

Session-start hook performance depends on whether the daemon is running:

| State | Latency | What Happens |
|-------|---------|--------------|
| Daemon running, state fresh | <100ms | Reads `state.json` from the state dir |
| Daemon running, state stale (>30s) | <100ms | Still reads state (daemon is alive) |
| No daemon, small repo (<2000 files) | 200-500ms | Starts daemon + initial scan + dep graph |
| No daemon, medium repo (2000-5000) | 500ms-2s | Starts daemon + scan (deps computed) |
| No daemon, large repo (>5000 files) | 500ms-1s | Starts daemon + scan (deps skipped) |

The daemon is started automatically on session-start and persists across prompts. Subsequent hooks read from the cached state file, so only the first hook invocation pays the startup cost.

### Context Budget

Hooks are budgeted to avoid context blowup:

| Hook | Typical Size | Cap |
|------|-------------|-----|
| session-start | 4-8KB | 60KB hard cap |
| prompt-submit | 180-350 bytes | Skill bodies not injected (pull-based) |
| pre/post-edit | 0-500 bytes | Only for files with importers |
| session-stop | 500-2KB | Last 10 events |
| subagent-start | 1-2KB | 2,500 characters |
| multi-repo | Varies | 60KB total across all repos |

### Time Budget

The 8-second hook timeout (`CODEMAP_HOOK_TIMEOUT`, `0` for none) keeps a hook from blocking the agent. For the two start hooks, running out of time never means no output:

- `session-start` stops itself up to a second before the limit and prints what is ready. The tree comes first, from git's file list when scanning takes more than half the time; hub marks and the branch's impact analysis are left out if they are not ready, and a line says which is missing and which command shows it. When an earlier session left a graph, its hub counts are shown with their date instead. If even the scan is too slow, it lists the top-level entries. The dependency graph gets the most time, up to about 6 of the 8 seconds; that wait happens only until the watch daemon has built it once.
- `subagent-start` waits up to 3 seconds for the full block, then prints the directories without hub marks. The full block is still built in the background for the next subagent.

---

## Verify It Works

1. Run `codemap setup` in your project
2. For Codex, trust project hooks from `/hooks` in CLI or Settings > Hooks in Desktop
3. Start a new Claude Code or Codex session/task
4. You should see project structure at the top
5. Ask the agent to edit a core file - watch for hub warnings
6. End your session and see the summary

Next: [how codemap resolves dependencies](RESOLUTION.md)
