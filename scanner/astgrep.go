package scanner

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"codemap/analysis"
)

//go:embed sg-rules/*.yml
var sgRules embed.FS

var (
	astGrepScanTimeout  = 30 * time.Second
	astGrepProbeTimeout = 2 * time.Second
)

var ErrAstGrepNotFound = errors.New("ast-grep not found (checked bundled tools and PATH)")

// ScanMatch represents a match from sg scan JSON output
type ScanMatch struct {
	File   string `json:"file"`
	RuleID string `json:"ruleId"`
	Range  struct {
		Start struct {
			Line   int `json:"line"`
			Column int `json:"column"`
		} `json:"start"`
		ByteOffset struct {
			Start int `json:"start"`
			End   int `json:"end"`
		} `json:"byteOffset"`
	} `json:"range"`
	Text          string `json:"text"`
	MetaVariables struct {
		Single map[string]struct {
			Text string `json:"text"`
		} `json:"single"`
	} `json:"metaVariables"`
}

// AstGrepScanner uses ast-grep with YAML rules for code analysis
type AstGrepScanner struct {
	rulesDir    string
	inlineRules string
	binary      string // "sg" or "ast-grep", whichever is available

	mu           sync.Mutex
	shimRulesDir string // materialized rules for cmd.exe shims, cleaned up in Close
}

// NewAstGrepScanner creates a scanner using the embedded rules.
func NewAstGrepScanner() (*AstGrepScanner, error) {
	// Find ast-grep binary (installed as "sg" via brew, "ast-grep" via cargo/pipx)
	binary := findAstGrepBinary()

	entries, err := sgRules.ReadDir("sg-rules")
	if err != nil {
		return nil, err
	}

	var rules []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".yml") || entry.Name() == "sgconfig.yml" {
			continue
		}
		content, err := sgRules.ReadFile("sg-rules/" + entry.Name())
		if err != nil {
			continue
		}
		rules = append(rules, string(content))
	}

	return &AstGrepScanner{inlineRules: strings.Join(rules, "\n---\n"), binary: binary}, nil
}

// extractJSONArray finds and extracts a JSON array from output that may have garbage before it
// This handles ast-grep 0.40.2 which had a debug println! bug
func extractJSONArray(data []byte) []byte {
	// Find the first '[' which starts the JSON array
	idx := strings.Index(string(data), "[")
	if idx == -1 {
		return nil
	}
	return data[idx:]
}

// astGrepCommand builds the exec.Cmd for an ast-grep binary path. Windows
// cmd/bat shims (created by `npm install -g @ast-grep/cli`) cannot be
// executed by CreateProcess directly, so they are wrapped in cmd.exe /c.
// cmd.exe parses every argument it carries, so scan paths taken from the
// repository must never ride on that line (see scanDirectory).
func astGrepCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	if isWindowsCmdShim(path) {
		wrapped := append([]string{"/c", path}, args...)
		return execCommandContext(ctx, "cmd.exe", wrapped...)
	}
	return execCommandContext(ctx, path, args...)
}

// Test seams: tests record argv and exercise the Windows shim path anywhere.
var (
	execCommandContext = exec.CommandContext
	goos               = runtime.GOOS
)

func isAstGrepBinary(path string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), astGrepProbeTimeout)
	defer cancel()

	out, err := astGrepCommand(ctx, path, "--version").CombinedOutput()
	if err != nil && len(out) == 0 && ctx.Err() != nil {
		// A probe cut off by a loaded machine says nothing about identity, and
		// only "sg" is ambiguous. Trust the ast-grep name; the scan has its own
		// timeout and reports a hung binary as that, not as "not found".
		info, statErr := os.Stat(path)
		base := strings.ToLower(filepath.Base(path))
		return statErr == nil && !info.IsDir() && strings.TrimSuffix(base, filepath.Ext(base)) == "ast-grep"
	}
	if err != nil && len(out) == 0 {
		return false
	}

	return strings.Contains(strings.ToLower(string(out)), "ast-grep")
}

// isWindowsCmdShim reports whether path is a Windows cmd/bat script that must
// run through cmd.exe and cannot reliably carry long multi-line arguments
// such as --inline-rules.
func isWindowsCmdShim(path string) bool {
	if goos != "windows" {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cmd", ".bat":
		return true
	}
	return false
}

// resolveCmdShimTarget finds the native ast-grep an npm cmd shim launches:
// the quoted %dp0% path in the shim, or the platform package's executable
// under the shim's node_modules. It returns "" when neither is a working
// ast-grep, and the caller keeps scan paths off the cmd.exe line.
func resolveCmdShimTarget(shim string) string {
	dir := filepath.Dir(shim)
	var candidates []string
	if data, err := os.ReadFile(shim); err == nil {
		for _, m := range cmdShimTargetPattern.FindAllStringSubmatch(string(data), -1) {
			target := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(m[1], `\`, "/")))
			candidates = append(candidates, target, target+".exe")
		}
	}
	for _, pattern := range []string{
		filepath.Join(dir, "node_modules", "@ast-grep", "cli-*", "*.exe"),
		filepath.Join(dir, "node_modules", "@ast-grep", "cli", "node_modules", "@ast-grep", "cli-*", "*.exe"),
	} {
		matches, _ := filepath.Glob(pattern)
		candidates = append(candidates, matches...)
	}
	for _, candidate := range candidates {
		switch strings.ToLower(filepath.Ext(candidate)) {
		case ".cmd", ".bat", ".js", ".ps1":
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && isAstGrepBinary(candidate) {
			return candidate
		}
	}
	return ""
}

// cmdShimTargetPattern captures the shim-relative path in npm cmd-shim's
// `"%dp0%\node_modules\..."` (or older `"%~dp0\..."`) launch line.
var cmdShimTargetPattern = regexp.MustCompile(`"%~?dp0%?\\?([^"%]+)"`)

// cmdMetachars are the characters cmd.exe interprets on a command line.
const cmdMetachars = "&|<>^%()!\""

// ensureShimRules materializes the embedded rules into a temp directory once
// so the scan can pass a short --config path instead of the multi-line
// --inline-rules string, which cmd.exe shims mangle. The directory is
// removed by Close.
func (s *AstGrepScanner) ensureShimRules() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.shimRulesDir != "" {
		return s.shimRulesDir, nil
	}

	dir, err := os.MkdirTemp("", "codemap-sg-rules-")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o755); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	// ast-grep does not load rules from the directory that contains
	// sgconfig.yml itself (ruleDirs: ["."] is a no-op), so rules are
	// materialized into a "rules" subdirectory next to a generated config.
	err = fs.WalkDir(sgRules, "sg-rules", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		base := filepath.Base(p)
		if !strings.HasSuffix(base, ".yml") || base == "sgconfig.yml" {
			return nil
		}
		content, readErr := sgRules.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		return os.WriteFile(filepath.Join(dir, "rules", base), content, 0o644)
	})
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	sgconfig := "ruleDirs:\n  - rules\n"
	if err := os.WriteFile(filepath.Join(dir, "sgconfig.yml"), []byte(sgconfig), 0o644); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	s.shimRulesDir = dir
	return dir, nil
}

