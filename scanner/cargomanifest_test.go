package scanner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func manifestFacts(t *testing.T, root, manifest string) []string {
	t.Helper()
	data, err := loadCargoManifest(context.Background(), filepath.Join(root, filepath.FromSlash(manifest)))
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := parseCargoMetadata(data)
	if err != nil {
		t.Fatal(err)
	}
	rel := func(path string) string {
		r, _ := filepath.Rel(root, path)
		return filepath.ToSlash(r)
	}
	var facts []string
	for _, pkg := range metadata.Packages {
		for _, target := range pkg.Targets {
			facts = append(facts, pkg.Name+" "+target.Kind[0]+" "+target.Name+" "+rel(target.SrcPath))
		}
		for _, d := range pkg.Dependencies {
			fact := pkg.Name + " needs " + d.Name + " at " + rel(d.Path)
			if d.Rename != "" {
				fact += " as " + d.Rename
			}
			if d.Kind != "" {
				fact += " for " + d.Kind
			}
			if d.Optional {
				fact += " optional"
			}
			if cargoDependencyIsConditional(d) {
				fact += " on some platforms"
			}
			facts = append(facts, fact)
		}
	}
	slices.Sort(facts)
	return facts
}

// The expected facts are what cargo 1.97 reports for the same files.
func TestCargoManifestMatchesCargo(t *testing.T) {
	root := t.TempDir()
	writeRustCargoFixture(t, root, map[string]string{
		"Cargo.toml": `
[workspace]
members = ["crates/*"]
exclude = ["crates/left-out"]
[workspace.package]
edition = "2021"
[workspace.dependencies]
core-lib = { path = "crates/core" }
serde = "1"
`,
		"crates/core/Cargo.toml": `
[package]
name = "core-lib"
edition.workspace = true
[lib]
name = "the_core"
[dependencies]
serde.workspace = true
`,
		"crates/core/src/lib.rs":         "",
		"crates/left-out/Cargo.toml":     cargoTestManifest("left-out"),
		"crates/left-out/src/lib.rs":     "",
		"crates/app/build.rs":            "",
		"crates/app/src/main.rs":         "",
		"crates/app/src/bin/extra.rs":    "",
		"crates/app/src/bin/big/main.rs": "",
		"crates/app/tests/it.rs":         "",
		"crates/app/Cargo.toml": `
[package]
name = "app"
edition.workspace = true
[[bin]]
name = "named"
path = "src/main.rs"
[dependencies]
core-lib = { workspace = true, optional = true }
[dev-dependencies]
helper = { path = "../../tool", package = "tool" }
[target.'cfg(unix)'.dependencies]
tool = { path = "../../tool" }
`,
		"tool/Cargo.toml":  "[package]\nname = \"tool\"\nautotests = false\n[[bin]]\nname = \"one\"\npath = \"src/one.rs\"\n",
		"tool/src/lib.rs":  "",
		"tool/src/one.rs":  "",
		"tool/src/main.rs": "", // edition 2015 stops looking once a bin is named
		"tool/tests/it.rs": "",
	})
	want := []string{
		"app bin big crates/app/src/bin/big/main.rs",
		"app bin extra crates/app/src/bin/extra.rs",
		"app bin named crates/app/src/main.rs",
		"app custom-build build-script-build crates/app/build.rs",
		"app needs core-lib at crates/core optional",
		"app needs tool at tool as helper for dev",
		"app needs tool at tool on some platforms",
		"app test it crates/app/tests/it.rs",
		"core-lib lib the_core crates/core/src/lib.rs",
		"tool bin one tool/src/one.rs",
		"tool lib tool tool/src/lib.rs",
	}
	if got := manifestFacts(t, root, "Cargo.toml"); !slices.Equal(got, want) {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	// A member on its own still finds the workspace it inherits from.
	if got := manifestFacts(t, root, "crates/app/Cargo.toml"); !slices.Contains(got, "app needs core-lib at crates/core optional") {
		t.Errorf("got %q", got)
	}
}

// The answer must not depend on whether cargo is installed or how fast it is.
func TestRustGraphDoesNotRunCargo(t *testing.T) {
	root := t.TempDir()
	writeRustCargoFixture(t, root, map[string]string{
		"Cargo.toml":    "[workspace]\nmembers = [\"a\", \"b\"]\n",
		"a/Cargo.toml":  cargoTestManifest("a") + "[dependencies]\nb = { path = \"../b\" }\n",
		"a/src/lib.rs":  "use b::Thing;\n",
		"b/Cargo.toml":  cargoTestManifest("b"),
		"b/src/lib.rs":  "pub struct Thing;\n",
		"bin/cargo":     "#!/bin/sh\ntouch \"" + filepath.ToSlash(root) + "/ran\"\n",
		"bin/cargo.bat": "echo ran > \"" + root + "\\ran\"\r\n",
	})
	if err := os.Chmod(filepath.Join(root, "bin", "cargo"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(root, "bin"))
	fg, err := BuildFileGraphFromAnalyses(context.Background(), root, []FileAnalysis{
		{Path: "a/src/lib.rs", Language: "rust", References: []ImportReference{{Path: "b::Thing", Kind: "rust-path"}}},
		{Path: "b/src/lib.rs", Language: "rust"},
	}, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if got := fg.Importers["b/src/lib.rs"]; !slices.Equal(got, []string{"a/src/lib.rs"}) {
		t.Errorf("importers = %v", got)
	}
	if _, err := os.Stat(filepath.Join(root, "ran")); err == nil {
		t.Error("codemap ran cargo")
	}
}

func TestCargoManifestRejectsWhatItCannotRead(t *testing.T) {
	root := t.TempDir()
	writeRustCargoFixture(t, root, map[string]string{"bad/Cargo.toml": "[package\n", "empty/Cargo.toml": "[profile.dev]\n"})
	for _, name := range []string{"bad", "empty", "missing"} {
		if _, err := loadCargoManifest(context.Background(), filepath.Join(root, name, "Cargo.toml")); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
