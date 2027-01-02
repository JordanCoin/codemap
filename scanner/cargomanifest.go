package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// codemap reads Cargo.toml itself. `cargo metadata` gave another answer when
// cargo was missing, when its toolchain was not installed, and when a cold
// start took longer than codemap would wait, so one commit had several sets of
// importers.

// maxCargoManifestBytes bounds one manifest. Real ones are a few kilobytes.
const maxCargoManifestBytes = 4 << 20

type cargoTargetToml struct {
	Name string `toml:"name"`
	Path string `toml:"path"`
}

// cargoDependencyTables are the three kinds of dependencies, each name -> a
// version string or a table. Cargo still accepts the underscore spellings.
type cargoDependencyTables struct {
	Normal   map[string]any `toml:"dependencies"`
	Dev      map[string]any `toml:"dev-dependencies"`
	DevOld   map[string]any `toml:"dev_dependencies"`
	Build    map[string]any `toml:"build-dependencies"`
	BuildOld map[string]any `toml:"build_dependencies"`
}

type cargoToml struct {
	Package *struct {
		Name         string `toml:"name"`
		Edition      any    `toml:"edition"` // a string, or {workspace = true}
		Workspace    string `toml:"workspace"`
		Build        any    `toml:"build"` // a path, false, or a list of paths
		Autolib      *bool  `toml:"autolib"`
		Autobins     *bool  `toml:"autobins"`
		Autoexamples *bool  `toml:"autoexamples"`
		Autotests    *bool  `toml:"autotests"`
		Autobenches  *bool  `toml:"autobenches"`
	} `toml:"package"`
	Lib     *cargoTargetToml  `toml:"lib"`
	Bin     []cargoTargetToml `toml:"bin"`
	Example []cargoTargetToml `toml:"example"`
	Test    []cargoTargetToml `toml:"test"`
	Bench   []cargoTargetToml `toml:"bench"`
	cargoDependencyTables
	Target    map[string]cargoDependencyTables `toml:"target"`
	Workspace *struct {
		Members      []string       `toml:"members"`
		Exclude      []string       `toml:"exclude"`
		Dependencies map[string]any `toml:"dependencies"`
		Package      struct {
			Edition any `toml:"edition"`
		} `toml:"package"`
	} `toml:"workspace"`
}

// cargoManifestReader reads manifests for one command, each file once.
type cargoManifestReader struct {
	manifests map[string]*cargoToml // by absolute path, nil when there is none
}

// loadCargoManifest answers what `cargo metadata --no-deps` does for
// manifestPath: the package it describes and, for a workspace, its members.
func loadCargoManifest(ctx context.Context, manifestPath string) ([]byte, error) {
	r := cargoManifestReader{manifests: map[string]*cargoToml{}}
	manifestPath = filepath.Clean(manifestPath)
	manifest, err := r.read(manifestPath)
	if err != nil {
		return nil, err
	}
	var metadata cargoMetadata
	seen := map[string]bool{}
	queue := []string{manifestPath}
	if manifest.Workspace != nil {
		for _, name := range manifest.Workspace.Exclude {
			seen[filepath.Join(filepath.Dir(manifestPath), filepath.FromSlash(name), "Cargo.toml")] = true
		}
		queue = append(queue, cargoWorkspaceMembers(filepath.Dir(manifestPath), manifest)...)
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := queue[0]
		queue = queue[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		member, err := r.read(path)
		if err != nil || member.Package == nil || member.Package.Name == "" {
			continue // one unreadable member costs itself, not the workspace
		}
		pkg := r.describe(path, member)
		metadata.Packages = append(metadata.Packages, pkg)
		if manifest.Workspace == nil {
			continue
		}
		// A path dependency inside the workspace is a member without being named.
		for _, dependency := range pkg.Dependencies {
			if pathWithin(dependency.Path, filepath.Dir(manifestPath)) {
				queue = append(queue, filepath.Join(dependency.Path, "Cargo.toml"))
			}
		}
	}
	if len(metadata.Packages) == 0 {
		return nil, fmt.Errorf("%s describes no package", manifestPath)
	}
	return json.Marshal(metadata)
}

func (r cargoManifestReader) read(path string) (*cargoToml, error) {
	if manifest, ok := r.manifests[path]; ok {
		if manifest == nil {
			return nil, os.ErrNotExist
		}
		return manifest, nil
	}
	r.manifests[path] = nil
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(err, fmt.Errorf("%s is not a regular file", path))
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCargoManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCargoManifestBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxCargoManifestBytes)
	}
	var manifest cargoToml
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	r.manifests[path] = &manifest
	return &manifest, nil
}

