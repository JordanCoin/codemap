---
name: boundaries
description: Keep architecture boundaries with codemap check. Use before committing a change that adds or moves imports in a repo with .codemap/boundaries.json, or when asked to stop one part of a codebase from importing another.
priority: 9
keywords: ["boundary", "boundaries", "layer", "layers", "architecture", "forbidden import"]
---

# Architecture Boundaries

`.codemap/boundaries.json` lists which layers must not import which. `codemap check` enforces it over the resolved import graph.

## When the repo has rules

1. Before you commit, run `codemap check --diff`. It fails only for violations your change added.
2. Read the exit code:
   - `0`: nothing new. If the status is `UNKNOWN`, read the coverage line and check the named imports by hand.
   - `1`: a violation. Each number in the chain is the line that imports the next file.
   - `2`: not evaluated. Fix what the message names; this is not a pass.
3. Fix the import, usually at the last hop: move the shared code to a layer both sides may import, or pass the value in from the caller.

Do not get past a failure by adding a comment, widening a pattern, deleting a rule, or adding an `allow` entry. Those change the architecture, so ask the user first.

## When the repo has none

If the user keeps correcting the same import mistake, offer a rule instead of another paragraph in AGENTS.md:

1. `codemap layers` shows the layers the paths encode and the imports between them.
2. `codemap layers --suggest` drafts a config from today's import directions. It is a draft: show it to the user and keep only the rules they choose.
3. Use `"transitive": true` when any route is a bug (server code in a browser bundle). Leave it off when a layer in between is the intended route.
4. Run `codemap check` and report existing violations. Do not fix them unasked.

## Parsing it

`codemap check --json` has `status` (`pass`, `fail`, `unknown`), `violations`, `preexisting` (with `--diff`), `coverage` and `unevaluated`. Each violation has `from_file`, `line`, `to`, `chain` and `rule`.
