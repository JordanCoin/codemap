// C# truth: file-level symbol-reference edges from the Roslyn compiler.
//
// Edge rule: F -> G when a name written in F binds to a symbol declared in G.
// A type name targets every file of a partial type; a member targets the file
// that declares the member. `var`, `new()` and comments write no name.
//
// Output, as go.py: `src\tdst` lines, `<out>.files`, `<out>.meta.json`.
// The repository must already be restored. Loading it runs its MSBuild logic,
// so use a throwaway environment for code you do not trust.
using System.Text.Json;
using Microsoft.Build.Locator;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp.Syntax;
using Microsoft.CodeAnalysis.MSBuild;

if (args.Length < 2)
{
    Console.Error.WriteLine("usage: roslyn <repo-root> <out-edges-file> [solution-or-project [Name=Value ...]]");
    return 2;
}
// Must run before any method that mentions an MSBuild type is compiled.
// Query from the repo so that its global.json picks the SDK.
var sdk = MSBuildLocator.QueryVisualStudioInstances(
    new VisualStudioInstanceQueryOptions { DiscoveryTypes = DiscoveryType.DotNetSdk, WorkingDirectory = Path.GetFullPath(args[0]) }).First();
MSBuildLocator.RegisterInstance(sdk);
return await Truth.Run(Path.GetFullPath(args[0]), args[1], args.ElementAtOrDefault(2),
    args.Skip(3).Select(a => a.Split('=', 2)).ToDictionary(p => p[0], p => p[1]), sdk.Version.ToString());

static class Truth
{
    public static async Task<int> Run(string root, string output, string? entry, Dictionary<string, string> properties, string sdkVersion)
    {
        if (entry is null)
        {
            var found = Directory.GetFiles(root, "*.sln").Concat(Directory.GetFiles(root, "*.slnx")).ToList();
            if (found.Count != 1)
                return Fail($"{found.Count} solutions in {root}; name one as the third argument");
            entry = found[0];
        }
        else entry = Path.GetFullPath(entry, root);

        using var workspace = MSBuildWorkspace.Create(properties);
        // Installer and other non-.NET projects in a solution.
        workspace.SkipUnrecognizedProjects = true;
        var failures = new List<string>();
        using var _ = workspace.RegisterWorkspaceFailedHandler(e =>
        {
            // A skipped .wixproj and the like is still reported as a failure.
            if (e.Diagnostic.Kind == WorkspaceDiagnosticKind.Failure
                && !e.Diagnostic.Message.Contains("is not associated with a language"))
                failures.Add(e.Diagnostic.Message);
        });
        var solution = entry.EndsWith("proj")
            ? (await workspace.OpenProjectAsync(entry)).Solution
            : await workspace.OpenSolutionAsync(entry);
        if (failures.Count > 0) return Fail(string.Join("\n", failures));

        // Sets, because a multi-targeted project loads once per framework and
        // linked files belong to several projects.
        var sources = new SortedSet<string>(StringComparer.Ordinal);
        var edges = new SortedSet<(string, string)>();
        foreach (var project in solution.Projects)
        {
            if (project.Language != LanguageNames.CSharp) continue;
            var compilation = (await project.GetCompilationAsync())!;
            // shortcut: any other compile error stops the run, since unbound names
            // would silently drop edges; relax only if a pinned repo needs it.
            // CS1705 is a version mismatch, common when the build stamps versions
            // in a target that loading does not run; names still bind.
            var errors = compilation.GetDiagnostics()
                .Where(d => d.Severity == DiagnosticSeverity.Error && d.Id != "CS1705").Take(10).ToList();
            if (errors.Count > 0) return Fail($"{project.Name}:\n{string.Join("\n", errors)}");

            foreach (var tree in compilation.SyntaxTrees)
            {
                if (Relative(root, tree.FilePath) is not { } source) continue;
                sources.Add(source);
                var model = compilation.GetSemanticModel(tree);
                foreach (var name in (await tree.GetRootAsync()).DescendantNodes().OfType<SimpleNameSyntax>())
                {
                    if (name is IdentifierNameSyntax { IsVar: true }) continue;
                    var info = model.GetSymbolInfo(name);
                    // nameof(Method) binds to candidates rather than one symbol.
                    foreach (var symbol in info.Symbol is { } one ? [one] : info.CandidateSymbols.AsEnumerable())
                        foreach (var target in Declarations(symbol))
                            if (Relative(root, target) is { } file && file != source)
                                edges.Add((source, file));
                }
            }
        }
        if (sources.Count == 0) return Fail("no C# sources loaded");

        File.WriteAllLines(output, edges.Where(e => sources.Contains(e.Item2)).Select(e => $"{e.Item1}\t{e.Item2}"));
        File.WriteAllLines(output + ".files", sources);
        var meta = JsonSerializer.Serialize(new
        {
            projects = solution.ProjectIds.Count,
            source_files = sources.Count,
            edges = edges.Count(e => sources.Contains(e.Item2)),
            dotnet_sdk = sdkVersion,
        });
        File.WriteAllText(output + ".meta.json", meta);
        Console.WriteLine(meta);
        return 0;
    }

    static IEnumerable<string> Declarations(ISymbol symbol)
    {
        if (symbol is IMethodSymbol { MethodKind: MethodKind.Constructor } ctor) symbol = ctor.ContainingType;
        if (symbol is IMethodSymbol method) symbol = method.ReducedFrom ?? method;
        // A namespace is "declared" by every file in it; naming one is not a use.
        return symbol is INamespaceSymbol
            ? []
            : symbol.OriginalDefinition.DeclaringSyntaxReferences.Select(r => r.SyntaxTree.FilePath);
    }

    // The repo-relative path, or null for generated and outside files. A source
    // generator's tree has a made-up path with no file behind it.
    static string? Relative(string root, string path)
    {
        if (!File.Exists(path) || path.EndsWith(".g.cs")) return null;
        var relative = Path.GetRelativePath(root, path).Replace('\\', '/');
        return relative.StartsWith("../") || Path.IsPathRooted(relative) || $"/{relative}".Contains("/obj/")
            ? null
            : relative;
    }

    static int Fail(string message)
    {
        Console.Error.WriteLine(message);
        return 1;
    }
}