// cargoWorkspaceMembers lists the manifests the members patterns name.
func cargoWorkspaceMembers(dir string, manifest *cargoToml) []string {
	var members []string
	for _, pattern := range manifest.Workspace.Members {
		matches, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pattern)))
		for _, match := range matches {
			members = append(members, filepath.Join(match, "Cargo.toml"))
		}
	}
	sort.Strings(members)
	return members
}

// workspaceOf returns the workspace a package belongs to and its directory.
func (r cargoManifestReader) workspaceOf(path string, manifest *cargoToml) (string, *cargoToml) {
	dir := filepath.Dir(path)
	if manifest.Workspace != nil {
		return dir, manifest
	}
	if manifest.Package.Workspace != "" {
		root := filepath.Join(dir, filepath.FromSlash(manifest.Package.Workspace))
		if found, err := r.read(filepath.Join(root, "Cargo.toml")); err == nil && found.Workspace != nil {
			return root, found
		}
		return "", nil
	}
	for parent := filepath.Dir(dir); parent != dir; dir, parent = parent, filepath.Dir(parent) {
		if found, err := r.read(filepath.Join(parent, "Cargo.toml")); err == nil && found.Workspace != nil {
			return parent, found
		}
	}
	return "", nil
}

func (r cargoManifestReader) describe(path string, manifest *cargoToml) cargoMetadataPackage {
	dir := filepath.Dir(path)
	pkg := cargoMetadataPackage{Name: manifest.Package.Name, ManifestPath: path}
	workspaceDir, workspace := r.workspaceOf(path, manifest)

	edition, _ := manifest.Package.Edition.(string)
	if table, ok := manifest.Package.Edition.(map[string]any); ok && table["workspace"] == true && workspace != nil {
		edition, _ = workspace.Workspace.Package.Edition.(string)
	}
	pkg.Targets = cargoTargets(dir, manifest, edition == "" || edition == "2015")

	pkg.Dependencies = cargoDependencies(dir, manifest.cargoDependencyTables, nil, workspaceDir, workspace)
	conditions := make([]string, 0, len(manifest.Target))
	for condition := range manifest.Target {
		conditions = append(conditions, condition)
	}
	sort.Strings(conditions)
	for _, condition := range conditions {
		target, _ := json.Marshal(condition)
		pkg.Dependencies = append(pkg.Dependencies, cargoDependencies(dir, manifest.Target[condition], target, workspaceDir, workspace)...)
	}
	return pkg
}

// cargoDependencies returns the dependencies that have a path: the others are
// not in the repository.
func cargoDependencies(dir string, tables cargoDependencyTables, target json.RawMessage, workspaceDir string, workspace *cargoToml) []cargoMetadataDependency {
	var out []cargoMetadataDependency
	for _, group := range []struct {
		kind  string
		table map[string]any
	}{{"", tables.Normal}, {"dev", tables.Dev}, {"dev", tables.DevOld}, {"build", tables.Build}, {"build", tables.BuildOld}} {
		for key, value := range group.table {
			spec, ok := value.(map[string]any)
			if !ok {
				continue
			}
			optional, _ := spec["optional"].(bool)
			base := dir
			if spec["workspace"] == true {
				if workspace == nil {
					continue
				}
				if spec, ok = workspace.Workspace.Dependencies[key].(map[string]any); !ok {
					continue
				}
				base = workspaceDir
			}
			path, _ := spec["path"].(string)
			if path == "" {
				continue
			}
			if !filepath.IsAbs(filepath.FromSlash(path)) {
				path = filepath.Join(base, filepath.FromSlash(path))
			}
			dependency := cargoMetadataDependency{Name: key, Path: path, Kind: group.kind, Optional: optional, Target: target}
			if name, _ := spec["package"].(string); name != "" && name != key {
				dependency.Name, dependency.Rename = name, key
			}
			out = append(out, dependency)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Rename < out[j].Rename
	})
	return out
}

