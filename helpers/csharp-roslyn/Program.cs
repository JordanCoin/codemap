// Experiment: C# edges from Roslyn's semantic model over the source files only.
// No MSBuild, restore or generators, so nothing from the repository runs.
//
// stdin: repo-relative .cs paths and `using<TAB>namespace` lines, then an empty
// line; it must stay open while the answer is wanted. stdout: `source<TAB>target`. argv[0]: repo root.
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;

var root = Path.GetFullPath(args[0]);
// shortcut: assumes a recent .NET target, so its #if branches are the live ones.
var options = CSharpParseOptions.Default.WithLanguageVersion(LanguageVersion.Preview).WithPreprocessorSymbols(
    new[] { "NET", "NETCOREAPP" }.Concat(Enumerable.Range(5, 6).Select(v => $"NET{v}_0_OR_GREATER")));

// The global usings MSBuild would have generated.
var usings = new HashSet<string>
{
    "System", "System.Collections.Generic", "System.IO", "System.Linq",
    "System.Net.Http", "System.Threading", "System.Threading.Tasks",
};
var paths = new List<string>();
while (Console.ReadLine() is { Length: > 0 } line)
{
    if (line.StartsWith("using\t")) usings.Add(line[6..]);
    else paths.Add(line);
}
// Codemap holds stdin open, so its end means codemap is gone.
new Thread(() => { Console.OpenStandardInput().CopyTo(Stream.Null); Environment.Exit(1); }) { IsBackground = true }.Start();

var sources = new Dictionary<SyntaxTree, string>();
foreach (var path in paths)
{
    var tree = CSharpSyntaxTree.ParseText(File.ReadAllText(Path.Combine(root, path)), options, path: path);
    sources[tree] = path;
}
var generated = CSharpSyntaxTree.ParseText(string.Concat(usings.Select(u => $"global using {u};\n")), options);

// The .NET and ASP.NET assemblies of the runtime this is running on.
var runtime = Path.GetDirectoryName(typeof(object).Assembly.Location)!;
var web = runtime.Replace("Microsoft.NETCore.App", "Microsoft.AspNetCore.App");
var references = new[] { runtime, web }.Where(Directory.Exists)
    .SelectMany(d => Directory.GetFiles(d, "*.dll"))
    .Where(f => Path.GetFileName(f).StartsWith("System") || Path.GetFileName(f).StartsWith("Microsoft"))
    .Where(IsManaged)
    .Select(f => MetadataReference.CreateFromFile(f));

// shortcut: one compilation for the whole repository; split by project if
// same-named types across projects turn out to cost precision.
var compilation = CSharpCompilation.Create("repo", sources.Keys.Append(generated), references);

var edges = new System.Collections.Concurrent.ConcurrentDictionary<string, bool>();
Parallel.ForEach(sources, pair =>
{
    var (tree, source) = pair;
    var model = compilation.GetSemanticModel(tree);
    foreach (var name in tree.GetRoot().DescendantNodes().OfType<SimpleNameSyntax>())
    {
        if (name is IdentifierNameSyntax { IsVar: true }) continue;
        var info = model.GetSymbolInfo(name);
        foreach (var found in info.Symbol is { } one ? [one] : info.CandidateSymbols.AsEnumerable())
        {
            var symbol = found;
            if (symbol is IMethodSymbol { MethodKind: MethodKind.Constructor } ctor) symbol = ctor.ContainingType;
            if (symbol is IMethodSymbol method) symbol = method.ReducedFrom ?? method;
            if (symbol is INamespaceSymbol) continue;
            foreach (var declaration in symbol.OriginalDefinition.DeclaringSyntaxReferences)
                if (sources.TryGetValue(declaration.SyntaxTree, out var target) && target != source)
                    edges.TryAdd($"{source}\t{target}", true);
        }
    }
});
foreach (var edge in edges.Keys.Order(StringComparer.Ordinal)) Console.WriteLine(edge);

static bool IsManaged(string path)
{
    try { System.Reflection.AssemblyName.GetAssemblyName(path); return true; }
    catch (BadImageFormatException) { return false; }
}
