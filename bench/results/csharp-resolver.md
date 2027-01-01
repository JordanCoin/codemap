# codemap dev import-accuracy benchmark results (csharp only)

Scope: in-repo source file to in-repo source file edges, as defined in bench/README.md. Recall = truth edges codemap found. Precision = codemap edges that are in truth. 95% intervals are Wilson score intervals on the full census (no sampling).

## Held-out (not fully pre-registered; see bench/README.md)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | RicoSuter/NSwag | 9fa77c87ad26 | 399 | 1789 | 1335 | 1320 | 469 | 15 | 0.738 [0.717, 0.758] | 0.989 [0.982, 0.993] | 0 | 1 |
| csharp | testcontainers/testcontainers-dotnet | 13a7827b3d12 | 830 | 3795 | 3198 | 3183 | 612 | 15 | 0.839 [0.827, 0.850] | 0.995 [0.992, 0.997] | 0 | 0 |
| csharp | DevToys-app/DevToys | 2dbbc8aa5949 | 529 | 1522 | 1495 | 1372 | 150 | 123 | 0.901 [0.885, 0.915] | 0.918 [0.903, 0.931] | 0 | 0 |
| csharp | jellyfin/jellyfin | 035e2cdfbd61 | 2318 | 13825 | 12680 | 12542 | 1283 | 138 | 0.907 [0.902, 0.912] | 0.989 [0.987, 0.991] | 0 | 0 |
| csharp | PowerShell/PowerShell | c9f042ffde6e | 981 | 11493 | 10318 | 9799 | 1694 | 519 | 0.853 [0.846, 0.859] | 0.950 [0.945, 0.954] | 0 | 408 |
| csharp | files-community/Files | 1138a05a1e82 | | | | | | | truth unavailable: Windows only: the build runs cswinrt.exe and the XAML compiler | | | |
| csharp | KnifeLemon/Filee | 992450ee54d3 | 1768 | 11197 | 10610 | 10359 | 838 | 251 | 0.925 [0.920, 0.930] | 0.976 [0.973, 0.979] | 0 | 0 |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 43621 | 39636 | 38575 | 0.884 [0.881, 0.887] | 0.973 [0.972, 0.975] |

## Tuned (repos earlier fixes were tuned on; reported separately, never in headline numbers)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | App-vNext/Polly | 289f29808f70 | 781 | 8599 | 8295 | 7980 | 619 | 315 | 0.928 [0.922, 0.933] | 0.962 [0.958, 0.966] | 0 | 0 |
| csharp | jbogard/MediatR | 62010baf1285 | 157 | 581 | 598 | 520 | 61 | 78 | 0.895 [0.867, 0.917] | 0.870 [0.840, 0.894] | 0 | 0 |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 9180 | 8893 | 8500 | 0.926 [0.920, 0.931] | 0.956 [0.951, 0.960] |

## Spot-check samples (held-out, seed 20261103)

Five random disagreeing edges per language, drawn from the pooled false negatives and false positives. Classification is filled in by hand in the PR; this table is the sample.

| lang | kind | repo | source | target |
|---|---|---|---|---|
| csharp | FN | testcontainers/testcontainers-dotnet | `tests/Testcontainers.ClickHouse.Tests/ClickHouseContainerTest.cs` | `src/Testcontainers/Builders/ContainerBuilder`3.cs` |
| csharp | FP | PowerShell/PowerShell | `src/System.Management.Automation/security/wldpNativeMethods.cs` | `src/System.Management.Automation/utils/tracing/PSEtwLog.cs` |
| csharp | FN | DevToys-app/DevToys | `src/app/dev/DevToys.Blazor/Components/Text/MonacoEditor/MonacoEditorDiff.razor.cs` | `src/app/dev/DevToys.Blazor/Components/Text/MonacoEditor/RicherMonacoEditorBase.cs` |
| csharp | FP | PowerShell/PowerShell | `src/Microsoft.PowerShell.Commands.Management/commands/management/Computer.cs` | `src/System.Management.Automation/engine/Modules/RemoteDiscoveryHelper.cs` |
| csharp | FN | jellyfin/jellyfin | `Emby.Server.Implementations/Library/Resolvers/TV/SeriesResolver.cs` | `MediaBrowser.Controller/Entities/Folder.cs` |

## Repositories added on 2026-12-31

ShareX/ShareX and KnifeLemon/Filee were added to the held-out set by hand, after
the resolver was written and before it was run on either. Nothing was tuned on
them. Filee alone: recall 0.925, precision 0.976. ShareX has no truth, for the
reason in the table above.

## Misses and false links by cause (held-out, 6 scored repos)

Classified by a one-off Roslyn script that applies one rule per link; a few samples per large cause were read by hand.

### Missed (5046)

| links | cause |
|---:|---|
| 3681 | a member is used without naming its type |
| 528 | PowerShell: one end is a gitignored generated file (almost all under `gen/`) |
| 426 | Roslyn over source files cannot bind it either |
| 159 | the type is written but not matched (alias, nesting, same-named type, visibility) |
| 119 | an extension method is named like a standard .NET one, so no edge is made |
| 112 | a member is used through `using static` |
| 21 | an extension method call is not matched |

### False (1061)

| links | cause |
|---:|---|
| 557 | mostly a method call sharing its name with a visible extension method |
| 296 | PowerShell: the type is used only in an `#if` branch the Unix build does not compile |
| 181 | a member, local or parameter is named like a type |
| 17 | same name in a project the source does not reference |
| 10 | another type or an external one has the same name, or other |