// cargoTargets follows Cargo's target auto-discovery: what the manifest names,
// and the files in the conventional places. Edition 2015 stops looking for a
// kind once the manifest names one of it.
func cargoTargets(dir string, manifest *cargoToml, edition2015 bool) []cargoMetadataTarget {
	pkg := manifest.Package
	var targets []cargoMetadataTarget
	add := func(name, kind, path string) {
		targets = append(targets, cargoMetadataTarget{Name: name, Kind: []string{kind}, SrcPath: filepath.Join(dir, filepath.FromSlash(path))})
	}
	exists := func(path string) bool {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(path)))
		return err == nil && info.Mode().IsRegular()
	}

	if manifest.Lib != nil || (pkg.Autolib == nil || *pkg.Autolib) && exists("src/lib.rs") {
		lib := cargoTargetToml{}
		if manifest.Lib != nil {
			lib = *manifest.Lib
		}
		if lib.Name == "" {
			lib.Name = normalizeRustCrateID(pkg.Name)
		}
		if lib.Path == "" {
			lib.Path = "src/lib.rs"
			if old := "src/" + lib.Name + ".rs"; edition2015 && !exists(lib.Path) && exists(old) {
				lib.Path = old
			}
		}
		add(lib.Name, rustTargetLib, lib.Path)
	}

	for _, group := range []struct {
		kind, dir string
		named     []cargoTargetToml
		auto      *bool
	}{
		{rustTargetBin, "src/bin", manifest.Bin, pkg.Autobins},
		{rustTargetExample, "examples", manifest.Example, pkg.Autoexamples},
		{rustTargetTest, "tests", manifest.Test, pkg.Autotests},
		{rustTargetBench, "benches", manifest.Bench, pkg.Autobenches},
	} {
		found := conventionalTargets(dir, group.dir)
		if group.kind == rustTargetBin && exists("src/main.rs") {
			found = append(found, cargoTargetToml{Name: pkg.Name, Path: "src/main.rs"})
		}
		taken := map[string]bool{}
		for _, target := range group.named {
			if target.Path == "" {
				if i := slices.IndexFunc(found, func(f cargoTargetToml) bool { return f.Name == target.Name }); i >= 0 {
					target.Path = found[i].Path
				} else if group.kind == rustTargetBin && exists("src/main.rs") {
					target.Path = "src/main.rs"
				} else {
					continue
				}
			}
			taken[target.Name], taken[filepath.ToSlash(filepath.Clean(target.Path))] = true, true
			add(target.Name, group.kind, target.Path)
		}
		if group.auto != nil && !*group.auto || group.auto == nil && edition2015 && len(group.named) > 0 {
			continue
		}
		for _, target := range found {
			if !taken[target.Name] && !taken[target.Path] {
				add(target.Name, group.kind, target.Path)
			}
		}
	}

	switch build := pkg.Build.(type) {
	case nil:
		if exists("build.rs") {
			add("build-script-build", rustTargetCustomBuild, "build.rs")
		}
	case bool:
		if build {
			add("build-script-build", rustTargetCustomBuild, "build.rs")
		}
	case string:
		add("build-script-"+strings.TrimSuffix(filepath.Base(build), ".rs"), rustTargetCustomBuild, build)
	case []any:
		for _, script := range build {
			if path, ok := script.(string); ok {
				add("build-script-"+strings.TrimSuffix(filepath.Base(path), ".rs"), rustTargetCustomBuild, path)
			}
		}
	}
	return targets
}

// conventionalTargets finds NAME.rs and NAME/main.rs in dir/sub.
func conventionalTargets(dir, sub string) []cargoTargetToml {
	entries, _ := os.ReadDir(filepath.Join(dir, filepath.FromSlash(sub)))
	var found []cargoTargetToml
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if stem, ok := strings.CutSuffix(name, ".rs"); ok && !entry.IsDir() {
			found = append(found, cargoTargetToml{Name: stem, Path: sub + "/" + name})
			continue
		}
		path := sub + "/" + name + "/main.rs"
		if info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(path))); entry.IsDir() && err == nil && info.Mode().IsRegular() {
			found = append(found, cargoTargetToml{Name: name, Path: path})
		}
	}
	return found
}
