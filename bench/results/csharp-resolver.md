# codemap dev import-accuracy benchmark results (csharp only)

Scope: in-repo source file to in-repo source file edges, as defined in bench/README.md. Recall = truth edges codemap found. Precision = codemap edges that are in truth. 95% intervals are Wilson score intervals on the full census (no sampling).

## Held-out (not fully pre-registered; see bench/README.md)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | RicoSuter/NSwag | 9fa77c87ad26 | 399 | 1789 | 1446 | 1344 | 445 | 102 | 0.751 [0.731, 0.771] | 0.929 [0.915, 0.942] | 0 | 1 |
| csharp | testcontainers/testcontainers-dotnet | 13a7827b3d12 | 830 | 3795 | 3213 | 3186 | 609 | 27 | 0.840 [0.828, 0.851] | 0.992 [0.988, 0.994] | 0 | 0 |
| csharp | DevToys-app/DevToys | 2dbbc8aa5949 | 529 | 1522 | 1551 | 1376 | 146 | 175 | 0.904 [0.888, 0.918] | 0.887 [0.870, 0.902] | 0 | 0 |
| csharp | jellyfin/jellyfin | 035e2cdfbd61 | 2318 | 13825 | 12950 | 12626 | 1199 | 324 | 0.913 [0.908, 0.918] | 0.975 [0.972, 0.978] | 0 | 0 |
| csharp | PowerShell/PowerShell | c9f042ffde6e | 981 | 11493 | 10332 | 9803 | 1690 | 529 | 0.853 [0.846, 0.859] | 0.949 [0.944, 0.953] | 0 | 408 |
| csharp | files-community/Files | 1138a05a1e82 | | | | | | | truth unavailable: Windows only: the build runs cswinrt.exe and the XAML compiler | | | |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 32424 | 29492 | 28335 | 0.874 [0.870, 0.877] | 0.961 [0.958, 0.963] |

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
| csharp | FN | RicoSuter/NSwag | `src/NSwag.Generation.WebApi/Processors/OperationConsumesProcessor.cs` | `src/NSwag.Core/OpenApiOperationDescription.cs` |
| csharp | FP | jellyfin/jellyfin | `MediaBrowser.XbmcMetadata/Parsers/BaseNfoParser.cs` | `src/Jellyfin.Extensions/ReadOnlyListExtension.cs` |
| csharp | FN | testcontainers/testcontainers-dotnet | `src/Testcontainers.Vault/VaultBuilder.cs` | `src/Testcontainers/Configurations/WaitStrategies/IWaitForContainerOS.cs` |
| csharp | FP | PowerShell/PowerShell | `src/System.Management.Automation/utils/PowerShellETWTracer.cs` | `src/System.Management.Automation/engine/ErrorPackage.cs` |
| csharp | FN | testcontainers/testcontainers-dotnet | `src/Testcontainers/Containers/TarOutputMemoryStream.cs` | `src/Testcontainers/Configurations/Volumes/IMount.cs` |

## Misses and false links by cause (held-out, 5 repos)

Classified by a one-off Roslyn script that applies one rule per link; a few samples per large cause were read by hand.

### Missed (4089)

| links | cause |
|---:|---|
| 3144 | a member is used without naming its type |
| 528 | PowerShell: one end is a gitignored generated file (almost all under `gen/`) |
| 246 | Roslyn over source files cannot bind it either |
| 117 | the type is written but not matched (alias, nesting, same-named type, visibility) |
| 33 | a member is used through `using static` |
| 21 | an extension method call is not matched |

### False (1157)

| links | cause |
|---:|---|
| 684 | mostly a method call sharing its name with a visible extension method (`FirstOrDefault`, `Count`) |
| 296 | PowerShell: the type is used only in an `#if` branch the Unix build does not compile |
| 150 | a member, local or parameter is named like a type |
| 17 | same name in a project the source does not reference |
| 10 | another type has the same name, or other |

