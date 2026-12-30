// Package boundaries reads the layers a repository has out of its resolved file
// graph, and checks imports against the rules a repository sets between them.
package boundaries

import (
	"path"
	"sort"
	"strings"

	"codemap/scanner"
)

// Step is one file of an import chain. Line is where it imports the next step;
// 0 means the line is not known, or that this is the last step.
type Step struct {
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
}

// ObservedLayer is a group of source files that share a directory or a
// filename role such as ".client".
type ObservedLayer struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"` // "directory" or "role"
	Patterns []string `json:"paths"`
	Files    int      `json:"files"`
	Example  string   `json:"example"`
}

// Crossing is the imports between two observed layers in one direction. A Go
// import counts once however many files its package has.
type Crossing struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Kind    string `json:"kind"`
	Imports int    `json:"imports"`
	Reverse int    `json:"reverse_imports"`
	// Example is the first import in path order.
	Example Step   `json:"example"`
	Target  string `json:"example_target"`
}

// Observed is what the paths of a repository say about its layers.
type Observed struct {
	Layers      []ObservedLayer `json:"layers"`
	Crossings   []Crossing      `json:"crossings"`
	SourceFiles int             `json:"source_files"`
	TestFiles   int             `json:"test_files"`
}

const (
	kindDirectory = "directory"
	kindRole      = "role"
	// rootLayer holds the source files directly under the repository root.
	rootLayer = "(root)"
	// maxSplits is how many container directories a path may pass through:
	// packages/web/src is two containers and then the layers.
	maxSplits = 2
	// minRoleFiles keeps a one-off dotted name from reading as a convention.
	minRoleFiles = 2
)

// containers are directories that hold layers rather than being one.
var containers = map[string]bool{
	"src": true, "lib": true, "libs": true, "app": true, "apps": true, "packages": true,
	"internal": true, "pkg": true, "crates": true, "services": true, "modules": true, "electron": true,
}

// notRoles are dotted name parts that describe the file, not its layer.
var notRoles = map[string]bool{
	"d": true, "config": true, "test": true, "spec": true, "stories": true, "story": true, "min": true,
	"gen": true, "generated": true, "pb": true, "bundle": true, "mock": true, "fixture": true, "setup": true,
}

// Observe groups the source files by directory and by filename role and counts
// the imports between groups. Test files are left out: they import across
// layers by design.
func Observe(fg *scanner.FileGraph, isTest func(string) bool) Observed {
	observed := Observed{Layers: []ObservedLayer{}, Crossings: []Crossing{}}
	var files []string
	for file := range fg.KnownFiles {
		if !scanner.IsSourceExt(path.Ext(file)) {
			continue
		}
		if isTest(file) {
			observed.TestFiles++
			continue
		}
		files = append(files, file)
	}
	sort.Strings(files)
	observed.SourceFiles = len(files)

	directories, patterns := directoryLayers(files)
	roles, roleCount := map[string]string{}, map[string]int{}
	for _, file := range files {
		if role := fileRole(file); role != "" {
			roles[file] = role
			roleCount[role]++
		}
	}
	for file, role := range roles {
		if roleCount[role] < minRoleFiles {
			delete(roles, file)
		} else {
			patterns[role] = []string{"**/*" + role + ".*"}
		}
	}
	for _, group := range []struct {
		kind string
		of   map[string]string
	}{{kindDirectory, directories}, {kindRole, roles}} {
		observed.Layers = append(observed.Layers, layersOf(files, group.kind, group.of, patterns)...)
		observed.Crossings = append(observed.Crossings, crossingsOf(fg, files, group.kind, group.of)...)
	}
	return observed
}

// fileRole returns ".client" for app/user.client.ts, or "".
func fileRole(file string) string {
	parts := strings.Split(path.Base(file), ".")
	if len(parts) < 3 || parts[0] == "" {
		return ""
	}
	role := parts[len(parts)-2]
	if role == "" || notRoles[strings.ToLower(role)] {
		return ""
	}
	for _, r := range role {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-' {
			return ""
		}
	}
	return "." + role
}

