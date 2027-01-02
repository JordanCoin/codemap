package scanner

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"codemap/analysis"
)

// FileInfo represents a single file in the codebase.
type FileInfo struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Ext     string `json:"ext"`
	IsNew   bool   `json:"is_new,omitempty"`
	Added   int    `json:"added,omitempty"`
	Removed int    `json:"removed,omitempty"`
	// RenamedFrom is the path the file had at the diff ref (diff mode only).
	RenamedFrom string `json:"renamed_from,omitempty"`
}

// Project represents the root of the codebase for tree/skyline mode.
type Project struct {
	Root      string       `json:"root"`
	Name      string       `json:"name,omitempty"`       // Display name (overrides filepath.Base(Root))
	RemoteURL string       `json:"remote_url,omitempty"` // Source URL if cloned from remote
	Mode      string       `json:"mode"`
	Animate   bool         `json:"animate"`
	Files     []FileInfo   `json:"files"`
	DiffRef   string       `json:"diff_ref,omitempty"`
	Impact    []ImpactInfo `json:"impact,omitempty"`
	Depth     int          `json:"depth,omitempty"`   // Max tree depth (0 = unlimited)
	Only      []string     `json:"only,omitempty"`    // Extension filter (e.g., ["swift", "go"])
	Exclude   []string     `json:"exclude,omitempty"` // Exclusion patterns (e.g., [".xcassets", "Fonts"])
	// DiffTotals describes the whole diff when Files holds only a shown
	// subset, so a renderer never presents the subset's counts as the total.
	DiffTotals *DiffTotals `json:"diff_totals,omitempty"`
	// Deleted and ChangedNotScanned are changed files that Files cannot hold:
	// gone from disk, or ignored/filtered out of the scan (diff mode only).
	Deleted           []string `json:"deleted,omitempty"`
	ChangedNotScanned []string `json:"changed_not_scanned,omitempty"`
	// CoverageStatus and CoverageNotes qualify Impact (diff mode only).
	CoverageStatus string   `json:"coverage_status,omitempty"`
	CoverageNotes  []string `json:"coverage_notes,omitempty"`
	// ScanBound is set when the walk kept fewer files than matched, so Files
	// is a prefix of the repository, not the repository (#186).
	ScanBound *ScanBound `json:"scan_bound,omitempty"`
	// Tree-only annotations set by the CLI tree path; never serialized. The
	// tree prints a hub legend only when Hubs is non-nil or HubNote is set.
	Hubs          []HubEntry      `json:"-"`
	HubNote       string          `json:"-"` // why Hubs is empty or partial
	UntrackedDirs map[string]bool `json:"-"` // slash paths of wholly untracked dirs
	// LineCounts holds physical line counts per file; HubListMax caps the
	// hub list under the tree (0 = the default of 10).
	LineCounts map[string]int `json:"-"`
	HubListMax int            `json:"-"`
	// DirsOnly drops the header panel and every file listing, leaving the
	// directory lines and the hub trailer (the subagent orientation).
	DirsOnly bool `json:"-"`
}

// ScanBound records a walk that stopped keeping files at Limit.
type ScanBound struct {
	Scanned int `json:"scanned"`
	Total   int `json:"total"`
	Limit   int `json:"limit"`
}

// Note renders the bound as the coverage line every mode prints.
func (b *ScanBound) Note() string {
	if b == nil {
		return ""
	}
	return ScanBoundNote(b.Scanned, b.Total, b.Limit)
}

// DiffTotals are the counts over every changed file, shown or not.
type DiffTotals struct {
	Files   int `json:"files"`
	Added   int `json:"added"`
	Removed int `json:"removed"`
}

// FileAnalysis holds extracted info about a single file for deps mode.
type FileAnalysis struct {
	Path       string            `json:"path"`
	Language   string            `json:"language"`
	Package    string            `json:"-"`
	Functions  []string          `json:"functions"`
	Types      []string          `json:"types,omitempty"`
	Imports    []string          `json:"imports"`
	References []ImportReference `json:"-"`
	// ImportSites says where each spec in Imports is written. Rust, Swift, C#
	// and CUE edges do not come from one spelled import, so they have none.
	ImportSites []ImportSite `json:"-"`
	swiftDecls  []swiftDecl
}

// ImportSite is one import statement as written in a file.
type ImportSite struct {
	Specifier string
	Line      int // 1-based
	// TypeOnly is a TypeScript "import type" or "export type ... from", which
	// the compiler erases: no code from the target runs in the importer.
	TypeOnly bool
}

