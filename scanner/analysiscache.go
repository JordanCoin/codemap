package scanner

import (
	"bufio"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"codemap/internal/projectpath"
	"codemap/internal/runtimefile"
)

// Running ast-grep is most of the time a large repository takes, and nearly
// every file is as it was at the last command. What a file declares and
// imports depends on its own content alone, so it is kept in the project's
// state directory and only changed files are parsed again.

const (
	analysisCacheFile = "analyses.gob"
	// analysisCacheMinFiles keeps small projects, which parse in well under a
	// second, from leaving state behind.
	analysisCacheMinFiles = 200
	// racyWindow is how recent a change may be to go unrecorded. A second
	// write within the clock's resolution would leave the same stamp.
	racyWindow = 2 * time.Second
)

// fileStamp tells whether a file changed, by what git's index uses.
type fileStamp struct{ Size, Modified, Changed int64 }

type cachedAnalysis struct {
	Stamp       fileStamp
	ImportsOnly bool // a long-line file: functions and types were not read
	Found       bool // ast-grep matched something, so there is an analysis
	Analysis    FileAnalysis
	SwiftDecls  []cachedSwiftDecl
}

type cachedSwiftDecl struct {
	Name, Superclass   string
	Extension, Private bool
	Start, End         int
}

type analysisCache struct {
	Key   string
	Files map[string]cachedAnalysis // root-relative slash path
}

// analysisCacheKey names everything but the file that decides its analysis.
func analysisCacheKey(binary, rules string) string {
	sum := sha256.New()
	_, _ = io.WriteString(sum, binary+"\x00"+rules)
	// Another codemap may read the same match differently, so its own binary
	// counts as much as ast-grep's.
	self, _ := os.Executable()
	for _, path := range []string{binary, self} {
		stamp, _ := stampOf(path)
		_ = gob.NewEncoder(sum).Encode(stamp)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func stampOf(path string) (fileStamp, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{Size: info.Size(), Modified: info.ModTime().UnixNano(), Changed: changeTime(info)}, true
}

// loadAnalysisCache returns the recorded analyses made under key. Anything
// missing, unreadable or made otherwise is an empty cache.
func loadAnalysisCache(root, key string) map[string]cachedAnalysis {
	var cache analysisCache
	if !readCache(root, analysisCacheFile, &cache) || cache.Key != key {
		return nil
	}
	return cache.Files
}

// readCache fills cache from a file in the state directory, and reports
// whether it could.
func readCache(root, name string, cache any) bool {
	dir, err := projectpath.StateDir(root)
	if err != nil {
		return false
	}
	file, err := runtimefile.OpenRead(filepath.Join(dir, name))
	if err != nil {
		return false
	}
	defer file.Close()
	return gob.NewDecoder(bufio.NewReaderSize(file, 1<<20)).Decode(cache) == nil
}

// saveAnalysisCache is best effort: without a state directory every command
// parses every file, as before.
func saveAnalysisCache(root, key string, files map[string]cachedAnalysis) {
	writeCache(root, analysisCacheFile, analysisCache{Key: key, Files: files})
}

func writeCache(root, name string, cache any) {
	dir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return
	}
	_ = runtimefile.WriteAtomicWith(filepath.Join(dir, name), 0o600, func(w io.Writer) error {
		buffered := bufio.NewWriterSize(w, 1<<20)
		if err := gob.NewEncoder(buffered).Encode(cache); err != nil {
			return err
		}
		return buffered.Flush()
	})
}

func toCached(stamp fileStamp, importsOnly bool, analysis *FileAnalysis) cachedAnalysis {
	entry := cachedAnalysis{Stamp: stamp, ImportsOnly: importsOnly}
	if analysis == nil {
		return entry
	}
	entry.Found, entry.Analysis = true, *analysis
	for _, d := range analysis.swiftDecls {
		entry.SwiftDecls = append(entry.SwiftDecls, cachedSwiftDecl{d.name, d.superclass, d.extension, d.private, d.start, d.end})
	}
	return entry
}

// analysis rebuilds what analysesFromMatches returned: gob drops unexported
// fields and turns empty lists into nil ones, which print differently in JSON.
func (c cachedAnalysis) analysis() FileAnalysis {
	a := c.Analysis
	a.Functions, a.Types, a.Imports = dedupe(a.Functions), dedupe(a.Types), dedupe(a.Imports)
	a.References = dedupeImportReferences(a.References)
	for _, d := range c.SwiftDecls {
		a.swiftDecls = append(a.swiftDecls, swiftDecl{d.Name, d.Superclass, d.Extension, d.Private, d.Start, d.End})
	}
	a.ImportSites = slices.Clip(a.ImportSites)
	return a
}
