# C# truth generator

Repositories, commits, solutions, setup commands and MSBuild properties are in
`../../manifest.json` under `csharp`.

```bash
podman build -t codemap-roslyn -f bench/truth/roslyn/Containerfile bench/truth/roslyn
podman run --rm --security-opt label=disable -v <clone>:/repo -v <outdir>:/out -w /repo codemap-roslyn bash -c \
  '<setup>; dotnet restore <solution> -p:Name=Value; dotnet /truth/roslyn.dll /repo /out/truth.edges <solution> Name=Value'
```

## Problems found on the pinned repositories (2026-12-29)

| Repository | Problem | Fix |
|---|---|---|
| all | no SDK found for the repo's `global.json` | query SDKs from the repo root; roll the program forward to the newest runtime |
| NSwag, DevToys | NuGet audit warnings reported as load failures | `NuGetAudit=false` |
| Polly | CS1705: build-stamped assembly versions are absent when only loading | ignore CS1705 |
| NSwag | `.wixproj` in the solution | skip unrecognized projects |
| NSwag | `build/_build.csproj` not restored with the solution | setup command |
| DevToys | a source generator must be built before loading | setup command |
| DevToys | generator output has no file on disk | only existing files are sources or targets |

Files outside the loaded solution are not in `.files`, so they are not scored.