func bundledAstGrepNames() []string {
	if runtime.GOOS == "windows" {
		return []string{"ast-grep.exe", "sg.exe"}
	}
	return []string{"ast-grep", "sg"}
}

func bundledAstGrepCandidates(executablePath string) []string {
	if executablePath == "" {
		return nil
	}

	seen := map[string]bool{}
	dirs := make([]string, 0, 2)
	addDir := func(dir string) {
		if dir == "" {
			return
		}
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}

	addDir(filepath.Dir(executablePath))
	if resolved, err := filepath.EvalSymlinks(executablePath); err == nil {
		addDir(filepath.Dir(resolved))
	}

	var candidates []string
	for _, dir := range dirs {
		for _, name := range bundledAstGrepNames() {
			candidates = append(candidates, filepath.Join(dir, name))
		}
	}
	return candidates
}

func findBundledAstGrepBinary() string {
	executablePath, err := os.Executable()
	if err != nil {
		return ""
	}

	for _, candidate := range bundledAstGrepCandidates(executablePath) {
		if isAstGrepBinary(candidate) {
			return candidate
		}
	}
	return ""
}

// findAstGrepBinary checks for "ast-grep" first, then "sg".
// Linux commonly ships a non-ast-grep "sg" binary, so candidates must
// identify themselves as ast-grep before we accept them.
func findAstGrepBinary() string {
	if bundled := findBundledAstGrepBinary(); bundled != "" {
		return bundled
	}

	for _, candidate := range []string{"ast-grep", "sg"} {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		if isAstGrepBinary(path) {
			return path
		}
	}
	return ""
}

// Close cleans up temp rules directory
func (s *AstGrepScanner) Close() {
	if s.rulesDir != "" {
		os.RemoveAll(s.rulesDir)
	}
	if s.shimRulesDir != "" {
		os.RemoveAll(s.shimRulesDir)
	}
}

// Available checks if ast-grep CLI is available (as "sg" or "ast-grep")
func (s *AstGrepScanner) Available() bool {
	return s.binary != ""
}

// findNestedGitRepos returns the root-relative paths of every repository
// nested under root (linked worktrees, plain clones, submodules), at any
// depth, so the Go fallback excludes exactly what the file walker skips.
// See NestedGitRepos.
func findNestedGitRepos(root string) []string {
	return NestedGitRepos(root)
}

// astGrepMaxLineBytes marks a long-line file. ast-grep's JSON repeats every
// source line a match spans, so each function match on a 600 KB bundle line
// copies the line: claude-mem's bundles turned a 5 s scan into 5.6 GB of JSON
// and a 30 s timeout (#269). Such a file is scanned alone with the import
// rules only, which keeps its edges at a few MB of output.
const astGrepMaxLineBytes = 16 << 10

// ImportsOnlyScan reports whether file is a long-line file, whose functions
// and types the scan does not list.
func ImportsOnlyScan(root string, file FileInfo) bool {
	return file.Size > astGrepMaxLineBytes && hasLineLongerThan(filepath.Join(root, file.Path), astGrepMaxLineBytes)
}

// astGrepBatchArgBytes bounds the file paths one ast-grep invocation takes:
// well under ARG_MAX (1 MiB on macOS, more on Linux), and on Windows under
// the 32 KiB command line the inline rules share.
var astGrepBatchArgBytes = func() int {
	if runtime.GOOS == "windows" {
		return 16 << 10
	}
	return 128 << 10
}()

// astGrepParallelism bounds concurrent ast-grep runs; each is multi-threaded.
var astGrepParallelism = min(4, runtime.NumCPU())

// ScanDirectory analyzes all files in a directory while honoring caller
// cancellation and recording ast-grep provenance. Files are scanned in
// batches, each with its own astGrepScanTimeout, so the budget grows with the
// file count and a slow batch costs only its own files: the outcome stays
// usable, marked mixed, with a detail naming what was not scanned. A scan in
// which every batch failed fails closed to an empty outcome whose Sources
// record the degraded status; an unavailable scanner (ast-grep not installed)
// still returns an error.
func (s *AstGrepScanner) ScanDirectory(parent context.Context, root string) (ScanOutcome, error) {
	scan, err := s.scanDirectory(parent, root)
	if err != nil {
		var incomplete *IncompleteScanError
		if errors.As(err, &incomplete) && incomplete.Outcome.Status != ScanSourceUnavailable {
			return ScanOutcome{
				Analyses: nil,
				Sources:  []analysis.Source{incomplete.Outcome},
			}, nil
		}
		return ScanOutcome{}, err
	}
	// ast-grep extraction is authoritative regardless of language: it scanned
	// the files and reported every reference it found. The Rust caveat
	// (macro-generated, string-routed, and #[path] edges) is a *resolution*
	// gap owned by rust-cargo, which the file graph records separately; labeling
	// ast-grep mixed here would degrade a Go+Rust monorepo's Go analysis and
	// duplicate the same caveat on two sources.
	source := analysis.Source{Name: "ast-grep", Status: analysis.SourceAuthoritative, Languages: astGrepLanguages, Detail: strings.Join(scan.notes, "; ")}
	if scan.partial {
		source.Status = analysis.SourceMixed
	}
	return ScanOutcome{Analyses: scan.analyses, Sources: []analysis.Source{source}}, nil
}

type astGrepScan struct {
	analyses []FileAnalysis
	notes    []string
	partial  bool // a batch timed out or failed, so some files were never scanned
}