// ResolvedImport is an ImportSite and the project files it resolved to: none
// for an external package or an import that could not be resolved.
type ResolvedImport struct {
	ImportSite
	Targets []string
}

// ImportReference preserves language-specific import semantics for graph resolution.
type ImportReference struct {
	Path           string
	Kind           string
	Line           int
	ExplicitTarget string
}

// DepsProject is the JSON output for --deps mode.
type DepsProject struct {
	SchemaVersion string              `json:"schema_version"`
	Coverage      analysis.Coverage   `json:"coverage"`
	Root          string              `json:"root"`
	Mode          string              `json:"mode"`
	Files         []FileAnalysis      `json:"files"`
	ExternalDeps  map[string][]string `json:"external_deps"`
	DiffRef       string              `json:"diff_ref,omitempty"`
	// EffectiveFilters are the filters already applied by the caller.
	EffectiveFilters *Filters `json:"-"`
	// Graph is the file graph the caller already built for Root, over at least
	// Files. The renderer builds its own when it is nil.
	Graph *FileGraph `json:"-"`
}

// newDepsProject builds a DepsProject with default coverage derived from the
// analyses and inventory (Rust repos are partial). Production callers pass
// explicit graph-derived coverage via NewDepsProjectWithCoverage; this default
// constructor is kept for the determinism and Rust-coverage tests. It mirrors
// the graph-derived production shape: ast-grep stays authoritative (it did its
// job) and the Rust caveat is carried by a rust-cargo source, never attached
// to ast-grep, so the source list reads as what each tool contributed.
func newDepsProject(root string, files []FileAnalysis, externalDeps map[string][]string, diffRef string, inventory ...[]FileInfo) DepsProject {
	coverage := analysis.Coverage{
		Status:  analysis.CoverageComplete,
		Sources: []analysis.Source{{Name: "ast-grep", Status: analysis.SourceAuthoritative, Languages: astGrepLanguages}},
	}
	addRustCaveat := func() {
		if coverage.Status == analysis.CoveragePartial {
			return
		}
		coverage.Status = analysis.CoveragePartial
		coverage.Sources = append(coverage.Sources, analysis.Source{
			Name: "rust-cargo", Status: analysis.SourceMixed, Detail: rustCoverageNote, Languages: []string{"rust"},
		})
	}
	for _, file := range files {
		if file.Language == "rust" || DetectLanguage(file.Path) == "rust" {
			addRustCaveat()
			break
		}
	}
	if coverage.Status == analysis.CoverageComplete && len(inventory) > 0 {
		for _, file := range inventory[0] {
			if DetectLanguage(file.Path) == "rust" {
				addRustCaveat()
				break
			}
		}
	}
	if len(inventory) > 0 {
		coverage = ApplySymbolLevelImportCoverage(coverage, inventory[0])
	} else {
		analysed := make([]FileInfo, 0, len(files))
		for _, file := range files {
			analysed = append(analysed, FileInfo{Path: file.Path})
		}
		coverage = ApplySymbolLevelImportCoverage(coverage, analysed)
	}
	return NewDepsProjectWithCoverage(root, files, externalDeps, diffRef, coverage)
}

// NewDepsProjectWithCoverage builds a normalized DepsProject with caller-provided
// provenance coverage, so degraded scans stay honest in the output.
func NewDepsProjectWithCoverage(root string, files []FileAnalysis, externalDeps map[string][]string, diffRef string, coverage analysis.Coverage) DepsProject {
	return newDepsProjectWithFilters(root, files, externalDeps, diffRef, coverage, nil)
}

// NewDepsProjectWithCoverageAndFilters preserves the caller's graph filters
// for the text renderer without changing the JSON schema.
func NewDepsProjectWithCoverageAndFilters(root string, files []FileAnalysis, externalDeps map[string][]string, diffRef string, coverage analysis.Coverage, filters Filters) DepsProject {
	copy := Filters{Only: slices.Clone(filters.Only), Exclude: slices.Clone(filters.Exclude)}
	return newDepsProjectWithFilters(root, files, externalDeps, diffRef, coverage, &copy)
}

