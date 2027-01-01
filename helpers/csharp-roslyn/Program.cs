// Experiment: C# edges from Roslyn's semantic model over the source files only.
// No MSBuild, restore or generators, so nothing from the repository runs.
//
// stdin: repo-relative .cs paths and `using<TAB>namespace` lines, then an empty
// line; it must stay open while the answer is wanted. stdout: `source<TAB>target`. argv[0]: repo root.
// C# 6, so that every Roslyn compiler since the first can build it, and only
// APIs that Roslyn 1.0 has.
using System;
using System.Collections.Concurrent;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Runtime.InteropServices;
using System.Threading;
using System.Threading.Tasks;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;

class Program
{
    static void Main(string[] args)
    {
        var root = Path.GetFullPath(args[0]);

        // The global usings MSBuild would have generated.
        var usings = new HashSet<string>
        {
            "System", "System.Collections.Generic", "System.IO", "System.Linq",
            "System.Net.Http", "System.Threading", "System.Threading.Tasks",
        };
        var paths = new List<string>();
        string line;
        while ((line = Console.ReadLine()) != null && line.Length > 0)
        {
            if (line.StartsWith("using\t")) usings.Add(line.Substring(6));
            else paths.Add(line);
        }
        // Codemap holds stdin open, so its end means codemap is gone.
        new Thread(() => { Console.OpenStandardInput().CopyTo(Stream.Null); Environment.Exit(1); }) { IsBackground = true }.Start();

        // The newest C# this Roslyn reads. Preview is not in the first releases.
        LanguageVersion version;
        if (!Enum.TryParse("Preview", out version))
            version = Enum.GetValues(typeof(LanguageVersion)).Cast<LanguageVersion>().Max();
        // shortcut: assumes a recent .NET target, so its #if branches are the live ones.
        var newest = Math.Max(10, Environment.Version.Major);
        var options = CSharpParseOptions.Default.WithLanguageVersion(version).WithPreprocessorSymbols(
            new[] { "NET", "NETCOREAPP" }.Concat(Enumerable.Range(5, newest - 4).Select(v => "NET" + v + "_0_OR_GREATER")));

        var trees = new SyntaxTree[paths.Count];
        Parallel.For(0, paths.Count, i =>
            trees[i] = CSharpSyntaxTree.ParseText(File.ReadAllText(Path.Combine(root, paths[i])), options, path: paths[i]));
        // Code newer than this Roslyn loses so many links that name matching
        // does better, so give up when more than a tenth of the files fail to parse.
        // shortcut: a fixed share; measure on old SDKs if it proves too strict.
        var unread = trees.Count(t => t.GetDiagnostics().Any(d => d.Severity == DiagnosticSeverity.Error));
        if (unread * 10 > trees.Length)
        {
            Console.Error.WriteLine(unread + " of " + trees.Length + " C# files use syntax this Roslyn cannot read");
            Environment.Exit(3);
        }

        // Before C# 10 there is no `global using`, so each file gets the usings.
        var generated = CSharpSyntaxTree.ParseText(string.Concat(usings.Select(u => "global using " + u + ";\n")), options);
        if (generated.GetDiagnostics().Any(d => d.Severity == DiagnosticSeverity.Error))
        {
            var directives = usings.Select(u => SyntaxFactory.UsingDirective(SyntaxFactory.ParseName(u))).ToArray();
            Parallel.For(0, paths.Count, i => trees[i] = CSharpSyntaxTree.Create(
                ((CompilationUnitSyntax)trees[i].GetRoot()).AddUsings(directives), options, paths[i]));
            generated = null;
        }

        // In input order, so that the compilation is the same on every run.
        var sources = new Dictionary<SyntaxTree, string>();
        for (var i = 0; i < trees.Length; i++) sources[trees[i]] = paths[i];

        // The .NET and ASP.NET assemblies of the runtime this is running on.
        // (.NET Framework loads mscorlib from the GAC, so its path would not do.)
        var runtime = RuntimeEnvironment.GetRuntimeDirectory().TrimEnd(Path.DirectorySeparatorChar);
        var web = runtime.Replace("Microsoft.NETCore.App", "Microsoft.AspNetCore.App");
        var references = new[] { runtime, web }.Distinct().Where(Directory.Exists)
            .SelectMany(d => Directory.GetFiles(d, "*.dll"))
            .Where(IsFramework)
            .Where(IsManaged)
            .Select(f => MetadataReference.CreateFromFile(f));

        // shortcut: one compilation for the whole repository; split by project if
        // same-named types across projects turn out to cost precision.
        var compilation = CSharpCompilation.Create("repo", sources.Keys.Concat(generated == null ? new SyntaxTree[0] : new[] { generated }), references);

        // Every name a file declares: the identifiers that are not uses, using
        // aliases, and the names no file spells (below). A use
        // of any other name cannot lead to a file here, so it is not bound.
        var declared = new HashSet<string>(sources.Keys.AsParallel().SelectMany(t => t.GetRoot().DescendantTokens()
            .Where(k => k.IsKind(SyntaxKind.IdentifierToken) && (!(k.Parent is SimpleNameSyntax) || k.Parent.Parent is NameEqualsSyntax))
            .Select(k => k.ValueText)));
        declared.Add("Program");
        // A delegate's members lead to the file that declares the delegate.
        declared.UnionWith(new[] { "Invoke", "BeginInvoke", "EndInvoke" });

        var edges = new ConcurrentDictionary<string, bool>();
        Parallel.ForEach(sources, pair =>
        {
            var tree = pair.Key;
            var source = pair.Value;
            var model = compilation.GetSemanticModel(tree);
            foreach (var name in tree.GetRoot().DescendantNodes().OfType<SimpleNameSyntax>())
            {
                if (name.Identifier.Text == "var") continue;
                var text = name.Identifier.ValueText;
                if (!declared.Contains(text) && !declared.Contains(text + "Attribute")) continue;
                var info = model.GetSymbolInfo(name);
                var symbols = info.Symbol != null ? new[] { info.Symbol } : info.CandidateSymbols.AsEnumerable();
                foreach (var found in symbols)
                {
                    var symbol = found;
                    var method = symbol as IMethodSymbol;
                    if (method != null && method.MethodKind == MethodKind.Constructor) symbol = method.ContainingType;
                    else if (method != null) symbol = method.ReducedFrom ?? method;
                    if (symbol is INamespaceSymbol) continue;
                    foreach (var declaration in symbol.OriginalDefinition.DeclaringSyntaxReferences)
                    {
                        string target;
                        if (sources.TryGetValue(declaration.SyntaxTree, out target) && target != source)
                            edges.TryAdd(source + "\t" + target, true);
                    }
                }
            }
        });
        foreach (var edge in edges.Keys.OrderBy(k => k, StringComparer.Ordinal)) Console.WriteLine(edge);
    }

    static bool IsFramework(string path)
    {
        var name = Path.GetFileName(path);
        return name.StartsWith("System") || name.StartsWith("Microsoft") || name == "mscorlib.dll" || name == "netstandard.dll";
    }

    static bool IsManaged(string path)
    {
        try { System.Reflection.AssemblyName.GetAssemblyName(path); return true; }
        catch (BadImageFormatException) { return false; }
    }
}