// scanDirectory analyzes all files in a directory while honoring caller cancellation.
func (s *AstGrepScanner) scanDirectory(parent context.Context, root string) (astGrepScan, error) {
	if err := parent.Err(); err != nil {
		return astGrepScan{}, err
	}
	if !s.Available() {
		return astGrepScan{}, newIncompleteScanError("ast-grep", ScanSourceUnavailable, ErrAstGrepNotFound.Error(), ErrAstGrepNotFound)
	}

	inlineRules := s.inlineRules
	if inlineRules == "" && s.rulesDir != "" {
		// Preserve support for manually constructed scanners backed by a rule directory.
		var rules []string
		entries, _ := os.ReadDir(s.rulesDir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".yml") && e.Name() != "sgconfig.yml" {
				content, err := os.ReadFile(filepath.Join(s.rulesDir, e.Name()))
				if err == nil {
					rules = append(rules, string(content))
				}
			}
		}
		inlineRules = strings.Join(rules, "\n---\n")
	}

	binary := s.binary
	if isWindowsCmdShim(binary) {
		if target := resolveCmdShimTarget(binary); target != "" {
			binary = target
		} else {
			return s.scanThroughCmdShim(parent, root)
		}
	}
	full := []string{"scan", "--json", "--inline-rules", inlineRules}
	importsOnly := []string{"scan", "--json", "--inline-rules", importRulesOnly(inlineRules)}

	// The file walker's inventory is the scan set, so ast-grep sees exactly
	// what `codemap .` calls project source: hidden directories included,
	// IgnoredDirs, every git ignore source and nested repositories excluded.
	// ast-grep scans explicit paths without applying its own ignore rules and
	// skips any whose language it does not know. Paths stay root-relative
	// (cmd.Dir is root) so match paths come back as graph keys.
	files, err := ScanFiles(parent, root, NewGitIgnoreCache(root), nil, nil)
	if err != nil {
		if parentErr := parent.Err(); parentErr != nil {
			return astGrepScan{}, parentErr
		}
		return astGrepScan{}, newIncompleteScanError("ast-grep", ScanSourceFailed, fmt.Sprintf("file walk failed: %v", err), err)
	}
	var scan astGrepScan
	var paths, longLine, readImportsOnly []string
	var cacheKey string
	var recorded map[string]cachedAnalysis
	current := make(map[string]cachedAnalysis) // what the next run may reuse
	stamps := make(map[string]fileStamp)
	started := time.Now()
	useCache := len(files) >= analysisCacheMinFiles
	if useCache {
		cacheKey = analysisCacheKey(binary, inlineRules)
		recorded = loadAnalysisCache(root, cacheKey)
		if len(files)-len(recorded) >= analysisCacheMinFiles {
			defer takeAnalysisTurn(parent, root)()
			recorded = loadAnalysisCache(root, cacheKey)
			started = time.Now()
		}
	}
	for _, file := range files {
		if useCache {
			key := filepath.ToSlash(file.Path)
			if stamp, ok := stampOf(filepath.Join(root, file.Path)); ok {
				if entry, hit := recorded[key]; hit && entry.Stamp == stamp {
					current[key] = entry
					if entry.ImportsOnly {
						readImportsOnly = append(readImportsOnly, file.Path)
					}
					if entry.Found {
						scan.analyses = append(scan.analyses, entry.analysis())
					}
					continue
				}
				stamps[key] = stamp
			}
		}
		if strings.EqualFold(file.Ext, ".ts") && qtTranslation(filepath.Join(root, file.Path)) {
			continue
		}
		if IsSourceExt(file.Ext) && ImportsOnlyScan(root, file) {
			longLine = append(longLine, file.Path)
			readImportsOnly = append(readImportsOnly, file.Path)
			continue
		}
		paths = append(paths, file.Path)
	}
	type job struct {
		args        []string
		paths       []string
		importsOnly bool
	}
	var jobs []job
	for _, batch := range batchPaths(paths, astGrepBatchArgBytes) {
		jobs = append(jobs, job{full, batch, false})
	}
	for _, path := range longLine {
		jobs = append(jobs, job{importsOnly, []string{path}, true})
	}
	if len(readImportsOnly) > 0 {
		sample := make([]string, 0, 3)
		for _, path := range readImportsOnly[:min(3, len(readImportsOnly))] {
			sample = append(sample, filepath.ToSlash(path))
		}
		scan.notes = append(scan.notes, fmt.Sprintf("ast-grep read only imports from %d files with a line over %d KiB; their functions and types are not listed (%s)", len(readImportsOnly), astGrepMaxLineBytes>>10, strings.Join(sample, ", ")))
	}

	results := make([][]ScanMatch, len(jobs))
	errs := make([]error, len(jobs))
	sem := make(chan struct{}, max(1, astGrepParallelism))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			results[i], errs[i] = runAstGrepBatch(parent, root, binary, j.args, j.paths)
		}()
	}
	wg.Wait()
	record := func(parsed []FileAnalysis) {
		if !useCache || len(jobs) == 0 {
			return
		}
		byPath := make(map[string]*FileAnalysis, len(parsed))
		for i := range parsed {
			byPath[parsed[i].Path] = &parsed[i]
		}
		for i, j := range jobs {
			if errs[i] != nil {
				continue
			}
			for _, path := range j.paths {
				key := filepath.ToSlash(path)
				stamp, ok := stamps[key]
				if !ok || started.UnixNano()-max(stamp.Modified, stamp.Changed) < int64(racyWindow) {
					continue
				}
				current[key] = toCached(stamp, j.importsOnly, byPath[key])
			}
		}
		if len(current) > 0 {
			saveAnalysisCache(root, cacheKey, current)
		}
	}
	if err := parent.Err(); err != nil {
		// Keep the batches that finished, so that a hook with little time gets
		// further at every start.
		var done []ScanMatch
		for i := range jobs {
			if errs[i] == nil {
				done = append(done, results[i]...)
			}
		}
		record(analysesFromMatches(root, done))
		return astGrepScan{}, err
	}

	var matches []ScanMatch
	var firstErr *IncompleteScanError
	var unscanned []string
	failed := 0
	for i, err := range errs {
		if err == nil {
			matches = append(matches, results[i]...)
			continue
		}
		var incomplete *IncompleteScanError
		if !errors.As(err, &incomplete) {
			return astGrepScan{}, err
		}
		if firstErr == nil {
			firstErr = incomplete
		}
		failed++
		for _, path := range jobs[i].paths {
			unscanned = append(unscanned, filepath.ToSlash(path))
		}
	}
	if failed > 0 {
		if failed == len(jobs) && len(current) == 0 {
			return astGrepScan{}, firstErr
		}
		scan.partial = true
		scan.notes = append(scan.notes, fmt.Sprintf("%s on %d of %d batches; %d files were not scanned and their edges are missing (%s)", firstErr.Outcome.Detail, failed, len(jobs), len(unscanned), strings.Join(unscanned[:min(3, len(unscanned))], ", ")))
	}
	parsed := analysesFromMatches(root, matches)
	scan.analyses = append(scan.analyses, parsed...)
	sortAnalyses(scan.analyses)
	record(parsed)
	return scan, nil
}

var (
	ruleDocSeparator = regexp.MustCompile(`(?m)^---\s*$`)
	importRuleID     = regexp.MustCompile(`(?m)^id:\s*\S+-imports\s*$`)
)

// importRulesOnly keeps the rule documents whose id ends in -imports.
func importRulesOnly(rules string) string {
	var kept []string
	for _, doc := range ruleDocSeparator.Split(rules, -1) {
		if importRuleID.MatchString(doc) {
			kept = append(kept, strings.TrimSpace(doc))
		}
	}
	return strings.Join(kept, "\n---\n")
}

