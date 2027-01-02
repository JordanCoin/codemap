# codemap dev import-accuracy benchmark results (csharp only)

Scope: in-repo source file to in-repo source file edges, as defined in bench/README.md. Recall = truth edges codemap found. Precision = codemap edges that are in truth. 95% intervals are Wilson score intervals on the full census (no sampling).

## Held-out (not fully pre-registered; see bench/README.md)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | RicoSuter/NSwag | 9fa77c87ad26 | 399 | 1789 | 1706 | 1703 | 86 | 3 | 0.952 [0.941, 0.961] | 0.998 [0.995, 0.999] | 0 | 0 |
| csharp | testcontainers/testcontainers-dotnet | 13a7827b3d12 | 830 | 3795 | 3751 | 3751 | 44 | 0 | 0.988 [0.984, 0.991] | 1.000 [0.999, 1.000] | 0 | 1 |
| csharp | DevToys-app/DevToys | 2dbbc8aa5949 | 529 | 1522 | 1522 | 1520 | 2 | 2 | 0.999 [0.995, 1.000] | 0.999 [0.995, 1.000] | 0 | 0 |
| csharp | jellyfin/jellyfin | 035e2cdfbd61 | 2318 | 13825 | 13657 | 13648 | 177 | 9 | 0.987 [0.985, 0.989] | 0.999 [0.999, 1.000] | 0 | 0 |
| csharp | PowerShell/PowerShell | c9f042ffde6e | 981 | 11493 | 11203 | 10817 | 676 | 386 | 0.941 [0.937, 0.945] | 0.966 [0.962, 0.969] | 0 | 407 |
| csharp | files-community/Files | 1138a05a1e82 | | | | | | | truth unavailable: Windows only: the build runs cswinrt.exe and the XAML compiler | | | |
| csharp | ShareX/ShareX | f37106affc57 | | | | | | | truth unavailable: needs the 12.2.1-sharex.1 Avalonia packages, which are published on no feed; ShareX builds them from its own fork, and that was not done | | | |
| csharp | KnifeLemon/Filee | 992450ee54d3 | 1768 | 11197 | 11120 | 11120 | 77 | 0 | 0.993 [0.991, 0.994] | 1.000 [1.000, 1.000] | 0 | 0 |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 43621 | 42959 | 42559 | 0.976 [0.974, 0.977] | 0.991 [0.990, 0.992] |

## Tuned (repos earlier fixes were tuned on; reported separately, never in headline numbers)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | App-vNext/Polly | 289f29808f70 | 781 | 8599 | 8657 | 8550 | 49 | 107 | 0.994 [0.992, 0.996] | 0.988 [0.985, 0.990] | 0 | 7 |
| csharp | jbogard/MediatR | 62010baf1285 | 157 | 581 | 657 | 580 | 1 | 77 | 0.998 [0.990, 1.000] | 0.883 [0.856, 0.905] | 0 | 0 |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 9180 | 9314 | 9130 | 0.995 [0.993, 0.996] | 0.980 [0.977, 0.983] |

## Spot-check samples (held-out, seed 20261103)

Five random disagreeing edges per language, drawn from the pooled false negatives and false positives. Classification is filled in by hand in the PR; this table is the sample.

| lang | kind | repo | source | target |
|---|---|---|---|---|
| csharp | FN | jellyfin/jellyfin | `Jellyfin.Server.Implementations/Item/ItemPersistenceService.cs` | `src/Jellyfin.Database/Jellyfin.Database.Implementations/Entities/MediaStreamInfo.cs` |
| csharp | FP | PowerShell/PowerShell | `src/System.Management.Automation/namespaces/RegistryProvider.cs` | `src/System.Management.Automation/namespaces/CoreCommandContext.cs` |
| csharp | FN | jellyfin/jellyfin | `tests/Jellyfin.Server.Implementations.Tests/Library/LibraryManagerConvertImageTests.cs` | `MediaBrowser.Common/Configuration/IApplicationPaths.cs` |
| csharp | FP | PowerShell/PowerShell | `src/System.Management.Automation/namespaces/RegistryProvider.cs` | `src/System.Management.Automation/engine/MshObject.cs` |
| csharp | FN | PowerShell/PowerShell | `src/Microsoft.PowerShell.Commands.Management/commands/management/ComputerUnix.cs` | `src/System.Management.Automation/engine/CommandSearcher.cs` |

## Misses and false links by cause (held-out, 5 repos; Filee not classified)

Classified by a one-off Roslyn script that applies one rule per link; a few samples per large cause were read by hand. The links on these five repositories have not changed since. KnifeLemon/Filee, added to the held-out set by hand on 2026-12-31, has 77 misses and no false links, not classified.

Measured with the helper built against the .NET SDK 11.0.101 Roslyn. The links are the same as with the Microsoft.CodeAnalysis.CSharp 5.13.0 NuGet package used before.

### Missed (985)

| links | cause |
|---:|---|
| 528 | PowerShell: one end is a generated file the repo gitignores (almost all under `gen/`), so codemap does not scan it |
| 295 | a name does not bind without a NuGet package or generated type (jellyfin 171) |
| 66 | the use is inside an `#if` branch the helper does not compile |
| 47 | the file has unresolved types, so overloads or receivers bind differently |
| 41 | the source writes no matching name (`var`, conversions, `foreach`, attributes) |
| 8 | a name binds to a different declaration than in the real build |

### False (400)

| links | cause |
|---:|---|
| 382 | PowerShell: the truth is a Unix build and the helper does not define `UNIX`; defining it removes these |
| 12 | ambiguous name: every candidate is linked |
| 4 | PowerShell: other |
| 2 | NSwag: no project reference, so the real build binds elsewhere |


With `UNIX` and `CORECLR` defined, PowerShell scores recall 0.951 and precision 1.000 (from 0.941 and 0.966). The helper does not define them; the tables above and the scores are without them.

Tuning repo MediatR (precision 0.883) is not classified here.

## Time of later runs

codemap keeps the links between runs and asks Roslyn only for what changed ([how](../../docs/COMMANDS.md#roslyn-mode-for-c)). One whole `codemap --importers README.md .` run, median of three, on Linux (12 threads) with the .NET SDK 11.0.101, the helper already built and the ast-grep results already cached. Measured on 2027-01-02.

| Repository | Name matching | Roslyn, from scratch | Roslyn, one method body edited | Roslyn, nothing changed |
|---|---:|---:|---:|---:|
| Polly | 0.18 s | 3.00 s | 0.84 s | 0.09 s |
| jellyfin | 0.45 s | 4.89 s | 1.22 s | 0.20 s |
| PowerShell | 0.58 s | 5.66 s | 1.45 s | 0.25 s |
| Filee | 0.53 s | 10.17 s | 1.50 s | 0.11 s |

An edit to a declaration costs a run from scratch. Of 86 recent commits that touch C# in six of the scored repositories, replayed one by one, 11 changed only method bodies or comments and kept the other links. At every one of the 86, the links equalled those of a run from scratch.
