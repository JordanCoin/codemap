package scanner

import (
	"context"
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

// findRoslyn returns the newest installed toolchain.
func findRoslyn(ctx context.Context) (roslynToolchain, error) {
	out, err := exec.CommandContext(ctx, "dotnet", "--list-sdks").Output()
	if err == nil {
		exists := func(dir string) bool {
			_, err := os.Stat(filepath.Join(dir, "Microsoft.CodeAnalysis.CSharp.dll"))
			return err == nil
		}
		if t, ok := newestSDK(string(out), exists); ok {
			return t, nil
		}
	}
	return roslynToolchain{}, errNoRoslyn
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