// hasLineLongerThan reports whether the file has a line longer than limit bytes.
func hasLineLongerThan(path string, limit int) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	run := 0
	for {
		chunk, err := r.ReadSlice('\n')
		run += len(chunk)
		if run > limit {
			return true
		}
		switch err {
		case nil:
			run = 0
		case bufio.ErrBufferFull:
		default:
			return false
		}
	}
}

// batchPaths splits paths into runs whose combined length stays under limit.
func batchPaths(paths []string, limit int) [][]string {
	var batches [][]string
	var batch []string
	size := 0
	for _, path := range paths {
		if len(batch) > 0 && size+len(path)+1 > limit {
			batches = append(batches, batch)
			batch, size = nil, 0
		}
		batch = append(batch, path)
		size += len(path) + 1
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	return batches
}

// scanThroughCmdShim is the pre-#269 single pass over "." for a cmd.exe
// shim whose native ast-grep could not be found: no repository path goes on
// the cmd.exe line, so there is no batching and no minified-file skip. A
// nested repository whose path cmd.exe would parse is left unexcluded.
func (s *AstGrepScanner) scanThroughCmdShim(parent context.Context, root string) (astGrepScan, error) {
	// cmd.exe shims mangle long multi-line arguments, so pass a short
	// --config path to materialized rules instead of --inline-rules.
	rulesDir, err := s.ensureShimRules()
	if err != nil {
		return astGrepScan{}, newIncompleteScanError("ast-grep", ScanSourceFailed, fmt.Sprintf("failed to materialize rules for cmd shim: %v", err), err)
	}
	// ast-grep skips dot-directories by default; --no-ignore hidden turns
	// that off, so .git and codemap's never-source names are re-excluded.
	args := []string{"scan", "--json", "--config", filepath.Join(rulesDir, "sgconfig.yml"), "--no-ignore", "hidden"}
	for _, name := range hiddenScanExcludes() {
		args = append(args, "--globs", "!**/"+name+"/**")
	}
	var unsafe []string
	for _, repo := range findNestedGitRepos(root) {
		repo = filepath.ToSlash(repo)
		if strings.ContainsAny(repo, cmdMetachars) {
			unsafe = append(unsafe, repo)
			continue
		}
		args = append(args, "--globs", "!"+repo+"/**")
	}
	matches, err := runAstGrepBatch(parent, root, s.binary, args, []string{"."})
	if err != nil {
		return astGrepScan{}, err
	}
	scan := astGrepScan{analyses: analysesFromMatches(root, matches)}
	scan.notes = append(scan.notes, "ast-grep ran through a cmd.exe shim whose native binary was not found, so it scanned in one pass with no time-budget batching or minified-file skip")
	if len(unsafe) > 0 {
		scan.notes = append(scan.notes, fmt.Sprintf("nested repositories with cmd.exe metacharacters in their path were scanned as project source (%s)", strings.Join(unsafe[:min(3, len(unsafe))], ", ")))
	}
	return scan, nil
}

// hiddenScanExcludes lists IgnoredDirs (.git, vendor trees, build output,
// caches, .codemap) for the shim pass, which walks with --no-ignore hidden.
func hiddenScanExcludes() []string {
	names := make([]string, 0, len(IgnoredDirs))
	for name := range IgnoredDirs {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// runAstGrepBatch scans one batch of root-relative paths. A failed run is
// tried once more, so a transient failure does not make two identical requests
// answer differently. A timeout is not retried: it already spent its budget.
func runAstGrepBatch(parent context.Context, root, binary string, args, paths []string) ([]ScanMatch, error) {
	matches, err := runAstGrepOnce(parent, root, binary, args, paths)
	var incomplete *IncompleteScanError
	if errors.As(err, &incomplete) && incomplete.Outcome.Status == ScanSourceFailed {
		return runAstGrepOnce(parent, root, binary, args, paths)
	}
	return matches, err
}

// runAstGrepOnce runs ast-grep under its own astGrepScanTimeout.
func runAstGrepOnce(parent context.Context, root, binary string, args, paths []string) ([]ScanMatch, error) {
	ctx, cancel := context.WithTimeout(parent, astGrepScanTimeout)
	defer cancel()

	// "--" keeps a path that starts with a dash from reading as a flag.
	cmd := astGrepCommand(ctx, binary, append(append(slices.Clone(args), "--"), paths...)...)
	cmd.Dir = root
	// WaitDelay also runs after a normal exit, where a short one fails a good
	// scan whose output is still being copied. Only a killed run gets 100 ms.
	cmd.WaitDelay = astGrepScanTimeout
	cmd.Cancel = func() error {
		cmd.WaitDelay = 100 * time.Millisecond
		return cmd.Process.Kill()
	}
	out, err := cmd.Output()
	if err != nil {
		if parentErr := parent.Err(); parentErr != nil {
			return nil, parentErr
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return nil, newIncompleteScanError("ast-grep", ScanSourceTimeout, fmt.Sprintf("ast-grep timed out after %s", astGrepScanTimeout), err)
		}

		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return nil, newIncompleteScanError("ast-grep", ScanSourceFailed, fmt.Sprintf("ast-grep terminated by signal %d", status.Signal()), err)
			}
		}

		return nil, newIncompleteScanError("ast-grep", ScanSourceFailed, "ast-grep exited unsuccessfully", err)
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}

	// Extract JSON array from output (handles debug output before JSON, e.g. ast-grep 0.40.2 bug)
	jsonData := extractJSONArray(out)
	if jsonData == nil {
		return nil, newIncompleteScanError("ast-grep", ScanSourceFailed, "ast-grep produced no JSON results", err)
	}

	var matches []ScanMatch
	if decodeErr := json.Unmarshal(jsonData, &matches); decodeErr != nil {
		return nil, newIncompleteScanError("ast-grep", ScanSourceFailed, "ast-grep produced invalid JSON results", decodeErr)
	}
	return matches, nil
}

// typeOnlyImport matches "import type X from", "import type {", "import type *"
// and the export forms, but not a default import named type.
var typeOnlyImport = regexp.MustCompile(`^(?:import|export)\s+type\s*(?:[{*]|\s[\w$]+\s+from\b)`)

// analysesFromMatches groups ast-grep matches into one analysis per file.
func analysesFromMatches(root string, matches []ScanMatch) []FileAnalysis {
	// ast-grep reports the matches of different rules in no fixed order, and
	// what follows keeps the order it is given.
	matches = slices.Clone(matches)
	slices.SortStableFunc(matches, func(a, b ScanMatch) int {
		return cmp.Or(
			strings.Compare(a.File, b.File),
			a.Range.ByteOffset.Start-b.Range.ByteOffset.Start,
			b.Range.ByteOffset.End-a.Range.ByteOffset.End,
			strings.Compare(a.RuleID, b.RuleID),
			strings.Compare(a.Text, b.Text),
		)
	})

	// Group matches by file
	fileMap := make(map[string]*FileAnalysis)

	for _, m := range matches {
		relPath, _ := filepath.Rel(root, m.File)
		if relPath == "" {
			relPath = m.File
		}
		relPath = filepath.ToSlash(relPath)

		if fileMap[relPath] == nil {
			lang := detectLangFromRuleID(m.RuleID)
			fileMap[relPath] = &FileAnalysis{
				Path:     relPath,
				Language: lang,
			}
		}

		if m.RuleID == "rust-mod-imports" || m.RuleID == "rust-path-module-imports" || m.RuleID == "rust-path-imports" || m.RuleID == "rust-use-imports" || m.RuleID == "rust-use-imports-nested" || m.RuleID == "rust-askama-template-imports" || m.RuleID == "rust-include-imports" || m.RuleID == "rust-embedded-file-imports" || m.RuleID == "rust-cargo-rerun-imports" {
			var path string
			var explicitTarget string
			kind := "rust-path"
			switch m.RuleID {
			case "rust-mod-imports":
				kind = "rust-module"
				if pathVar, ok := m.MetaVariables.Single["PATH"]; ok {
					path = pathVar.Text
				}
			case "rust-path-module-imports":
				kind = "rust-path-module"
				if pathVar, ok := m.MetaVariables.Single["PATH"]; ok {
					path = pathVar.Text
				}
				if targetVar, ok := m.MetaVariables.Single["TARGET"]; ok {
					explicitTarget = targetVar.Text
				}
			case "rust-path-imports":
				path = m.Text
			case "rust-use-imports", "rust-use-imports-nested":
				if pathVar, ok := m.MetaVariables.Single["PATH"]; ok {
					path = pathVar.Text
				}
				if m.RuleID == "rust-use-imports-nested" && rustUseIsSelfOrSuperRooted(path) {
					// `use self::…`/`use super::…` inside an inline module
					// (`mod tests { … }`) is relative to that module, not the
					// file, and resolving it file-relative produced false
					// edges. A missed edge beats a wrong one, so drop it;
					// `use crate::…` means the same thing everywhere and
					// still resolves below.
					path = ""
				} else if len(expandRustUseReferencePaths(path)) > 0 || strings.ContainsAny(path, "{}") {
					// Unexpandable brace trees stay rust-use; raw braces must not
					// create crate-root edges.
					kind = "rust-use"
				}
			case "rust-cargo-rerun-imports":
				kind = "rust-build-input"
				if pathVar, ok := m.MetaVariables.Single["PATH"]; ok {
					path, _ = parseRustBuildScriptInput(pathVar.Text)
				}
			case "rust-askama-template-imports":
				kind = "rust-askama-template"
				if targetVar, ok := m.MetaVariables.Single["TARGET"]; ok && !rustAttributeAssigns(m.Text, "config") {
					if _, literal := parseRustStringLiteral(targetVar.Text); literal {
						path = targetVar.Text
						explicitTarget = targetVar.Text
					}
				}
			case "rust-include-imports":
				kind = "rust-include"
				if pathVar, ok := m.MetaVariables.Single["PATH"]; ok {
					explicitTarget = pathVar.Text
					path, _ = parseRustStringLiteral(explicitTarget)
				}
			case "rust-embedded-file-imports":
				kind = "rust-embedded-file"
				if pathVar, ok := m.MetaVariables.Single["PATH"]; ok {
					explicitTarget = pathVar.Text
					path, _ = parseRustStringLiteral(explicitTarget)
				}
			}
			if path != "" {
				if m.RuleID != "rust-path-imports" && m.RuleID != "rust-use-imports" && m.RuleID != "rust-use-imports-nested" && m.RuleID != "rust-askama-template-imports" && m.RuleID != "rust-embedded-file-imports" && m.RuleID != "rust-cargo-rerun-imports" {
					fileMap[relPath].Imports = append(fileMap[relPath].Imports, path)
				}
				fileMap[relPath].References = append(fileMap[relPath].References, ImportReference{
					Path:           path,
					Kind:           kind,
					Line:           m.Range.Start.Line,
					ExplicitTarget: explicitTarget,
				})
			}
		} else if strings.HasSuffix(m.RuleID, "-imports") {
			// Use metaVariable PATH if available, otherwise fall back to text extraction
			var mod string
			if pathVar, ok := m.MetaVariables.Single["PATH"]; ok && pathVar.Text != "" {
				mod = pathVar.Text
			} else {
				mod = extractImportPath(m.Text)
			}
			// "from P import a, b" names a submodule or a name per entry, so
			// $PATH alone either loses the edge (P is bare dots) or fans out
			// to all of P (#265). Each name becomes its own member spec.
			if members := pythonFromImportMembers(fileMap[relPath].Language, mod, m.Text); len(members) > 0 {
				fileMap[relPath].Imports = append(fileMap[relPath].Imports, members...)
				for _, member := range members {
					fileMap[relPath].ImportSites = append(fileMap[relPath].ImportSites, ImportSite{Specifier: member, Line: m.Range.Start.Line + 1})
					fileMap[relPath].References = append(fileMap[relPath].References, ImportReference{Path: member, Kind: pythonFromMember})
				}
				continue
			}
			// "import pkg.mod as alias" captures the alias inside $PATH, so
			// the resolver looked for "pkg.mod as alias" and found nothing:
			// every aliased Python import was a missing edge.
			if fileMap[relPath].Language == "python" {
				mod, _, _ = strings.Cut(mod, " as ")
			}
			if mod != "" {
				fileMap[relPath].ImportSites = append(fileMap[relPath].ImportSites, ImportSite{
					Specifier: mod, Line: m.Range.Start.Line + 1,
					TypeOnly: fileMap[relPath].Language == "typescript" && typeOnlyImport.MatchString(m.Text),
				})
			}
			if mod != "" && fileMap[relPath].Language == "bash" {
				if kind := bashDeferredKind(relPath, m.Text, mod); kind != "" {
					fileMap[relPath].References = append(fileMap[relPath].References, ImportReference{Path: mod, Kind: kind})
					continue
				}
			}
			if mod != "" {
				fileMap[relPath].Imports = append(fileMap[relPath].Imports, mod)
				if language := fileMap[relPath].Language; language == "c" || language == "cpp" {
					fileMap[relPath].References = append(fileMap[relPath].References, ImportReference{Path: mod, Kind: cIncludeKind(m.Text)})
				}
			}
		} else if strings.HasSuffix(m.RuleID, "-types") {
			if name := extractTypeName(m.Text); name != "" {
				fileMap[relPath].Types = append(fileMap[relPath].Types, name)
			}
			if decl, ok := parseSwiftDecl(m.Text); ok {
				decl.start, decl.end = m.Range.ByteOffset.Start, m.Range.ByteOffset.End
				fileMap[relPath].swiftDecls = append(fileMap[relPath].swiftDecls, decl)
			}
		} else if strings.HasSuffix(m.RuleID, "-functions") {
			// Extract function name from text
			name := extractFunctionName(m.Text, fileMap[relPath].Language)
			if fileMap[relPath].Language == "swift" {
				// Its range hides the local types inside it, as a private extension does.
				fileMap[relPath].swiftDecls = append(fileMap[relPath].swiftDecls, swiftDecl{
					extension: true, private: true,
					start: m.Range.ByteOffset.Start, end: m.Range.ByteOffset.End,
				})
			}
			if name != "" {
				fileMap[relPath].Functions = append(fileMap[relPath].Functions, name)
			}
		}
	}

	// Convert map to slice and dedupe
	var results []FileAnalysis
	for _, a := range fileMap {
		a.Functions = dedupe(a.Functions)
		a.Types = dedupe(a.Types)
		a.Imports = dedupe(a.Imports)
		a.References = dedupeImportReferences(a.References)
		results = append(results, *a)
	}
	sortAnalyses(results)
	return results
}

func sortAnalyses(analyses []FileAnalysis) {
	slices.SortFunc(analyses, func(a, b FileAnalysis) int { return strings.Compare(a.Path, b.Path) })
}

func dedupeImportReferences(refs []ImportReference) []ImportReference {
	seen := make(map[ImportReference]bool)
	result := make([]ImportReference, 0, len(refs))
	for _, ref := range refs {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		result = append(result, ref)
	}
	return result
}

// ruleIDToLang maps ast-grep rule ID prefixes to language names.
// Must cover every prefix used in sg-rules/*.yml files.
var ruleIDToLang = map[string]string{
	"go": "go", "ts": "typescript", "tsx": "typescript",
	"js": "javascript", "jsx": "javascript", "py": "python",
	"rust": "rust", "java": "java", "ruby": "ruby",
	"swift": "swift", "kotlin": "kotlin", "c": "c", "cpp": "cpp",
	"dart": "dart",
	"bash": "bash", "csharp": "csharp",
	"php": "php", "lua": "lua", "scala": "scala",
	"elixir": "elixir", "solidity": "solidity",
}

func detectLangFromRuleID(ruleID string) string {
	parts := strings.Split(ruleID, "-")
	if len(parts) > 0 {
		return ruleIDToLang[parts[0]]
	}
	return ""
}

// pythonFromImportMembers expands "from P import a, b" into one member spec
// per name: "P.a", "P.b", or ".a" when P is bare dots. Each may be a submodule
// or a name defined in P, which only the resolver can tell apart. It returns
// nil for plain imports and star imports.
func pythonFromImportMembers(language, path, text string) []string {
	if language != "python" || path == "" || !strings.HasPrefix(text, "from") {
		return nil
	}
	if strings.Trim(path, ".") != "" {
		path += "."
	}
	_, after, found := strings.Cut(text, " import ")
	if !found {
		return nil
	}
	// Black wraps a long list across lines inside parentheses, and older code
	// uses a trailing backslash, so the names cannot be read from the first
	// line alone. Strip each line's comment and continuation, then flatten.
	var flattened strings.Builder
	for _, line := range strings.Split(after, "\n") {
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = line[:idx]
		}
		flattened.WriteString(strings.TrimSuffix(strings.TrimRight(line, " \t\r"), `\`))
		flattened.WriteString(" ")
	}
	after = strings.TrimSpace(flattened.String())
	after = strings.TrimSpace(strings.Trim(after, "()"))

	var names []string
	for _, part := range strings.Split(after, ",") {
		// "mod as alias" imports the module named before the alias.
		name, _, _ := strings.Cut(strings.TrimSpace(part), " ")
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		// A star, or a name this parser cannot read, leaves the whole module
		// as the import rather than a partial list.
		if !isValidIdentifier(name) {
			return nil
		}
		names = append(names, path+name)
	}
	return names
}

func extractImportPath(text string) string {
	// Handle various import formats
	text = strings.TrimSpace(text)

	// C/C++: #include <header> or #include "header"
	if strings.HasPrefix(text, "#include") {
		// Try angle brackets first
		if start := strings.Index(text, "<"); start >= 0 {
			if end := strings.Index(text[start:], ">"); end > 0 {
				return text[start+1 : start+end]
			}
		}
	}

	// Bash: source ./file, . ./file, or bats load name.
	if command, _, _ := strings.Cut(text, " "); command == "source" || command == "." {
		return bashImportTarget(strings.TrimPrefix(text, command))
	} else if command == "load" {
		return bashLoadTarget(bashImportTarget(strings.TrimPrefix(text, command)))
	}

	// Find quoted strings (Go, TS/JS, Python, C/C++ with quotes)
	for _, q := range []string{`"`, `'`, "`"} {
		if idx := strings.Index(text, q); idx >= 0 {
			end := strings.Index(text[idx+1:], q)
			if end > 0 {
				return text[idx+1 : idx+1+end]
			}
		}
	}

	// C#: using Foo.Bar.Baz; / using static Foo.Bar; / using Alias = Foo.Bar.Baz;
	if strings.HasPrefix(text, "using ") {
		text = strings.TrimPrefix(text, "using ")
		text = strings.TrimSuffix(text, ";")
		text = strings.TrimSpace(text)

		text = strings.TrimPrefix(text, "static ")

		if idx := strings.Index(text, "="); idx >= 0 {
			text = text[idx+1:]
		}

		return strings.TrimSpace(text)
	}

	// Python: import foo
	if strings.HasPrefix(text, "import ") {
		parts := strings.Fields(text)
		if len(parts) >= 2 {
			return parts[1]
		}
	}

	// Python: from foo import bar
	if strings.HasPrefix(text, "from ") {
		parts := strings.Fields(text)
		if len(parts) >= 2 {
			return parts[1]
		}
	}

	// Rust: use foo::bar;
	if strings.HasPrefix(text, "use ") {
		text = strings.TrimPrefix(text, "use ")
		text = strings.TrimSuffix(text, ";")
		// Get root module
		if idx := strings.Index(text, "::"); idx > 0 {
			return text[:idx]
		}
		return strings.TrimSpace(text)
	}

	// Java: import foo.bar.Baz;
	if strings.HasPrefix(text, "import ") {
		text = strings.TrimPrefix(text, "import ")
		text = strings.TrimSuffix(text, ";")
		text = strings.TrimSpace(text)
		// Get package (everything except last part)
		if idx := strings.LastIndex(text, "."); idx > 0 {
			return text[:idx]
		}
		return text
	}

	return ""
}

const (
	// bashDynamicImport is a "${DIR}/lib/a.sh" word: the resolver can use it,
	// but it is not a path, so it stays out of the visible import list (#154).
	bashDynamicImport = "bash-dynamic-import"
	// bashHelperLoad is a load outside a .bats file. It means bats' load only
	// in a file bats reaches; see resolveBatsHelperLoads.
	bashHelperLoad = "bash-helper-load"
	// pythonFromMember marks an import spec as "from P import name": the
	// resolver tries the submodule P.name, then P itself (#266).
	pythonFromMember = "python-from-member"
)

// bashDeferredKind names the reference kind for a shell import the import list
// must not carry, or "" for a literal one that belongs there.
func bashDeferredKind(file, text, target string) string {
	if strings.HasPrefix(text, "load") && !strings.HasSuffix(file, ".bats") {
		return bashHelperLoad
	}
	if strings.ContainsAny(target, "$`") {
		return bashDynamicImport
	}
	return ""
}

// bashImportTarget returns the argument of a source line when it can name a
// project file: a literal relative path, or a dynamic prefix ("${DIR}/lib/a.sh")
// that the resolver can reduce to a literal remainder. Anything else yields
// nothing rather than a "$VAR" or "/etc/profile" entry in the import list (#154).
func bashImportTarget(args string) string {
	if bashWordHasLiteralExpansion(args) {
		return ""
	}
	segments := bashWordSegments(args)
	word := strings.Join(segments, "/")
	if strings.ContainsAny(word, "$`") {
		if bashDynamicRemainder(word) == "" {
			return ""
		}
		return word
	}
	if word == "" || word[0] == '/' || word[0] == '~' || word[0] == '<' {
		return ""
	}
	return word
}

// bashWordHasLiteralExpansion reports a $ or backtick the shell would not expand
// in the first word of s: single-quoted or backslash-escaped. '$X'/b.sh is a
// literal path through a directory named $X, not a dynamic prefix.
func bashWordHasLiteralExpansion(s string) bool {
	s = strings.TrimSpace(s)
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else if c == '$' || c == '`' {
				return true
			}
		case c == '\\':
			if i+1 < len(s) && (s[i+1] == '$' || s[i+1] == '`') {
				return true
			}
			i++
		case c == '"':
			if quote == 0 {
				quote = c
			} else {
				quote = 0
			}
		case quote != 0:
		case c == '\'':
			quote = c
		case c == ' ' || c == '\t' || c == ';':
			return false
		}
	}
	return false
}