func newDepsProjectWithFilters(root string, files []FileAnalysis, externalDeps map[string][]string, diffRef string, coverage analysis.Coverage, effectiveFilters *Filters) DepsProject {
	files = slices.Clone(files)
	if files == nil {
		files = []FileAnalysis{}
	}
	for index := range files {
		files[index].Functions = slices.Clone(files[index].Functions)
		if files[index].Functions == nil {
			files[index].Functions = []string{}
		}
		files[index].Types = slices.Clone(files[index].Types)
		files[index].Imports = slices.Clone(files[index].Imports)
		if files[index].Imports == nil {
			files[index].Imports = []string{}
		}
		slices.Sort(files[index].Functions)
		slices.Sort(files[index].Types)
		slices.Sort(files[index].Imports)
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Path != files[j].Path {
			return files[i].Path < files[j].Path
		}
		if files[i].Language != files[j].Language {
			return files[i].Language < files[j].Language
		}
		if order := slices.Compare(files[i].Functions, files[j].Functions); order != 0 {
			return order < 0
		}
		return slices.Compare(files[i].Imports, files[j].Imports) < 0
	})
	deps := make(map[string][]string, len(externalDeps))
	for language, values := range externalDeps {
		deps[language] = slices.Clone(values)
		if deps[language] == nil {
			deps[language] = []string{}
		}
		slices.Sort(deps[language])
	}
	return DepsProject{
		SchemaVersion: analysis.SchemaVersion,
		Coverage:      analysis.NormalizeCoverage(coverage),
		Root:          root, Mode: "deps", Files: files, ExternalDeps: deps, DiffRef: diffRef,
		EffectiveFilters: effectiveFilters,
	}
}

// ImportersReport is the JSON output for --importers mode.
type ImportersReport struct {
	Root          string   `json:"root"`
	Mode          string   `json:"mode"`
	File          string   `json:"file"`
	Importers     []string `json:"importers"`
	Imports       []string `json:"imports,omitempty"`
	HubImports    []string `json:"hub_imports,omitempty"`
	ImporterCount int      `json:"importer_count"`
	IsHub         bool     `json:"is_hub"`
	// Package is the Go import path of the package File belongs to, set only
	// when the graph resolved File's language at package granularity (Go with
	// a go.mod). Importers of a Go file are the files that import its package,
	// so PackageSiblings — the other non-test files in that package — is the
	// set a reader must check by hand: same-package references are not edges.
	Package         string `json:"package,omitempty"`
	PackageSiblings int    `json:"package_siblings,omitempty"`
	// NotIndexed is true when the queried file was never part of the scanned
	// file set at all — e.g. it lives under a hidden or excluded directory,
	// or the path doesn't exist — as opposed to being scanned and genuinely
	// having zero importers. A zero-importer answer for an unindexed file is
	// a coverage gap, not a confirmed negative, so callers should check this
	// before treating an empty Importers list as meaningful. It defaults to
	// false (assume indexed) so any report built without this field in mind —
	// including plenty of existing callers and tests — keeps meaning what it
	// always meant.
	NotIndexed     bool     `json:"not_indexed,omitempty"`
	CoverageStatus string   `json:"coverage_status"`
	CoverageNotes  []string `json:"coverage_notes,omitempty"`
}

// extToLang maps file extensions to language names
var extToLang = map[string]string{
	".go":    "go",
	".py":    "python",
	".js":    "javascript",
	".jsx":   "javascript",
	".mjs":   "javascript",
	".cjs":   "javascript",
	".ts":    "typescript",
	".tsx":   "typescript",
	".mts":   "typescript",
	".cts":   "typescript",
	".rs":    "rust",
	".rb":    "ruby",
	".c":     "c",
	".h":     "c",
	".cpp":   "cpp",
	".hpp":   "cpp",
	".cc":    "cpp",
	".java":  "java",
	".swift": "swift",
	".dart":  "dart",
	".sh":    "bash",
	".bash":  "bash",
	".bats":  "bash",
	".kt":    "kotlin",
	".kts":   "kotlin",
	".cs":    "csharp",
	".php":   "php",
	".lua":   "lua",
	".scala": "scala",
	".sc":    "scala",
	".ex":    "elixir",
	".exs":   "elixir",
	".sol":   "solidity",
	".cue":   "cue",
}

// astGrepLanguages are the languages the embedded sg-rules cover: every
// scanner language except CUE, which has its own lexical scanner (cue.go).
// Coverage sources produced by ast-grep carry this list so a CUE query does
// not inherit an ast-grep caveat (#111).
var astGrepLanguages = func() []string {
	seen := map[string]bool{"cue": true}
	var languages []string
	for _, language := range extToLang {
		if !seen[language] {
			seen[language] = true
			languages = append(languages, language)
		}
	}
	sort.Strings(languages)
	return languages
}()

// languagesForDisplay inverts LangDisplay for coverage sources keyed by a
// display name; an unknown display leaves the source untagged (applies to
// every file).
func languagesForDisplay(display string) []string {
	for language, name := range LangDisplay {
		if name == display {
			return []string{language}
		}
	}
	return nil
}

// DetectLanguage returns the language name for a file path
func DetectLanguage(filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	return extToLang[ext]
}

