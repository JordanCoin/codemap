# Bartender → codemap `ask` (experimental)

Status: **working vertical slice**, opt-in only. Default CLI/MCP behavior is unchanged.

Design credit: [bartender](https://github.com/everoo/bartender) by [everoo](https://github.com/everoo) (Jordan's collaborator). Bartender is design docs today; this prototype brings a first retrieval loop into codemap.

## Goal

Agents using codemap (CLI and MCP) can ask a question about a codebase and get the **smallest sufficient context** built from compact, **deduplicated summary cards** of codemap's existing map — or an explicit **`NO_MATCH`** when nothing is reliable enough — instead of large dumps.

## Concept map

| Bartender / Alexandria idea | Implemented in this slice | Left open |
| --- | --- | --- |
| Alexandria: deduplicated, versioned knowledge store | In-memory cards derived from one `ScanForDeps` + `FileGraph`; stable `id` (`file:` / `package:`) and `revision` (hash of all source files, the same on every card of an answer) | Persistent store, hot/warm/cold tiers, append-only provenance, contributor consent |
| Routing card: short label + ~50-token capsule | `Card.Label` (≤15 tokens) + `Card.Capsule` (≤55 tokens) from path, language, ←/→ counts, symbols, match hints | Multi-type graph entries (objective, solution, experience, test), typed edges beyond importer/import basenames |
| Adaptive Fuzzy Retrieval (AFR) | Lexical rank via existing `find.Rank`, stopwords dropped, word forms folded (`parsed`, `parser`), file contents counted toward rank, exact symbol names resolved to their defining file, source above tests, adaptive shortlist (score floor + relative keep), hard byte cap | Embeddings, bandit answer/expand/clarify, multi-hop expansion, historical revision expand |
| Smallest sufficient answer | `MATCH` with 1–N cards that fit `--budget` / `budget` | LLM synthesis of a prose answer from cards; participant expand round-trip |
| Explicit `NO_MATCH` | Terminal status + message when empty query, no hits, weak scores, or nothing fits budget | Distinguishing "not in map" vs "map incomplete" beyond coverage footer |
| Participating-AI tool instruction | MCP `ask` description tells agents to prefer compact cards over dumps | A/B of tool-use / routing prompts; Governor experiments |
| Learning / outcome reports | Not implemented | Minimal success/failure reports, correction loop into Alexandria |

## Surfaces (opt-in)

```bash
codemap ask "how does find rank files"
codemap ask --json --budget 900 "hook session start"
```

MCP tool: `ask` (description prefixed `[EXPERIMENTAL bartender prototype]`).

Schema: `codemap.ask/v1-experimental`.

## What it builds on

- **Scan / graph:** `scanner.ScanForDeps`, `BuildFileGraphFromOutcome`, coverage contract
- **Retrieval vocabulary:** `find.Rank` (same identifier splitting / BM25 style as `codemap find`)
- **CLI / MCP conventions:** subcommand before flags (like `find`), structured MCP output + bounded text, experimental banner on stderr for CLI

- **Exact names:** the symbol index, plus declarations read from the source, because the index holds functions but few types and no constants. Go files go through the standard library's `go/parser`, so every top-level name and method is found, grouped `const (...)`, `var (...)` and `type (...)` blocks included. Other languages use line patterns that skip imports, comments and mentions; Python module constants (`MAX_SIZE = 3`) and C `#define` names are **out of scope** and are not found by name.
- **Names inside a sentence:** a word with an inner capital, digit or underscore can name anything; a merely capitalised word (`where is the Card type`) can name a type only. When it opens the sentence, it counts only next to a word such as `type` or `struct` (`Card struct`), since any first word may be capitalised.

It does **not** invent a parallel indexer or replace `find`, `context`, or `get_structure`.

## Open design questions for everoo

1. Should Alexandria cards in codemap stay **derived ephemeral views** of the map, or become a **persisted** `.codemap/` store that survives sessions and accepts corrections?
2. Is lexical rank + adaptive cut enough for the first falsifiable experiment, or should the slice require an embedding / hybrid path before calling the experiment "AFR"?
3. For `NO_MATCH`, should agents be nudged to fall back to `find` / `get_file_context`, or is silence (solve normally) the intended bartender rule?
4. Do package-level cards (`package:…`) correctly express Go's import granularity, or should hubs always stay file-addressed with package only as a link?
5. What is the preferred expand protocol when a card is "close but incomplete" — deeper capsule, prior revision, or neighboring card IDs?
6. License / credit line: is linking bartender + everoo in README + this note the right attribution for landing in codemap?
7. Lexical reliability currently requires most of a question's non-stopword words on the card, and, when a word is unknown to the project, two of the others inside one symbol or file name (to avoid common verbs like `save` matching unrelated files). An off-topic question whose words happen to form a symbol (`build a tree house` and `buildTreeStructure`) still matches. The rule also makes synonym-only seconds (`theme persistence`) an intentional `NO_MATCH` in this slice — should AFR soften that with embeddings, or an expand step?

## Measured (2027-01-01)

63 questions with known answers, written by hand for 10 repositories: codemap, docmap, Flask, Express, ripgrep, Requests, Gin, Redux, Click and Django. The last five were written after the matching was tuned on the first five. One author, small sample: read the differences, not the decimals. Three expected answers on the first five were corrected after reading the code the tools returned, for every column.

| | `ask` before tuning | `ask` | `codemap find` |
|---|---|---|---|
| first file listed is a right one | 21 of 63 | 39 of 63 | 22 of 63 |
| same, on the five unseen repositories | 10 of 29 | 18 of 29 | 8 of 29 |
| a right file anywhere in the answer (`find --limit 5`) | 22 of 63 | 42 of 63 | 53 of 63 |
| first file listed is a wrong one | 11 of 63 | 13 of 63 | 41 of 63 |
| `NO_MATCH` on a question that has an answer | 31 of 63 | 11 of 63 | does not apply |

On 32 off-topic questions ("how do I train my dog", "where is the graphql schema") `ask` answered `NO_MATCH` every time; `find` listed files for 27 or 28, depending on the repositories. So `ask` is the better first guess and the one that can say no; `find` is the better net. `ask` is not shorter: on 20 of the questions its text averaged 867 bytes, `find --limit 5` 724 and `find` 1,148.

The misses are mostly in Express, where `res.json = function` is not an indexed name, so only the path can match. `NO_MATCH` therefore means "no path or name carries these words", never "the project does not do this".

## Non-goals for this PR

- Changing default hook / session-start payloads
- Training classifiers or calling external LLMs inside codemap
- Public commons contribution / consent flows
- Replacing handoff or context envelopes
