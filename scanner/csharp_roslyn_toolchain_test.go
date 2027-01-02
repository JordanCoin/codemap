package scanner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewestSDK(t *testing.T) {
	all := func(string) bool { return true }
	for _, c := range []struct{ listing, want string }{
		{"9.0.100 [/a]\n10.0.116 [/a]\n", "10.0.116"},
		{"11.0.100-preview.1.25 [/a]\n11.0.100 [/a]\n", "11.0.100"},
		{"11.0.100 [/a]\n12.0.100-preview.1.27 [/a]\n", "12.0.100-preview.1.27"},
		{"9.0.100 [/a]\n13.0.100 [/a]\n12.0.100 [/a]\n", "13.0.100"},
		{"8.0.100 [C:\\Program Files\\dotnet\\sdk]\r\n", "8.0.100"},
		{"1.1.14 [/a]\n2.0.3 [/a]\n", ""},
		{"", ""},
	} {
		got, ok := newestSDK(c.listing, all)
		if got.version != c.want || ok != (c.want != "") {
			t.Errorf("newestSDK(%q) = %q, %v; want %q", c.listing, got.version, ok, c.want)
		}
	}
	got, _ := newestSDK("8.0.100 [C:\\Program Files\\dotnet\\sdk]\r\n", all)
	if want := filepath.Join(`C:\Program Files\dotnet\sdk`, "8.0.100", "Roslyn", "bincore"); got.dir != want {
		t.Errorf("dir = %q, want %q", got.dir, want)
	}
	// A later SDK may keep Roslyn one folder up.
	flat := filepath.Join("/a", "12.0.100", "Roslyn")
	got, ok := newestSDK("12.0.100 [/a]\n", func(dir string) bool { return dir == flat })
	if !ok || got.dir != flat {
		t.Errorf("dir = %q, %v, want %q", got.dir, ok, flat)
	}
	if _, ok := newestSDK("8.0.100 [/a]\n", func(string) bool { return false }); ok {
		t.Error("an SDK without Roslyn was chosen")
	}
}

func TestTargetFramework(t *testing.T) {
	for version, want := range map[string]string{
		"2.1.818": "netcoreapp2.1", "3.1.426": "netcoreapp3.1", "5.0.408": "net5.0",
		"11.0.100-rc.1": "net11.0", "12.0.100": "net12.0", "13.0.100": "net13.0",
	} {
		if got := targetFramework(version); got != want {
			t.Errorf("targetFramework(%q) = %q, want %q", version, got, want)
		}
	}
}

func TestVisualStudioRoslyn(t *testing.T) {
	want := filepath.Join("vs", "MSBuild", "15.0", "Bin", "Roslyn")
	if got, ok := visualStudioRoslyn("vs", func(dir string) bool { return dir == want }); !ok || got != want {
		t.Errorf("visualStudioRoslyn = %q, %v, want %q", got, ok, want)
	}
	if _, ok := visualStudioRoslyn("vs", func(string) bool { return false }); ok {
		t.Error("an install without Roslyn was chosen")
	}
}

func TestServerGCConfig(t *testing.T) {
	for in, want := range map[string]string{
		"<configuration><runtime><x/></runtime></configuration>": `<configuration><runtime><gcServer enabled="true"/><x/></runtime></configuration>`,
		"<configuration></configuration>":                        `<configuration><runtime><gcServer enabled="true"/></runtime></configuration>`,
		"":                                                       `<configuration><runtime><gcServer enabled="true"/></runtime></configuration>`,
	} {
		if got := string(serverGCConfig([]byte(in))); got != want {
			t.Errorf("serverGCConfig(%q) = %q, want %q", in, got, want)
		}
	}
}

// A global.json in the scanned repository can name its own SDK folders, whose
// DLLs would then run.
func TestFindRoslynIgnoresTheRepositoryGlobalJSON(t *testing.T) {
	installed, err := findRoslyn(context.Background())
	if err != nil || installed.kind != "sdk" {
		t.Skip("no .NET SDK")
	}
	repo := t.TempDir()
	fake := filepath.Join(repo, "fake", "sdk", installed.version, "Roslyn", "bincore")
	if err := os.MkdirAll(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(fake, "Microsoft.CodeAnalysis.CSharp.dll"): "",
		filepath.Join(repo, "global.json"):                       `{"sdk":{"paths":["fake"]}}`,
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(repo)
	got, err := findRoslyn(context.Background())
	if err != nil || strings.Contains(got.dir, "fake") {
		t.Fatalf("findRoslyn = %+v, %v", got, err)
	}
}

// SSMS and Test Agent are Visual Studio Installer products without Roslyn.
func TestPickVisualStudio(t *testing.T) {
	installs := []byte(`[{"installationPath":"ssms","installationVersion":"21.0"},{"installationPath":"vs","installationVersion":"17.9"}]`)
	got, ok := pickVisualStudio(installs, func(dir string) bool { return strings.HasPrefix(dir, "vs") })
	if !ok || got.version != "17.9" {
		t.Fatalf("pickVisualStudio = %+v, %v", got, ok)
	}
}

// Roslyn before 2.9 takes these types from the framework's facades.
func TestVisualStudioReferences(t *testing.T) {
	got := visualStudioReferences("vs", "fw")
	for _, name := range []string{"System.Runtime.dll", "System.Text.Encoding.dll", "System.Threading.Tasks.dll", "netstandard.dll"} {
		if !slices.Contains(got, filepath.Join("fw", name)) {
			t.Errorf("%s is not referenced: %v", name, got)
		}
	}
}
