package scanner

// Experiment: C# edges from Roslyn (helpers/csharp-roslyn) instead of name
// matching. Off unless CODEMAP_TRY_ROSLYN=true.
// To remove: delete the csharp_roslyn*.go files, the helper and the call in filegraph.go.

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	csharproslyn "codemap/helpers/csharp-roslyn"
	"codemap/internal/projectpath"
)

func csharpRoslynNote(t roslynToolchain) string {
	return "intra-project edges resolved by Roslyn from " + t.String() + " over source files alone; names that need a NuGet package or generated code to bind are missed, syntax newer than that Roslyn is not read, #if is read for a .NET build with no platform symbols such as UNIX, and an ambiguous name links every candidate"
}

// Many commands set no deadline of their own. The slowest benchmark repository,
// Filee, takes 11 seconds.
var csharpRoslynTimeout = 2 * time.Minute

// A <Using> value that can go into C# source; $(Property) cannot.
var csharpNamespace = regexp.MustCompile(`^[\w.]+$`)

// addCSharpRoslynEdges returns the coverage note. It reports false, leaving fg
// untouched, when Roslyn is off, missing or fails, so the caller falls back to
// name matching.
func addCSharpRoslynEdges(ctx context.Context, absRoot string, files []FileInfo, fg *FileGraph) (string, bool) {
	if os.Getenv("CODEMAP_TRY_ROSLYN") != "true" {
		return "", false
	}
	var names, usings []string
	projects := csharpProjects{root: absRoot, byDir: map[string]string{}, usings: map[string][]string{}}
	seen := map[string]bool{}
	for _, file := range files {
		if fileInfoLanguage(file) != "csharp" {
			continue
		}
		name := keyPath(file.Path)
		names = append(names, name)
		for _, using := range projects.items(projects.of(path.Dir(name))) {
			if !seen[using] && csharpNamespace.MatchString(using) {
				seen[using] = true
				usings = append(usings, using)
			}
		}
	}
	if len(names) == 0 {
		return "", false
	}
	limited, cancel := context.WithTimeout(ctx, csharpRoslynTimeout)
	defer cancel()
	toolchain, err := findRoslyn(limited)
	if errors.Is(err, errNoRoslyn) {
		fmt.Fprintln(os.Stderr, "csharp: no Roslyn found (needs the .NET SDK 2.1 or Visual Studio 2015, or later); used name matching. Unset CODEMAP_TRY_ROSLYN to skip it")
		return "", false
	}
	var command []string
	if err == nil {
		command, err = buildCSharpRoslyn(limited, toolchain)
	}
	var edges map[string][]string
	if err == nil {
		edges, err = csharpRoslynEdges(limited, command, absRoot, names, usings)
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", false // the caller gave up, so nobody reads the result
		}
		if limited.Err() != nil {
			err = limited.Err()
		}
		fmt.Fprintf(os.Stderr, "csharp: Roslyn failed (%v); used name matching. Unset CODEMAP_TRY_ROSLYN to skip it\n", err)
		return "", false
	}
	for from, targets := range edges {
		for _, to := range targets {
			fg.Imports[from] = append(fg.Imports[from], to)
			fg.Importers[to] = append(fg.Importers[to], from)
		}
	}
	return csharpRoslynNote(toolchain), true
}

const roslynCacheFile = "csharp-roslyn.gob"

// roslynCache is the last Roslyn answer for a repository. A file's links
// depend on its own content and on the surface of all files, which is
// everything but the bodies of their members.
type roslynCache struct {
	Key     string
	Surface string
	Stamps  map[string]fileStamp // every C# file; zero when changed too recently to tell
	Edges   map[string][]string
}

