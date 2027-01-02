codemap is several times faster on large repos, and `codemap find` ranks far better. Agents now get their map when a session starts, instead of nothing when time runs out. `blast-radius` and `--importers` name every affected file, and C# has real file links.

## Faster on large repos

Seconds per command, before and now:

| Repo | Files | `codemap .` | `--deps`, first time | `--deps`, after that | `find` |
|---|---|---|---|---|---|
| mattermost | 16,685 | 14.7 → 4.1 | 61 → 21 | 62 → 6.7 | 50 → 3.8 |
| keycloak | 13,683 | 8.5 → 2.9 | 43 → 17 | 45 → 9.9 | 31 → 5.8 |
| forem | 8,275 | 2.9 → 1.0 | 9.1 → 5.9 | 8.9 → 1.2 | 7.2 → 0.6 |
| bitwarden server | 8,167 | 12.2 → 1.7 | 65 → 16 | 62 → 4.7 | 39 → 2.5 |

One run each, on a 4-core Linux machine. `find` ran after `--deps`, so it used what `--deps` had saved.

codemap now keeps what each file declares and imports in its state directory, outside your repo, and parses only the files that changed. It also matches `.gitignore` rules faster and lists the files once per command.

## `codemap find` ranks better

It compares forms of a word (`parse` finds `parser`), weighs rare words more, puts source before its tests and generated code, and shows the line that matches best.

| | First file is right | A right file in the top 10 |
|---|---|---|
| 63 written questions, also used for tuning | 35% → 75% | 89% → 97% |
| 217 commit titles from 9 repos kept aside and scored once | 25% → 35% | 58% → 74% |

Chance can explain part of a gain on so few repos: with 95% confidence the gain on the second row is between 3 and 16 points for the first file, and between 6 and 26 for the top 10. In Svelte and the Nextcloud Android app fewer questions had a right file in the top 10 than before.

It still matches words, not meaning. When you know the exact name, grep does as well. The questions and the scorer are in `bench/find`.

## Same question, same answer

The same command on the same files could answer differently from run to run:

- **Rust:** codemap asked `cargo` about the workspace and gave up after 3 seconds, without saying so. On uv one file had 22 importers in one run and 38 in the next. It now reads `Cargo.toml` itself, so cargo need not be installed.
- **Several commands at once** each parsed the whole repo, and some ran out of time. Now one parses and the others wait for it. Eight at once on zellij took 38 seconds and now take 16.
- Examples and lists could come in a different order.

Checked on 25 public repos: other order, no language tools installed, eight at once, a copy elsewhere. The answers were the same each time.

## Start hooks no longer come back empty

The session-start and sub-agent hooks have a time limit. When they ran out of time, they printed nothing. They now build the map once, reuse the graph the watch daemon already has, and print what is ready.

Measured on 44 public repos in 18 languages, up to 128,643 files:

| Hook | Printed nothing, before | Now | Median time, before | Now |
|---|---|---|---|---|
| Session start, first ever | 28 of 44 | 0 | 8.1 s | 3.4 s |
| Session start, after that | 27 of 44 | 0 | 8.0 s | 0.7 s |
| Sub-agent start | 23 of 44 | 0 | 3.0 s | 0.7 s |

Each case ran once per repo, on one 4-core Linux machine. On some very large repos the map is still partial, and it says what is missing. (#339, with the first part by @Rfxan in #308)

## New: C# file links

codemap links a C# file to the files that declare the types it names. No .NET is needed. This is the work of @anaruzhnii. (#329, #344)

On six repos that were not used to tune it, it found 88% of the real links, and 97% of the links it reported were real. **Some links are wrong, and it varies by repo:** on Humanizer, 17% were. The coverage line says what can be missed or wrong, so check a surprising link before you rely on it.

## New: a map of the agent's own session (prototype)

- **After a compaction in Claude Code or Codex**, the session-start hook lists the files the session and its sub-agents edited, and the files another agent changed since this one last opened them. (#340)
- **`codemap session`** shows this on demand, and also works for Cursor sessions. It reads transcripts on your machine and sends nothing. (#340, #341)

It also says when an edit was undone since, and when an edit failed and no edit of the file came after it. It follows shell loops, moved and deleted folders, `git checkout -- FILE` and `git restore`.

Expect gaps and changes. It was tested with real transcripts and with real compactions against a stand-in model, not yet with a live model. The transcript formats are not documented as stable, and files written by scripts can be missed.

## Changed

- **New settings in `.codemap/config.json`:** `hooks.off` switches single hooks off, and `find.weights` changes the numbers behind `find`. See [CONFIG.md](https://github.com/JordanCoin/codemap/blob/main/docs/CONFIG.md).
- **The start hook no longer tells an agent to set up a config before your task.** It says once that the config is missing or untuned, and that this does not block the task.
- In a folder that holds more repos than fit, the start hook names them all instead of mapping the first few.
- The hub list says when it leaves out the repo's main language because codemap cannot follow its imports.
- `codemap session` no longer lists files that only share a common word such as `Create`.
- **`codemap blast-radius` lists every affected file.** It used to stop at 12 entries. `--max-affected N` still limits the list, and now counts files instead of pairs of files. (#334)
- **`--importers` names every dependent**, not only five. Very long lists are cut when the output is captured, with the number left out. (#338)
- **An unknown flag after the path is now an error**, as in `codemap . --nope`. (#338)
- `codemap .` names root files such as `README.md` and `go.mod` that the file filter hides, and counts the other hidden files by type. (#338)

## Fixed

- **`codemap doctor` and `setup` could hang** on a Codex CLI that never answers. They now give up after 20 seconds and say so.
- **The suggested `Next:` command broke on paths with spaces.** It is quoted now.
- **Wrong function names** in Ruby, Kotlin, Python and JavaScript, such as a call inside a Ruby method shown as the method.
- Qt translation files ending in `.ts` are no longer read as TypeScript.
- The install docs listed `go install`, which never worked. They now say how to build from source.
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
