# codemap dev import-accuracy benchmark results (csharp only)

Scope: in-repo source file to in-repo source file edges, as defined in bench/README.md. Recall = truth edges codemap found. Precision = codemap edges that are in truth. 95% intervals are Wilson score intervals on the full census (no sampling).

## Held-out (pre-registered, never used to tune codemap)

| lang | repo | sha | sources | n truth | n codemap | tp | fn | fp | recall [95% CI] | precision [95% CI] | fp via workspace package | codemap edges to out-of-universe targets |
|---|---|---|---:|---:|---:|---:|---:|---:|---|---|---:|---:|
| csharp | RicoSuter/NSwag | 9fa77c87ad26 | 399 | 1789 | 1446 | 1344 | 445 | 102 | 0.751 [0.731, 0.771] | 0.929 [0.915, 0.942] | 0 | 0 |
| csharp | testcontainers/testcontainers-dotnet | 13a7827b3d12 | 830 | 3795 | 3213 | 3186 | 609 | 27 | 0.840 [0.828, 0.851] | 0.992 [0.988, 0.994] | 0 | 0 |
| csharp | DevToys-app/DevToys | 2dbbc8aa5949 | 529 | 1522 | 1551 | 1376 | 146 | 175 | 0.904 [0.888, 0.918] | 0.887 [0.870, 0.902] | 0 | 0 |

Pooled per language (counts summed across the group's repos):

| lang | n truth | n codemap | tp | recall [95% CI] | precision [95% CI] |
|---|---:|---:|---:|---|---|
| csharp | 7106 | 6210 | 5906 | 0.831 [0.822, 0.840] | 0.951 [0.945, 0.956] |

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
| csharp | FN | RicoSuter/NSwag | `src/NSwag.Commands/Commands/CodeGeneration/OpenApiToCSharpCommandBase.cs` | `src/NSwag.CodeGeneration/ClientGeneratorBaseSettings.cs` |
| csharp | FP | DevToys-app/DevToys | `src/app/dev/DevToys.Api/Tool/GUI/Components/IUIUtf32IconDropDownButton.cs` | `src/app/dev/DevToys.Api/Tool/GUI/Components/IUISinglelineTextInput.cs` |
| csharp | FN | RicoSuter/NSwag | `src/NSwag.Generation.AspNetCore.Tests/Parameters/HeaderParametersTests.cs` | `src/NSwag.Core/OpenApiParameter.cs` |
| csharp | FP | DevToys-app/DevToys | `src/app/dev/DevToys.Core/Tools/GuiToolProvider.cs` | `src/app/dev/DevToys.Api/Tool/GUI/Components/IUIMultiLineTextInput.cs` |
| csharp | FN | RicoSuter/NSwag | `src/NSwag.Generation.AspNetCore.Tests/Responses/ProducesTests.cs` | `src/NSwag.Core/OpenApiDocument.cs` |