// csharpRoslynEdges asks the helper only for what changed since the last run,
// and does not start it when nothing did.
// shortcut: a .NET runtime updated without its SDK goes unseen until a C# file
// changes; add the runtime to the key if that ever moves a link.
func csharpRoslynEdges(ctx context.Context, command []string, absRoot string, names, usings []string) (map[string][]string, error) {
	key := analysisCacheKey(command[len(command)-1], strings.Join(usings, "\n"))
	var old roslynCache
	if !readCache(absRoot, roslynCacheFile, &old) || old.Key != key {
		old = roslynCache{}
	}
	// What the helper reads is described at the top of Program.cs.
	var input strings.Builder
	input.WriteString("known\t" + old.Surface + "\n")
	for _, using := range usings {
		input.WriteString("using\t" + using + "\n")
	}
	started := time.Now().UnixNano()
	stamps := make(map[string]fileStamp, len(names))
	kept := maps.Clone(old.Edges)
	changed := false
	for _, name := range names {
		stamp, ok := stampOf(filepath.Join(absRoot, name))
		if !ok || stamp != old.Stamps[name] {
			changed = true
			delete(kept, name)
			input.WriteString("changed\t")
		}
		input.WriteString(name + "\n")
		if started-max(stamp.Modified, stamp.Changed) < int64(racyWindow) {
			stamp = fileStamp{}
		}
		stamps[name] = stamp
	}
	if !changed && len(old.Stamps) == len(names) {
		return old.Edges, nil
	}
	out, err := runCSharpRoslyn(ctx, command, absRoot, input.String()+"\n")
	if err != nil {
		return nil, err
	}
	surface, links, _ := strings.Cut(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	edges := map[string][]string{}
	if surface == old.Surface && kept != nil {
		edges = kept
	}
	for _, line := range strings.Split(links, "\n") {
		if from, to, ok := strings.Cut(line, "\t"); ok {
			edges[from] = append(edges[from], to)
		}
	}
	// A project without a state directory, such as the temporary copies that
	// check and --stdin make, must not get one here.
	if dir, err := projectpath.StateDir(absRoot); err == nil {
		if _, err := os.Stat(dir); err == nil {
			writeCache(absRoot, roslynCacheFile, roslynCache{Key: key, Surface: surface, Stamps: stamps, Edges: edges})
		}
	}
	return edges, nil
}

func runCSharpRoslyn(ctx context.Context, command []string, absRoot, input string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command[0], append(command[1:], absRoot)...)
	cmd.Dir = filepath.Dir(command[len(command)-1])
	// The server collector halves the pauses of this allocation-heavy work.
	// .NET before 6 reads only the COMPlus_ name.
	// Profiling code to optimize it later does not pay off in so short a run.
	cmd.Env = append(os.Environ(), "DOTNET_gcServer=1", "COMPlus_gcServer=1", "DOTNET_TieredPGO=0")
	// Stdin stays open while codemap lives: the helper exits when it closes, so
	// it stops even if codemap is killed, as a hook over its time limit is.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	go func() { _, _ = io.WriteString(stdin, input) }()
	cmd.WaitDelay = time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("%w %s", err, first)
	}
	return out, nil
}

// roslynProject is everything the helper's build needs besides Program.cs.
// The NuGet.config leaves no package source, so nothing can be downloaded.
func roslynProject(t roslynToolchain) map[string][]byte {
	reference := func(name string) string {
		var path strings.Builder
		_ = xml.EscapeText(&path, []byte(filepath.Join(t.dir, name+".dll")))
		return fmt.Sprintf("    <Reference Include=\"%s\" />\n", path.String())
	}
	return map[string][]byte{
		"csharp-roslyn.csproj": []byte(`<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <OutputType>Exe</OutputType>
    <TargetFramework>` + targetFramework(t.version) + `</TargetFramework>
    <LangVersion>6</LangVersion>
    <UseAppHost>false</UseAppHost>
  </PropertyGroup>
  <ItemGroup>
` + reference("Microsoft.CodeAnalysis") + reference("Microsoft.CodeAnalysis.CSharp") + `  </ItemGroup>
</Project>
`),
		"global.json":  []byte(`{"sdk":{"version":"` + t.version + `"}}`),
		"NuGet.config": []byte(`<configuration><packageSources><clear /></packageSources></configuration>`),
		// Keeps settings in folders above the cache out of the build.
		"Directory.Build.props":   []byte(`<Project />`),
		"Directory.Build.targets": []byte(`<Project />`),
	}
}