// bashLoadTarget applies bats' load rule: relative to the file, name.bash and
// then name. Only name.bash or a name with a source extension can be indexed.
func bashLoadTarget(word string) string {
	if word == "" {
		return ""
	}
	if extToLang[strings.ToLower(filepath.Ext(word))] == "" {
		word += ".bash"
	}
	if strings.ContainsAny(word, "$`") || strings.HasPrefix(word, ".") {
		return word
	}
	return "./" + word
}

// bashDynamicRemainder strips the leading variable or command-substitution
// segments from word and returns the literal path after them, or "" when
// nothing literal remains, a later segment is dynamic, or the prefix is $HOME,
// which points outside the project.
func bashDynamicRemainder(word string) string {
	segments := bashWordSegments(word)
	if len(segments) == 0 {
		return ""
	}
	switch segments[0] {
	case "$HOME", "${HOME}", "~":
		return ""
	}
	dynamic := 0
	for dynamic < len(segments) && strings.ContainsAny(segments[dynamic], "$`") {
		dynamic++
	}
	if dynamic == 0 {
		return ""
	}
	rest := segments[dynamic:]
	for len(rest) > 0 && (rest[0] == "." || rest[0] == "..") {
		rest = rest[1:]
	}
	if strings.ContainsAny(strings.Join(rest, "/"), "$`") {
		return ""
	}
	return strings.Join(rest, "/")
}

