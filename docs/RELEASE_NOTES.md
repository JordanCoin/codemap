Agents now get their map when a session starts, instead of nothing when time runs out. `blast-radius` and `--importers` name every affected file, and C# has real file links.

## Start hooks no longer come back empty

The session-start and sub-agent hooks have a time limit. When they ran out of time, they printed nothing. They now build the map once, reuse the graph the watch daemon already has, and print what is ready.

Measured on 44 public repos in 18 languages, up to 128,643 files:

| Hook | Printed nothing, before | Now | Median time, before | Now |
|---|---|---|---|---|
| Session start, first ever | 28 of 44 | 0 | 8.1 s | 3.4 s |
| Session start, after that | 27 of 44 | 0 | 8.0 s | 0.7 s |
| Sub-agent start | 23 of 44 | 0 | 3.0 s | 0.7 s |

Each case ran once per repo, on one 4-core Linux machine. On some very large repos the map is still partial, and it says what is missing. Plain `codemap .` takes about as long as before. (#339, with the first part by @Rfxan in #308)

## New: C# file links

codemap links a C# file to the files that declare the types it names. No .NET is needed. This is the work of @anaruzhnii. (#329, #344)

On six repos that were not used to tune it, it found 88% of the real links, and 97% of the links it reported were real. **Some links are wrong, and it varies by repo:** on Humanizer, 17% were. The coverage line says what can be missed or wrong, so check a surprising link before you rely on it.

## New: a map of the agent's own session (prototype)

- **After a compaction in Claude Code or Codex**, the session-start hook lists the files the session and its sub-agents edited, and the files another agent changed since this one last opened them. (#340)
- **`codemap session`** shows this on demand, and also works for Cursor sessions. It reads transcripts on your machine and sends nothing. (#340, #341)

Expect gaps and changes. It was tested with real transcripts and with real compactions against a stand-in model, not yet with a live model. The transcript formats are not documented as stable, and files written by scripts can be missed.

## Changed

- **`codemap blast-radius` lists every affected file.** It used to stop at 12 entries. `--max-affected N` still limits the list, and now counts files instead of pairs of files. (#334)
- **`--importers` names every dependent**, not only five. Very long lists are cut when the output is captured, with the number left out. (#338)
- **An unknown flag after the path is now an error**, as in `codemap . --nope`. (#338)
- `codemap .` names root files such as `README.md` and `go.mod` that the file filter hides, and counts the other hidden files by type. (#338)

## Fixed

- **Repos that showed 0 files.** A `.gitignore` line such as `*+` or `*$` hid everything, for example in git's own repository and pandas. (#342)
- **Go modules below the repo root.** With `go.mod` in a subdirectory, codemap said "No files import" for files that had importers. (#336)
- **Flags after the path were ignored.** `codemap . --deps` printed the plain tree. (#338)
- **Repos without a `main` branch.** `--diff`, `blast-radius` and `handoff` failed there. They now use the repo's default branch. (#338)

## Upgrade

```bash
brew upgrade codemap
scoop update codemap
```

The first session start after the upgrade is slower, about 5 seconds in our tests, while the old watch daemon is replaced.
