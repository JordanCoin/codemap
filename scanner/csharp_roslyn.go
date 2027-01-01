package scanner

// Experiment: C# edges from Roslyn (helpers/csharp-roslyn) instead of name
// matching. Off unless CODEMAP_TRY_ROSLYN=true.
// To remove: delete this file, its test, the helper and the call in filegraph.go.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	csharproslyn "codemap/helpers/csharp-roslyn"
)

const csharpRoslynNote = "intra-project edges resolved by Roslyn over source files alone; names that need a NuGet package or generated code to bind are missed, and #if is read for a .NET build with no platform symbols such as UNIX"

// Many commands set no deadline of their own. jellyfin takes 31 seconds.
var csharpRoslynTimeout = 2 * time.Minute

// A <Using> value that can go into C# source; $(Property) cannot.
var csharpNamespace = regexp.MustCompile(`^[\w.]+$`)

// addCSharpRoslynEdges reports false, leaving fg untouched, when Roslyn is off
// or fails, so the caller falls back to name matching.
func addCSharpRoslynEdges(ctx context.Context, absRoot string, files []FileInfo, fg *FileGraph) bool {
	if os.Getenv("CODEMAP_TRY_ROSLYN") != "true" {
		return false
	}
	// The helper reads "using<TAB>namespace" and source paths, up to an empty line.
	var input strings.Builder
	projects := csharpProjects{root: absRoot, byDir: map[string]string{}, usings: map[string][]string{}}
	seen := map[string]bool{}
	for _, file := range files {
		if fileInfoLanguage(file) != "csharp" {
			continue
		}
		name := keyPath(file.Path)
		input.WriteString(name + "\n")
		for _, using := range projects.items(projects.of(path.Dir(name))) {
			if !seen[using] && csharpNamespace.MatchString(using) {
				seen[using] = true
				input.WriteString("using\t" + using + "\n")
			}
		}
	}
	if input.Len() == 0 {
		return false
	}
	limited, cancel := context.WithTimeout(ctx, csharpRoslynTimeout)
	defer cancel()
	out, err := runCSharpRoslyn(limited, absRoot, input.String()+"\n")
	if err != nil {
		if limited.Err() != nil {
			err = limited.Err()
		}
		fmt.Fprintf(os.Stderr, "csharp: Roslyn failed (%v); used name matching. Unset CODEMAP_TRY_ROSLYN to skip it\n", err)
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		from, to, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if !ok {
			continue
		}
		fg.Imports[from] = append(fg.Imports[from], to)
		fg.Importers[to] = append(fg.Importers[to], from)
	}
	return true
}

func runCSharpRoslyn(ctx context.Context, absRoot, input string) ([]byte, error) {
	dll, err := buildCSharpRoslyn(ctx)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "dotnet", dll, absRoot)
	cmd.Dir = filepath.Dir(dll)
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

// buildCSharpRoslyn returns the helper DLL, building it into the user's cache
// on first use. Nothing is built inside the scanned repository.
func buildCSharpRoslyn(ctx context.Context) (string, error) {
	hash := sha256.New()
	sources := map[string][]byte{}
	for _, name := range []string{"Program.cs", "csharp-roslyn.csproj"} {
		data, err := fs.ReadFile(csharproslyn.Source, name)
		if err != nil {
			return "", err
		}
		sources[name] = data
		hash.Write(data)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	parent := filepath.Join(cache, "codemap")
	final := filepath.Join(parent, fmt.Sprintf("csharp-roslyn-%x", hash.Sum(nil)[:6]))
	dll := filepath.Join(final, "out", "csharp-roslyn.dll")
	if _, err := os.Stat(dll); err == nil {
		return dll, nil
	}

	// Build aside and rename, so that concurrent or killed runs leave no half build.
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(parent, "build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	for name, data := range sources {
		if err := os.WriteFile(filepath.Join(tmp, name), data, 0o644); err != nil {
			return "", err
		}
	}
	fmt.Fprintf(os.Stderr, "csharp: building the Roslyn helper in %s (first run only, restores NuGet packages)\n", final)
	cmd := exec.CommandContext(ctx, "dotnet", "build", "-c", "Release", "-o", "out", "csharp-roslyn.csproj", "--disable-build-servers")
	cmd.Dir = tmp
	cmd.WaitDelay = time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		for _, line := range strings.Split(string(output), "\n") {
			if strings.Contains(line, "error") {
				return "", fmt.Errorf("building the helper: %s", strings.TrimSpace(line))
			}
		}
		return "", fmt.Errorf("building the helper: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		if _, statErr := os.Stat(dll); statErr != nil {
			return "", err
		}
	}
	return dll, nil
}
