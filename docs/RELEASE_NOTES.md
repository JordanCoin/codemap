## Fixed

- **`codemap setup` could make private agent settings readable by other accounts on the computer.** It gave `~/.claude.json`, `~/.codex/config.toml` and the hook files it edits standard permissions (644), even when they were private (600). It now keeps the permissions a file has, and a symlink to a dotfiles folder stays a symlink. If an earlier version edited your files, run `chmod 600 ~/.claude.json ~/.codex/config.toml`.
- **`codemap doctor` and the upgrade message named a repair command that left the outdated entry as it was** when it was a Claude entry in your user settings or a Codex entry in a project. They now add `--global` or `--project`.

## Upgrade

```bash
brew upgrade codemap
scoop update codemap
```
