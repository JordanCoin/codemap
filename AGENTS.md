# codemap

Instructions for any coding agent working in this repository. Setup, style and how to add a language are in [CONTRIBUTING.md](CONTRIBUTING.md).

## Use codemap on codemap

Run it from the repository root. Hooks and context resolve from the current directory, so a subdirectory can break them.

| When | Run |
|---|---|
| Before you explore or change code | `codemap .` |
| To find where something is defined | `codemap find "<words from its name>"` |
| Before you edit a file | `codemap --importers <file>`; if it is a hub, read its dependents first |
| Before a refactor, a move, or explaining how code connects | `codemap --deps` |
| Before you commit a change to an import, or a new `fmt.Print` or `os.Exit` | `codemap check` ([rules](.codemap/boundaries.json); CI fails on a violation) |
| Before you review, summarize or commit | `codemap --diff` (`--ref <branch>` when the base is not main) |

Use `rg` for exact strings once codemap has shown you where to look.

## Build and test

```bash
go build -o codemap .
go test ./...          # needs ast-grep on PATH
gofmt -l .             # must print nothing
go vet ./...
staticcheck ./...
```

- Three tests check file permissions and fail when run as root. Run the suite as another user; do not skip them.
- CI runs on Linux, macOS and Windows, and fails under 78% total coverage.

## Rules

- **Printed lines.** A pull request that adds or changes a line codemap prints quotes it and says how it passes [docs/OUTPUT-STANDARD.md](docs/OUTPUT-STANDARD.md): sourced, precise, bounded, useful.
- **Unknown is not a pass.** When codemap cannot read or resolve something, it says so in the coverage status. Never turn a gap into "none".
- **Skills.** Edit `skills/builtin/*.md` only, then run `go generate ./skills` and commit the result. `.claude/skills/` and `plugins/codemap/skills/` are generated.
- **Docs.** A new command or flag goes in `codemap --help`, [docs/COMMANDS.md](docs/COMMANDS.md) and, when agents should use it, `skills/builtin/codemap.md`.
- **State.** Runtime state goes in the per-user state directory, not in the repository. Only files a team shares, such as `.codemap/config.json` and `.codemap/boundaries.json`, belong in `.codemap/`.
- **Release notes.** Before a release, write `docs/RELEASE_NOTES.md` as [CONTRIBUTING.md](CONTRIBUTING.md#releasing) says. Claim only what has been measured.
