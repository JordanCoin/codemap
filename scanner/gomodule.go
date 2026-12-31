package scanner

import (
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
)

// goStdModule is the module path of the standard library's own go.mod, whose
// packages are imported with no module prefix at all.
const goStdModule = "std"

// goModule is one go.mod of the project. An empty path marks a go.mod that
// names no module: it still ends the enclosing module.
type goModule struct {
	path string // module path (e.g. "example.com/app")
	dir  string // slash-separated directory relative to the root, "" for the root
}

// importPath names the package in dir, which must belong to the module.
func (m goModule) importPath(dir string) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(dir, m.dir), "/")
	if m.path == goStdModule && rest != "" {
		return rest
	}
	return pathpkg.Join(m.path, rest)
}

// parentDir is the slash-separated parent of dir, "" for a top-level one.
func parentDir(dir string) string {
	if parent := pathpkg.Dir(dir); parent != "." {
		return parent
	}
	return ""
}

func fileDir(file string) string { return parentDir(keyPath(file)) }

// detectGoModules reads the go.mod of the root and of every directory above a
// Go file. It looks on disk rather than in the inventory, which --only and
// --exclude may have stripped of go.mod.
func detectGoModules(root string, files []FileInfo) []goModule {
	seen := map[string]bool{"": true}
	dirs := []string{""}
	for _, file := range files {
		if !strings.HasSuffix(file.Path, ".go") {
			continue
		}
		for dir := fileDir(file.Path); !seen[dir]; dir = parentDir(dir) {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	var modules []goModule
	for _, dir := range dirs {
		if path, ok := readGoModule(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); ok {
			modules = append(modules, goModule{path: path, dir: dir})
		}
	}
	return modules
}

// readGoModule returns the module path a go.mod declares; ok reports whether
// the file could be read at all.
func readGoModule(file string) (path string, ok bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "//")
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "module" {
			return strings.Trim(fields[1], "\"`"), true
		}
	}
	return "", true
}

// goModuleSet answers which module a directory belongs to and which package an
// import names, across every go.mod in the project. Whether a go.work or a
// replace directive joins two modules is not consulted: an import of a module
// that lives in this repository is a dependency on it either way.
type goModuleSet struct {
	byDir  map[string]goModule
	byPath map[string][]goModule
}

func newGoModuleSet(modules []goModule) goModuleSet {
	set := goModuleSet{byDir: make(map[string]goModule, len(modules)), byPath: make(map[string][]goModule, len(modules))}
	for _, module := range modules {
		set.byDir[module.dir] = module
		if module.path != "" {
			set.byPath[module.path] = append(set.byPath[module.path], module)
		}
	}
	return set
}

// owner is the module dir belongs to: the one with the nearest go.mod at or
// above it. ok is false outside every module.
func (s goModuleSet) owner(dir string) (goModule, bool) {
	if len(s.byDir) == 0 {
		return goModule{}, false
	}
	for {
		if module, ok := s.byDir[dir]; ok {
			return module, module.path != ""
		}
		if dir == "" {
			return goModule{}, false
		}
		dir = parentDir(dir)
	}
}

// resolve returns the files of the package imp names, as imported from
// fromFile. As in the go command, the longest module path that has the package
// wins. When two modules share that path the importer's own is meant; from
// outside both, the import could mean either, so it links to each.
func (s goModuleSet) resolve(imp, fromFile string, packageFiles map[string][]string) []string {
	if len(s.byPath) == 0 {
		return nil
	}
	own, _ := s.owner(fileDir(fromFile))
	find := func(modulePath, rest string) []string {
		modules := s.byPath[modulePath]
		if len(modules) > 1 && slices.Contains(modules, own) {
			modules = []goModule{own}
		}
		var found []string
		for _, module := range modules {
			dir := pathpkg.Join(module.dir, rest)
			if owner, ok := s.owner(dir); ok && owner == module {
				if found == nil {
					found = packageFiles[dir]
				} else {
					found = append(slices.Clip(found), packageFiles[dir]...)
				}
			}
		}
		return found
	}
	for modulePath := imp; modulePath != ""; modulePath = parentDir(modulePath) {
		if files := find(modulePath, strings.TrimPrefix(imp[len(modulePath):], "/")); len(files) > 0 {
			return files
		}
		if modulePath == "/" {
			break
		}
	}
	return find(goStdModule, imp)
}

// goOutsideModuleSource reports Go imports that may name a package here but
// come from files under no go.mod, as in a GOPATH checkout or a scan rooted
// inside a module. Nothing says which directory such an import means, so its
// edge is missing.
func goOutsideModuleSource(analyses []FileAnalysis, idx *fileIndex) (ScanSourceOutcome, bool) {
	files, first := 0, ""
	for _, a := range analyses {
		if !strings.HasSuffix(a.Path, ".go") {
			continue
		}
		if _, ok := idx.goModules.owner(fileDir(a.Path)); ok {
			continue
		}
		missing := ""
		for _, imp := range a.Imports {
			imp = strings.Trim(imp, "\"'`")
			if idx.mayNameGoPackage(imp) && len(idx.goModules.resolve(imp, a.Path, idx.goDirs)) == 0 && (missing == "" || imp < missing) {
				missing = imp
			}
		}
		if missing == "" {
			continue
		}
		files++
		if at := keyPath(a.Path) + " -> " + missing; first == "" || at < first {
			first = at
		}
	}
	if files == 0 {
		return ScanSourceOutcome{}, false
	}
	return ScanSourceOutcome{
		Name:      "go-module",
		Status:    ScanSourceMixed,
		Detail:    fmt.Sprintf("Go: imports in files under no go.mod may name packages here and have no edge (files: %d, first: %s): search the package name before treating 0 importers as unused", files, first),
		Languages: []string{"go"},
	}, true
}

// mayNameGoPackage reports whether imp, with some prefix standing for this
// project, names a directory that holds Go files. The root package has no
// directory name to match, so any import of a hosted path may be it.
func (idx *fileIndex) mayNameGoPackage(imp string) bool {
	first, rest, nested := strings.Cut(imp, "/")
	if len(idx.goDirs[""]) > 0 && strings.Contains(first, ".") {
		return true
	}
	for nested {
		if len(idx.goDirs[rest]) > 0 {
			return true
		}
		_, rest, nested = strings.Cut(rest, "/")
	}
	return false
}
