# codemap dev with CODEMAP_TRY_ROSLYN=true: import-accuracy results (csharp only)

Scope: in-repo source file to in-repo source file edges, as defined in bench/README.md. Recall = truth edges codemap found. Precision = codemap edges that are in truth. 95% intervals are Wilson score intervals on the full census (no sampling).

## Held-out (pre-registered, never used to tune codemap)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | RicoSuter/NSwag | 9fa77c87ad26 | 399 | 1789 | 1706 | 1703 | 86 | 3 | 0.952 [0.941, 0.961] | 0.998 [0.995, 0.999] | 0 | 0 |
| csharp | testcontainers/testcontainers-dotnet | 13a7827b3d12 | 830 | 3795 | 3751 | 3751 | 44 | 0 | 0.988 [0.984, 0.991] | 1.000 [0.999, 1.000] | 0 | 1 |
| csharp | DevToys-app/DevToys | 2dbbc8aa5949 | 529 | 1522 | 1522 | 1520 | 2 | 2 | 0.999 [0.995, 1.000] | 0.999 [0.995, 1.000] | 0 | 0 |
| csharp | jellyfin/jellyfin | 035e2cdfbd61 | 2318 | 13825 | 13657 | 13648 | 177 | 9 | 0.987 [0.985, 0.989] | 0.999 [0.999, 1.000] | 0 | 0 |
| csharp | PowerShell/PowerShell | c9f042ffde6e | 981 | 11493 | 11203 | 10817 | 676 | 386 | 0.941 [0.937, 0.945] | 0.966 [0.962, 0.969] | 0 | 407 |
| csharp | files-community/Files | 1138a05a1e82 | | | | | | | truth unavailable: Windows only: the build runs cswinrt.exe and the XAML compiler | | | |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 32424 | 31839 | 31439 | 0.970 [0.968, 0.971] | 0.987 [0.986, 0.989] |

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
| csharp | FN | testcontainers/testcontainers-dotnet | `build/Tasks.cs` | `build/Credentials.cs` |
| csharp | FP | PowerShell/PowerShell | `src/System.Management.Automation/namespaces/RegistrySecurity.cs` | `src/System.Management.Automation/namespaces/RegistryProvider.cs` |
| csharp | FN | jellyfin/jellyfin | `Emby.Server.Implementations/ScheduledTasks/Tasks/PeopleValidationTask.cs` | `src/Jellyfin.Database/Jellyfin.Database.Implementations/Entities/People.cs` |
| csharp | FP | PowerShell/PowerShell | `src/Microsoft.PowerShell.Commands.Management/commands/management/Computer.cs` | `src/System.Management.Automation/utils/Verbs.cs` |
| csharp | FN | jellyfin/jellyfin | `Jellyfin.Server.Implementations/Item/ItemCountService.cs` | `src/Jellyfin.Database/Jellyfin.Database.Implementations/Entities/AncestorId.cs` |

## Misses and false links by cause (held-out, 5 repos)

Classified by a one-off Roslyn script that applies one rule per link; a few samples per large cause were read by hand.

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
