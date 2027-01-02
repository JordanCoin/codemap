package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// roslynToolchain is an installed Roslyn that the helper can be built against.
type roslynToolchain struct {
	kind    string // "sdk" or "vs"
	version string
	dir     string // folder holding Microsoft.CodeAnalysis.CSharp.dll
}

func (t roslynToolchain) String() string {
	if t.kind == "vs" {
		return "Visual Studio " + t.version
	}
	return ".NET SDK " + t.version
}

var errNoRoslyn = errors.New("no Roslyn found")

// findRoslyn returns the newest .NET SDK, else Visual Studio.
func findRoslyn(ctx context.Context) (roslynToolchain, error) {
	if out, err := listSDKs(ctx); err == nil {
		if t, ok := newestSDK(string(out), hasRoslyn); ok {
			return t, nil
		}
	}
	if t, ok := findVisualStudio(ctx); ok {
		return t, nil
	}
	// A search cut short did not show that there is no Roslyn.
	if err := ctx.Err(); err != nil {
		return roslynToolchain{}, err
	}
	return roslynToolchain{}, errNoRoslyn
}

// listSDKs runs dotnet from codemap's cache. Run from the scanned repository,
// its global.json could list SDK folders of its own, whose DLLs would then run.
func listSDKs(ctx context.Context) ([]byte, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(cache, "codemap")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "dotnet", "--list-sdks")
	cmd.Dir = dir
	return cmd.Output()
}

func hasRoslyn(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "Microsoft.CodeAnalysis.CSharp.dll"))
	return err == nil
}

// findVisualStudio returns the Roslyn of the newest Visual Studio or Build
// Tools, which Windows machines can have without a .NET SDK.
func findVisualStudio(ctx context.Context) (roslynToolchain, bool) {
	programs := os.Getenv("ProgramFiles(x86)")
	if programs == "" {
		return roslynToolchain{}, false
	}
	vswhere := filepath.Join(programs, "Microsoft Visual Studio", "Installer", "vswhere.exe")
	// -sort puts the newest first.
	out, err := exec.CommandContext(ctx, vswhere, "-sort", "-products", "*", "-utf8", "-format", "json").Output()
	if err == nil {
		if t, ok := pickVisualStudio(out, hasRoslyn); ok {
			return t, true
		}
	}
	// Visual Studio 2015 predates vswhere.
	if dir := filepath.Join(programs, "MSBuild", "14.0", "Bin"); hasRoslyn(dir) {
		return roslynToolchain{kind: "vs", version: "14.0", dir: dir}, true
	}
	return roslynToolchain{}, false
}

// pickVisualStudio takes the first install in vswhere's JSON that has Roslyn.
func pickVisualStudio(vswhere []byte, exists func(string) bool) (roslynToolchain, bool) {
	var installs []struct{ InstallationPath, InstallationVersion string }
	if json.Unmarshal(vswhere, &installs) != nil {
		return roslynToolchain{}, false
	}
	for _, install := range installs {
		if dir, ok := visualStudioRoslyn(install.InstallationPath, exists); ok {
			return roslynToolchain{kind: "vs", version: install.InstallationVersion, dir: dir}, true
		}
	}
	return roslynToolchain{}, false
}

// visualStudioRoslyn finds Roslyn inside a Visual Studio install: "Current"
// from 2019, "15.0" in 2017.
func visualStudioRoslyn(install string, exists func(string) bool) (string, bool) {
	for _, version := range []string{"Current", "15.0"} {
		if dir := filepath.Join(install, "MSBuild", version, "Bin", "Roslyn"); exists(dir) {
			return dir, true
		}
	}
	return "", false
}

// serverGCConfig turns the server collector on in a .NET Framework config file.
func serverGCConfig(config []byte) []byte {
	const setting = `<gcServer enabled="true"/>`
	text := string(config)
	switch {
	case strings.Contains(text, "<runtime>"):
		text = strings.Replace(text, "<runtime>", "<runtime>"+setting, 1)
	case strings.Contains(text, "</configuration>"):
		text = strings.Replace(text, "</configuration>", "<runtime>"+setting+"</runtime></configuration>", 1)
	default:
		text = "<configuration><runtime>" + setting + "</runtime></configuration>"
	}
	return []byte(text)
}

// newestSDK picks from `dotnet --list-sdks` lines, "<version> [<dir>]", the
// newest SDK of 2.1 or later that has Roslyn.
func newestSDK(listing string, exists func(string) bool) (roslynToolchain, bool) {
	var best roslynToolchain
	var bestKey []int
	for _, line := range strings.Split(listing, "\n") {
		version, dir, ok := strings.Cut(strings.TrimSpace(line), " [")
		key := sdkKey(version)
		if !ok || slices.Compare(key, []int{2, 1}) < 0 || slices.Compare(key, bestKey) <= 0 {
			continue
		}
		root := filepath.Join(strings.TrimSuffix(dir, "]"), version, "Roslyn")
		for _, candidate := range []string{filepath.Join(root, "bincore"), root} {
			if exists(candidate) {
				best, bestKey = roslynToolchain{kind: "sdk", version: version, dir: candidate}, key
				break
			}
		}
	}
	return best, bestKey != nil
}

// sdkKey orders versions: numbers first, then a release above its previews.
func sdkKey(version string) []int {
	release, preview, isPreview := strings.Cut(version, "-")
	var key []int
	for _, part := range strings.Split(release, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		key = append(key, n)
	}
	if !isPreview {
		return append(key, 1)
	}
	key = append(key, 0)
	// "preview.2" after "preview.1", and "rc.1" after both.
	if strings.HasPrefix(preview, "rc") {
		key = append(key, 1)
	} else {
		key = append(key, 0)
	}
	for _, part := range strings.Split(preview, ".") {
		if n, err := strconv.Atoi(part); err == nil {
			key = append(key, n)
		}
	}
	return key
}

// targetFramework is the framework an SDK of this version builds for its own runtime.
func targetFramework(sdkVersion string) string {
	key := sdkKey(sdkVersion)
	if len(key) < 2 {
		return ""
	}
	if key[0] < 5 {
		return fmt.Sprintf("netcoreapp%d.%d", key[0], key[1])
	}
	return fmt.Sprintf("net%d.%d", key[0], key[1])
}