// bashWordSegments reads the first shell word of s, drops its quotes and splits
// it on the slashes that are not inside ${...}, $(...) or backticks.
func bashWordSegments(s string) []string {
	s = strings.TrimSpace(s)
	var segments []string
	var current strings.Builder
	var quote byte
	depth := 0
	backtick := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '`':
			backtick = !backtick
		case backtick:
		case depth > 0:
			if c == '(' || c == '{' {
				depth++
			} else if c == ')' || c == '}' {
				depth--
			}
		case c == '$' && i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{'):
			depth = 1
			current.WriteByte(c)
			current.WriteByte(s[i+1])
			i++
			continue
		case quote != 0:
			if c == quote {
				quote = 0
				continue
			}
			if c == '/' {
				segments = append(segments, current.String())
				current.Reset()
				continue
			}
		case c == '"' || c == '\'':
			quote = c
			continue
		case c == ' ' || c == '\t' || c == '\n' || c == ';':
			return append(segments, current.String())
		case c == '/':
			segments = append(segments, current.String())
			current.Reset()
			continue
		}
		current.WriteByte(c)
	}
	if current.Len() == 0 && len(segments) == 0 {
		return nil
	}
	return append(segments, current.String())
}

// typeDeclarationName picks the declared name out of a Swift type declaration.
// tree-sitter-swift files class, struct, enum, actor and extension under one
// node kind; an extension declares nothing new, so it yields no name. The
// keyword must be the first token after modifiers so that a nested "class
// func" or "class var" inside the body is never read as a declaration.
var typeDeclarationName = regexp.MustCompile(`^(?:(?:public|package|private|internal|fileprivate|open|final|indirect|nonisolated|@[A-Za-z_]+(?:\([^)]*\))?)\s+)*(class|struct|enum|actor|protocol|extension)\s+([A-Za-z_][A-Za-z0-9_]*)(?:\s*(?:<[^{]*?>)?\s*:\s*(?:[A-Za-z_][A-Za-z0-9_]*\.)*([A-Za-z_][A-Za-z0-9_]*))?`)

