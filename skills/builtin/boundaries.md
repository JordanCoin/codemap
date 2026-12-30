---
name: boundaries
description: Keep architecture boundaries with codemap check. Use before committing a change that adds or moves imports in a repo with .codemap/boundaries.json, or when asked to stop part of a codebase from importing another or from using a function.
priority: 9
keywords: ["boundary", "boundaries", "layer", "layers", "architecture", "forbidden import", "banned function"]
---

# Architecture Boundaries

`.codemap/boundaries.json` lists which layers must not import which, and which functions are banned where. `codemap check` enforces it.

## When the repo has rules

1. Before you edit a file, run `codemap check --explain <file>` to see the rules that cover it.
2. Before you commit, run `codemap check --diff`. It fails only for violations your change added.
3. Read the exit code:
   - `0`: nothing new. If the status is `UNKNOWN`, read the `Coverage` and `Not checked` lines and check what they name by hand.
   - `1`: a violation. Each number in the chain is the line that imports the next file.
   - `2`: not evaluated. Fix what the message names; this is not a pass.
4. Apply the `fix:` line of the violation. If a rule has none, fix an import at the last hop: move the shared code to a layer both sides may import, or pass the value in from the caller.

Do not get past a failure by adding a comment, wrapping the banned function, widening a pattern, deleting a rule, adding an `allow` or `except` entry, or running `--baseline write`. Those change the architecture, so ask the user first.

`codemap comments --diff` lists comments you added next to a banned symbol. Such a comment is a sign to fix the cause and delete both.

Leave violations marked `BASELINE`, or counted as baseline, alone unless asked. If you fixed one, run `codemap check --baseline prune`. When asked to clean up, start at the top of `codemap check --debt`: those files are imported most, so their patterns get copied most.

## When the repo has none

If the user keeps correcting the same import or function, offer a rule instead of another paragraph in AGENTS.md:

1. `codemap layers` shows the layers the paths encode and the imports between them.
2. `codemap layers --suggest` drafts a config from today's import directions. It is a draft: show it to the user and keep only the rules they choose.
3. Use `"transitive": true` when any route is a bug (server code in a browser bundle). Leave it off when a layer in between is the intended route.
4. For a banned function, add a `forbid_symbols` rule with an `id`, `symbol`, `in`, `reason` and `fix`.
5. Run `codemap check` and report existing violations. Do not fix them unasked. If the user wants the rule but not the cleanup, `codemap check --baseline write` records them so that only new ones fail.

## Parsing it

`codemap check --json` has `status` (`pass`, `fail`, `unknown`), `violations`, `preexisting` (with `--diff`), `baseline`, `coverage`, `not_checked` and `unevaluated`. Each violation has `kind` (`import` or `symbol`), `rule` (with `id` and `fix`), `from_file` and `line`, then `to` and `chain`, or `symbol`.