// directoryLayers assigns each file to one directory layer: the top-level
// directory, or a directory below it when the top one only holds others.
func directoryLayers(files []string) (layerOf map[string]string, patterns map[string][]string) {
	layerOf, patterns = map[string]string{}, map[string][]string{}
	total := len(files)
	var split func(dir string, files []string, splits int)
	split = func(dir string, files []string, splits int) {
		prefix := ""
		if dir != "" {
			prefix = dir + "/"
		}
		var direct []string
		children := map[string][]string{}
		for _, file := range files {
			if child, _, nested := strings.Cut(strings.TrimPrefix(file, prefix), "/"); nested {
				children[child] = append(children[child], file)
			} else {
				direct = append(direct, file)
			}
		}
		names := make([]string, 0, len(children))
		for name := range children {
			names = append(names, name)
		}
		sort.Strings(names)
		container := dir == "" || splits < maxSplits && (containers[path.Base(dir)] || len(files)*2 > total)
		switch {
		case container && dir != "" && len(direct) == 0 && len(names) == 1:
			// src/main/java/com/acme: each only leads to the next, so none of
			// them uses up a split.
			split(prefix+names[0], files, splits)
		case container && len(names) > 0:
			next := splits + 1
			if dir == "" {
				next = 0
			}
			for _, name := range names {
				split(prefix+name, children[name], next)
			}
			name := rootLayer
			if dir != "" {
				name = prefix + "*"
			}
			for _, file := range direct {
				layerOf[file] = name
				patterns[name] = []string{prefix + "*"}
			}
		default:
			for _, file := range files {
				layerOf[file] = dir
				patterns[dir] = []string{prefix + "**"}
			}
		}
	}
	split("", files, 0)
	return layerOf, patterns
}

func layersOf(files []string, kind string, of map[string]string, patterns map[string][]string) []ObservedLayer {
	index := map[string]int{}
	var layers []ObservedLayer
	for _, file := range files {
		name, ok := of[file]
		if !ok {
			continue
		}
		i, ok := index[name]
		if !ok {
			i = len(layers)
			index[name] = i
			layers = append(layers, ObservedLayer{Name: name, Kind: kind, Patterns: patterns[name], Example: file})
		}
		layers[i].Files++
	}
	sort.SliceStable(layers, func(i, j int) bool {
		if layers[i].Files != layers[j].Files {
			return layers[i].Files > layers[j].Files
		}
		return layers[i].Name < layers[j].Name
	})
	return layers
}

func crossingsOf(fg *scanner.FileGraph, files []string, kind string, of map[string]string) []Crossing {
	type pair struct{ from, to string }
	found := map[pair]*Crossing{}
	for _, file := range files {
		from, ok := of[file]
		if !ok {
			continue
		}
		var sites map[string]scanner.ImportSite
		seen := map[string]bool{}
		for _, target := range fg.Imports[file] {
			to, ok := of[target]
			unit := Unit(fg, target)
			if !ok || to == from || seen[unit] {
				continue
			}
			seen[unit] = true
			key := pair{from, to}
			if found[key] == nil {
				if sites == nil {
					sites = fg.EdgeSites(file)
				}
				found[key] = &Crossing{From: from, To: to, Kind: kind, Example: Step{file, sites[target].Line}, Target: unit}
			}
			found[key].Imports++
		}
	}
	crossings := make([]Crossing, 0, len(found))
	for key, crossing := range found {
		if back := found[pair{key.to, key.from}]; back != nil {
			crossing.Reverse = back.Imports
		}
		crossings = append(crossings, *crossing)
	}
	sort.Slice(crossings, func(i, j int) bool {
		a, b := crossings[i], crossings[j]
		if a.Imports != b.Imports {
			return a.Imports > b.Imports
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.To < b.To
	})
	return crossings
}

// Unit returns the directory (with a trailing slash) of a multi-file Go package
// for its files, and the file itself for everything else.
func Unit(fg *scanner.FileGraph, file string) string {
	if path.Ext(file) != ".go" {
		return file
	}
	if _, files, ok := fg.GoPackage(file); ok && len(files) > 1 {
		return path.Dir(file) + "/"
	}
	return file
}