var swiftAttribute = regexp.MustCompile(`@[A-Za-z_]+(?:\([^)]*\))?`)

func extractTypeName(text string) string {
	decl, ok := parseSwiftDecl(text)
	if !ok || decl.extension {
		return ""
	}
	return decl.name
}

// swiftDecl is one type or extension declaration. start and end are its byte
// range in the file, which is what tells a nested type from a top-level one.
type swiftDecl struct {
	name       string
	superclass string // first inherited name of a class, which may be a protocol
	extension  bool
	private    bool // private or fileprivate
	start, end int
}

func parseSwiftDecl(text string) (swiftDecl, bool) {
	// Blanked first: an attribute message may hold ")" or "private".
	text = strings.TrimSpace(string(blankSwiftLiterals([]byte(text))))
	m := typeDeclarationName.FindStringSubmatchIndex(text)
	if m == nil {
		return swiftDecl{}, false
	}
	keyword, name := text[m[2]:m[3]], text[m[4]:m[5]]
	switch name {
	case "func", "var", "let", "init":
		return swiftDecl{}, false
	}
	modifiers := strings.Fields(swiftAttribute.ReplaceAllString(text[:m[2]], " "))
	decl := swiftDecl{
		name:      name,
		extension: keyword == "extension",
		private:   slices.Contains(modifiers, "private") || slices.Contains(modifiers, "fileprivate"),
	}
	if keyword == "class" && m[6] >= 0 {
		decl.superclass = text[m[6]:m[7]]
	}
	return decl, true
}