// buildCSharpRoslyn compiles the helper into the user's cache on first use and
// returns the command that runs it. Nothing is built inside the scanned
// repository.
func buildCSharpRoslyn(ctx context.Context, t roslynToolchain) ([]string, error) {
	program, err := fs.ReadFile(csharproslyn.Source, "Program.cs")
	if err != nil {
		return nil, err
	}
	sources := map[string][]byte{}
	if t.kind == "sdk" {
		sources = roslynProject(t)
	}
	sources["Program.cs"] = program
	hash := sha256.New()
	hash.Write([]byte(t.version + "\n" + t.dir))
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		hash.Write(sources[name])
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	parent := filepath.Join(cache, "codemap")
	final := filepath.Join(parent, fmt.Sprintf("csharp-roslyn-%x", hash.Sum(nil)[:6]))
	built := filepath.Join(final, "out", "csharp-roslyn.dll")
	command := []string{"dotnet", built}
	if t.kind == "vs" {
		built = filepath.Join(final, "out", "csharp-roslyn.exe")
		command = []string{built}
	}
	if _, err := os.Stat(built); err == nil {
		return command, nil
	}

	// Build aside and rename, so that concurrent or killed runs leave no half build.
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(parent, "build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for name, data := range sources {
		if err := os.WriteFile(filepath.Join(tmp, name), data, 0o644); err != nil {
			return nil, err
		}
	}
	fmt.Fprintf(os.Stderr, "csharp: building the Roslyn helper with %s in %s (first run only)\n", t, final)
	compile := compileWithSDK
	if t.kind == "vs" {
		compile = compileWithVisualStudio
	}
	if err := compile(ctx, t, tmp); err != nil {
		return nil, fmt.Errorf("building the helper: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		if _, statErr := os.Stat(built); statErr != nil {
			return nil, err
		}
	}
	return command, nil
}

func compileWithSDK(ctx context.Context, _ roslynToolchain, dir string) error {
	// No build server outlives codemap. SDKs before 7 lack --disable-build-servers.
	cmd := exec.CommandContext(ctx, "dotnet", "build", "-c", "Release", "-o", "out", "-nodeReuse:false", "-p:UseSharedCompilation=false", "csharp-roslyn.csproj")
	cmd.Env = append(os.Environ(), "DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=1", "DOTNET_NOLOGO=1")
	return runCompiler(cmd, dir)
}

// compileWithVisualStudio runs the csc.exe beside Visual Studio's Roslyn.
func compileWithVisualStudio(ctx context.Context, t roslynToolchain, dir string) error {
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		return err
	}
	// The helper runs against the DLLs beside it, with the compiler's own
	// binding redirects.
	libraries, err := filepath.Glob(filepath.Join(t.dir, "*.dll"))
	if err != nil {
		return err
	}
	for _, library := range libraries {
		data, err := os.ReadFile(library)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, filepath.Base(library)), data, 0o644); err != nil {
			return err
		}
	}
	config, err := os.ReadFile(filepath.Join(t.dir, "csc.exe.config"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "csharp-roslyn.exe.config"), serverGCConfig(config), 0o644); err != nil {
		return err
	}

	args := []string{"/nologo", "/langversion:6", "/target:exe", "/optimize", "/out:" + filepath.Join("out", "csharp-roslyn.exe")}
	framework := filepath.Join(os.Getenv("WINDIR"), "Microsoft.NET", "Framework64", "v4.0.30319")
	for _, reference := range visualStudioReferences(t.dir, framework) {
		if _, err := os.Stat(reference); err == nil {
			args = append(args, "/r:"+reference)
		}
	}
	return runCompiler(exec.CommandContext(ctx, filepath.Join(t.dir, "csc.exe"), append(args, "Program.cs")...), dir)
}

// visualStudioReferences lists what csc may need; those that exist are used.
func visualStudioReferences(roslyn, framework string) []string {
	references := []string{
		filepath.Join(roslyn, "Microsoft.CodeAnalysis.dll"),
		filepath.Join(roslyn, "Microsoft.CodeAnalysis.CSharp.dll"),
		filepath.Join(roslyn, "System.Collections.Immutable.dll"),
	}
	// Facades that Roslyn's own references need.
	for _, facade := range []string{"System.Runtime", "System.Text.Encoding", "System.Threading.Tasks", "netstandard"} {
		references = append(references, filepath.Join(framework, facade+".dll"))
	}
	return references
}

// runCompiler reports the first line of a failed build that names an error.
func runCompiler(cmd *exec.Cmd, dir string) error {
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	for _, line := range strings.Split(string(output), "\n") {
		if strings.Contains(line, "error") {
			return errors.New(strings.TrimSpace(line))
		}
	}
	return err
}
