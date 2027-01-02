## Fixed

- **`codemap setup` could make private agent settings readable by other accounts on the computer.** It gave `~/.claude.json`, `~/.codex/config.toml` and the hook files it edits standard permissions (644), even when they were private (600). It now keeps the permissions a file has, and a symlink to a dotfiles folder stays a symlink. If an earlier version edited your files, run `chmod 600 ~/.claude.json ~/.codex/config.toml`.
- **`codemap doctor` and the upgrade message named a repair command that left the outdated entry as it was** when it was a Claude entry in your user settings or a Codex entry in a project. They now add `--global` or `--project`.
- **A failed stop of the watch daemon no longer costs you the session summary.** The session-stop hook used to print only `exit status 1` and skip the summary and the handoff. It now writes both and says why the stop failed. By @ruixingshi. (#350)
- **`codemap doctor` gives up after 5 seconds on a Codex CLI that does not answer**, reports it as a failed check and goes on with the others. By @ruixingshi. (#349)

## New, off by default: C# links from the compiler

With `CODEMAP_TRY_ROSLYN=true`, codemap finds C# file links with Roslyn, the C# compiler in the .NET SDK or Visual Studio you already have. It downloads nothing, and it does not build your project. Without .NET it says so and matches by name, as before. This is the work of @anaruzhnii. (#343, #354)

On six repositories that were not used to tune it:

| | By name (default) | With Roslyn |
|---|---|---|
| Real links found | 88.4% | 97.6% |
| Reported links that are real | 97.3% | 99.1% |

**It is slower.** On jellyfin, with 2,318 C# files, commands took 6 to 8 seconds instead of 1.3 to 1.5. How to use it: [COMMANDS.md](https://github.com/JordanCoin/codemap/blob/main/docs/COMMANDS.md).

## Upgrade

```bash
brew upgrade codemap
scoop update codemap
```