// qtTranslation reports whether the .ts file at path is a Qt Linguist
// translation, which is XML, and not TypeScript.
func qtTranslation(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 64)
	n, _ := io.ReadFull(f, head)
	return IsQtTranslation(head[:n])
}

// IsQtTranslation reports whether a .ts file that starts with head is a Qt
// Linguist translation. No TypeScript file can start with these tags.
func IsQtTranslation(head []byte) bool {
	head = bytes.TrimSpace(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))
	return bytes.HasPrefix(head, []byte("<?xml")) || bytes.HasPrefix(head, []byte("<!DOCTYPE TS"))
}

func extractFunctionName(text string, lang string) string {
	text = strings.TrimSpace(text)

	switch lang {
	case "go":
		// func Name(...) or func (r Receiver) Name(...)
		if strings.HasPrefix(text, "func ") {
			text = strings.TrimPrefix(text, "func ")
			// Skip receiver if present
			if strings.HasPrefix(text, "(") {
				if idx := strings.Index(text, ")"); idx > 0 {
					text = strings.TrimSpace(text[idx+1:])
				}
			}
			// Get function name (up to paren)
			if idx := strings.Index(text, "("); idx > 0 {
				return text[:idx]
			}
		}

	case "typescript", "javascript":
		// function name(...) or async function name(...)
		if head, _, _ := strings.Cut(text, "("); strings.Contains(head, "function ") {
			_, name, _ := strings.Cut(head, "function ")
			name, _, _ = strings.Cut(name, "<")
			if name = strings.TrimSpace(strings.TrimPrefix(name, "*")); name != "" {
				return name
			}
		}
		// Method definitions: [modifiers] name(...) or get/set name(...)
		if paren := strings.Index(text, "("); paren > 0 {
			name := strings.TrimSpace(text[:paren])
			// Strip TypeScript/JS modifiers
			for _, mod := range []string{"public ", "private ", "protected ", "static ", "readonly ", "async ", "get ", "set ", "override "} {
				name = strings.TrimPrefix(name, mod)
			}
			// Skip control flow keywords
			if name == "if" || name == "for" || name == "while" || name == "switch" || name == "catch" || name == "" {
				return ""
			}
			if isValidIdentifier(name) {
				return name
			}
		}

	case "python":
		// def name(...):
		if strings.HasPrefix(text, "def ") {
			text = strings.TrimPrefix(text, "def ")
			if end := strings.IndexAny(text, "(["); end > 0 {
				return text[:end]
			}
		}

	case "rust":
		// fn name(...) or pub fn name(...)
		if idx := strings.Index(text, "fn "); idx >= 0 {
			text = text[idx+3:]
			if paren := strings.Index(text, "("); paren > 0 {
				name := text[:paren]
				// Handle generics
				if bracket := strings.Index(name, "<"); bracket > 0 {
					name = name[:bracket]
				}
				return name
			}
		}

	case "java", "csharp":
		// public void name(...) - method declaration
		// Find last word before (
		if paren := strings.Index(text, "("); paren > 0 {
			before := strings.TrimSpace(text[:paren])
			parts := strings.Fields(before)
			if len(parts) > 0 {
				return parts[len(parts)-1]
			}
		}

	case "ruby":
		// def name or def name(...)
		if strings.HasPrefix(text, "def ") {
			text = strings.TrimPrefix(strings.TrimPrefix(text, "def "), "self.")
			// The name ends at its parameters, which need no parentheses, or
			// where the body starts.
			if end := strings.IndexAny(text, "( \t\r\n;"); end > 0 {
				return text[:end]
			}
			return text
		}

	case "swift", "kotlin":
		// func name(...) or fun name(...)
		for _, prefix := range []string{"func ", "fun "} {
			if idx := strings.Index(text, prefix); idx >= 0 {
				text = strings.TrimSpace(text[idx+len(prefix):])
				if strings.HasPrefix(text, "<") { // fun <T> name(...)
					if end := strings.Index(text, "> "); end > 0 {
						text = strings.TrimSpace(text[end+2:])
					}
				}
				if paren := strings.Index(text, "("); paren > 0 {
					name := text[:paren]
					if bracket := strings.Index(name, "<"); bracket > 0 {
						name = name[:bracket]
					}
					return strings.TrimSpace(name)
				}
			}
		}

	case "dart":
		return extractDartFunctionName(text)

	case "c", "cpp":
		// type name(...) - find last identifier before (
		if paren := strings.Index(text, "("); paren > 0 {
			before := strings.TrimSpace(text[:paren])
			// Handle pointers: int *foo -> foo
			before = strings.TrimLeft(before, "*")
			parts := strings.Fields(before)
			if len(parts) > 0 {
				name := parts[len(parts)-1]
				name = strings.TrimLeft(name, "*")
				if isValidIdentifier(name) {
					return name
				}
			}
		}

	case "bash":
		// function name() or name()
		text = strings.TrimPrefix(text, "function ")
		if paren := strings.Index(text, "("); paren > 0 {
			name := strings.TrimSpace(text[:paren])
			if isValidIdentifier(name) {
				return name
			}
		}
	}

	return ""
}

func extractDartFunctionName(text string) string {
	depth := 0
	name := ""
	for i := range len(text) {
		switch text[i] {
		case '(':
			if depth == 0 {
				before := strings.TrimSpace(text[:i])
				parts := strings.Fields(before)
				if len(parts) > 0 {
					candidate := parts[len(parts)-1]
					if bracket := strings.Index(candidate, "<"); bracket > 0 {
						candidate = candidate[:bracket]
					}
					if isValidIdentifier(candidate) {
						name = candidate
					}
				}
			}
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
	}
	return name
}

func isValidIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

// Legacy exports for compatibility
type AstGrepAnalyzer = AstGrepScanner

func NewAstGrepAnalyzer() *AstGrepAnalyzer {
	s, _ := NewAstGrepScanner()
	return s
}

func (s *AstGrepScanner) AnalyzeFile(filePath string) (*FileAnalysis, error) {
	outcome, err := s.ScanDirectory(context.Background(), filepath.Dir(filePath))
	if err != nil {
		return nil, err
	}
	base := filepath.Base(filePath)
	for _, r := range outcome.Analyses {
		if filepath.Base(r.Path) == base {
			return &r, nil
		}
	}
	return nil, nil
}