// IsSourceExt returns true if the extension (with leading dot) is a recognized source file.
func IsSourceExt(ext string) bool {
	_, ok := extToLang[strings.ToLower(ext)]
	return ok
}

// SourceExtensions returns all recognized source file extensions (with leading dot),
// sorted for deterministic output.
func SourceExtensions() []string {
	exts := make([]string, 0, len(extToLang))
	for ext := range extToLang {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	return exts
}

// PromptExtensions returns extension strings without the leading dot,
// suitable for regex-based file mention extraction from prompts.
// Sorted for deterministic output.
func PromptExtensions() []string {
	seen := make(map[string]bool)
	var exts []string
	for ext := range extToLang {
		bare := strings.TrimPrefix(ext, ".")
		if !seen[bare] {
			seen[bare] = true
			exts = append(exts, bare)
		}
	}
	sort.Strings(exts)
	return exts
}

var resolverExtensions = buildResolverExtensions()

// ResolverExtensions returns an isolated copy of the ordered extensions used
// for import path resolution.
func ResolverExtensions() []string {
	return slices.Clone(resolverExtensions)
}

// explicitOnlyExtensions resolve only when the specifier names them: Node never
// appends .mjs/.cjs to an extensionless path, nor TypeScript .mts/.cts.
var explicitOnlyExtensions = map[string]bool{".mjs": true, ".cjs": true, ".mts": true, ".cts": true}

func buildResolverExtensions() []string {
	var exts []string
	for ext := range extToLang {
		if !explicitOnlyExtensions[ext] {
			exts = append(exts, ext)
		}
	}
	// Sort by length descending, then alphabetically for stability
	sort.Slice(exts, func(i, j int) bool {
		if len(exts[i]) != len(exts[j]) {
			return len(exts[i]) > len(exts[j])
		}
		return exts[i] < exts[j]
	})
	// Index-file patterns for module resolution
	exts = append(exts, "/index.js", "/index.ts", "/index.tsx", "/__init__.py", "/mod.rs", "/init.lua")
	// Empty string last — bare path match as final fallback
	exts = append(exts, "")
	return exts
}

var resolverLanguageFamilies = map[string]string{
	"javascript": "js",
	"typescript": "js",
	"c":          "c-cpp",
	"cpp":        "c-cpp",
	"java":       "jvm",
	"kotlin":     "jvm",
	"scala":      "jvm",
	"python":     "python",
	"csharp":     "csharp",
	"go":         "go",
	"rust":       "rust",
	"swift":      "swift",
	"dart":       "dart",
	"ruby":       "ruby",
	"php":        "php",
	"lua":        "lua",
	"elixir":     "elixir",
	"solidity":   "solidity",
	"bash":       "bash",
	"cue":        "cue",
}

// languagesCompatible reports whether an import may resolve across the two
// source languages. Unknown languages are deliberately incompatible.
func languagesCompatible(importer, candidate string) bool {
	importerFamily, importerKnown := resolverLanguageFamilies[importer]
	candidateFamily, candidateKnown := resolverLanguageFamilies[candidate]
	return importerKnown && candidateKnown && importerFamily == candidateFamily
}

// LangDisplay maps internal language names to display names
var LangDisplay = map[string]string{
	"go":         "Go",
	"python":     "Python",
	"javascript": "JavaScript",
	"typescript": "TypeScript",
	"rust":       "Rust",
	"ruby":       "Ruby",
	"c":          "C",
	"cpp":        "C++",
	"java":       "Java",
	"swift":      "Swift",
	"dart":       "Dart",
	"bash":       "Bash",
	"kotlin":     "Kotlin",
	"csharp":     "C#",
	"php":        "PHP",
	"lua":        "Lua",
	"scala":      "Scala",
	"elixir":     "Elixir",
	"solidity":   "Solidity",
	"cue":        "CUE",
}

// dedupe removes duplicate strings from a slice
// keyPath is the one spelling of a project-relative path that the file
// graph, the file index, and every resolver agree on: cleaned and
// forward-slashed. filepath.Clean, Join and Dir emit the native separator,
// so on Windows a key built by one of them never matched an import written
// with "/" and every file reported no importers. Normalise at the boundary,
// on both the stored key and the probe, and the rest of the code can keep
// using filepath for filesystem access.
func keyPath(p string) string {
	if p == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(p))
}

// slashPaths returns keyPath applied to every element.
func slashPaths(items []string) []string {
	if len(items) == 0 {
		return items
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = keyPath(item)
	}
	return out
}

func dedupe(items []string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0, len(items))
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}
	return result
}
