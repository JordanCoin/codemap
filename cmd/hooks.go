package cmd

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"codemap/config"
	"codemap/handoff"
	"codemap/internal/projectpath"
	"codemap/internal/runtimefile"
	"codemap/limits"
	"codemap/scanner"
	"codemap/skills"
	"codemap/watch"
)

// hubInfo contains hub file information from daemon or fresh scan
type hubInfo struct {
	Hubs      []string
	Importers map[string][]string
	Imports   map[string][]string
	Coverage  scanner.GraphCoverage
}

const (
	DefaultHookTimeout      = 8 * time.Second
	daemonRestartStaleAfter = 2 * time.Hour
	staleGraphRestartAfter  = time.Minute
	// daemonInitialBuildAllowance covers the first build on large repos.
	daemonInitialBuildAllowance = 10 * time.Minute
	diffCaptureSlackBytes       = 4 * 1024
	sessionLeaseTTL             = 24 * time.Hour
	sessionLockStaleAfter       = 30 * time.Second
	sessionLockWait             = time.Second
)

var isOwnedDaemonProcess = watch.IsOwnedDaemon
var hookExecutablePath = os.Executable
var hookExecCommand = exec.Command
var hookWatchIsRunning = watch.IsRunning
var daemonStartupPause = time.Sleep

// promptFileExtensions is derived from the canonical scanner registry.
var promptFileExtensions = scanner.PromptExtensions()

type HookTimeoutError struct {
	Hook    string
	Timeout time.Duration
}

func (e *HookTimeoutError) Error() string {
	return fmt.Sprintf("hook %q timed out after %s", e.Hook, e.Timeout)
}

// cappedStringWriter captures at most maxBytes while still reporting full
// progress to avoid blocking subprocess writers on large output.
type cappedStringWriter struct {
	maxBytes  int
	buf       strings.Builder
	truncated bool
}

func newCappedStringWriter(maxBytes int) *cappedStringWriter {
	return &cappedStringWriter{maxBytes: maxBytes}
}

func (w *cappedStringWriter) Write(p []byte) (int, error) {
	if w.maxBytes <= 0 {
		w.truncated = true
		return len(p), nil
	}

	remaining := w.maxBytes - w.buf.Len()
	if remaining <= 0 {
		w.truncated = true
		return len(p), nil
	}
	if len(p) <= remaining {
		_, _ = w.buf.Write(p)
		return len(p), nil
	}

	_, _ = w.buf.Write(p[:remaining])
	w.truncated = true
	return len(p), nil
}

func (w *cappedStringWriter) String() string {
	return w.buf.String()
}

func (w *cappedStringWriter) Truncated() bool {
	return w.truncated
}

func getValidatedHubInfo(root string) *hubInfo {
	state := watch.ReadState(root)
	graph, _ := watch.ValidateCachedGraph(state, root, config.Load(root))
	if graph == nil {
		return nil
	}
	return &hubInfo{
		Hubs:      graph.HubFiles(),
		Importers: graph.Importers,
		Imports:   graph.Imports,
		Coverage:  graph.Coverage,
	}
}

func resolveValidatedHookFiles(root string, mentions []string, cfg config.ProjectConfig) []string {
	files := make([]string, 0, len(mentions))
	seen := make(map[string]struct{})
	gitCache := scanner.NewGitIgnoreCache(root)
	for _, mention := range mentions {
		normalized := normalizeContextPath(mention)
		if normalized == "" || !scanner.MatchesFilters(normalized, filepath.Ext(normalized), cfg.Only, cfg.Exclude) {
			continue
		}
		candidate := filepath.Join(root, filepath.FromSlash(normalized))
		info, err := os.Lstat(candidate)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		for dir := filepath.Dir(candidate); ; dir = filepath.Dir(dir) {
			gitCache.EnsureDir(dir)
			if dir == filepath.Clean(root) || dir == filepath.Dir(dir) {
				break
			}
		}
		if gitCache.ShouldIgnore(candidate) {
			continue
		}
		if _, duplicate := seen[normalized]; duplicate {
			continue
		}
		seen[normalized] = struct{}{}
		files = append(files, normalized)
	}
	return files
}

// getHubInfo returns the hub information in the daemon's state, or nil. It
// never scans.
func getHubInfo(root string) *hubInfo {
	state := watch.ReadState(root)
	// State may hold files and events only (no dependency graph) on very
	// large repos.
	if state == nil || len(state.Importers) == 0 && len(state.Imports) == 0 && len(state.Hubs) == 0 && state.Coverage.Status == "" {
		return nil
	}
	return &hubInfo{
		Hubs:      state.Hubs,
		Importers: state.Importers,
		Imports:   state.Imports,
		Coverage:  state.Coverage,
	}
}

// RunHookWithTimeout executes a hook with a hard timeout.
// On timeout, returns HookTimeoutError and callers should fail open.
func RunHookWithTimeout(hookName, root string, timeout time.Duration) error {
	// The background refresh carries its own bound (subagentRefreshBound).
	if timeout <= 0 || hookName == subagentRefreshHook {
		return RunHook(hookName, root)
	}
	// Bounded inside, so the background render is launched before we return.
	if hookName == "subagent-start" {
		runSubagentStart(root, min(timeout, subagentStartTimeout))
		return nil
	}

	if hookName == "session-stop" {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		resolvedRoot, _, err := ResolveNearestGitRoot(root)
		if err != nil {
			return err
		}
		root, err = ValidateProjectPath(resolvedRoot)
		if err != nil {
			return err
		}
		if config.Load(root).HookOff(hookName) {
			return nil
		}
		out := io.Writer(os.Stdout)
		if os.Getenv("CODEX") == "1" {
			out = io.Discard
		}
		err = hookSessionStopContext(ctx, root, out)
		if errors.Is(err, context.DeadlineExceeded) {
			return &HookTimeoutError{Hook: hookName, Timeout: timeout}
		}
		// Same rule as RunHook: no safe place for state never fails the agent.
		if hookStateUnavailable(err) {
			return nil
		}
		return err
	}
	// session-start stops itself early enough to print what is ready.
	ctx, cancel := context.WithTimeout(context.Background(), timeout-sessionStartReserve(timeout))
	defer cancel()
	return runWithTimeout(hookName, timeout, func() error {
		return runHook(ctx, hookName, root)
	})
}

func runWithTimeout(hookName string, timeout time.Duration, fn func() error) error {
	if timeout <= 0 {
		return fn()
	}

	done := make(chan error, 1)
	go func() {
		done <- fn()
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return &HookTimeoutError{Hook: hookName, Timeout: timeout}
	}
}

func HookTimeoutFromEnv(getenv func(string) string) time.Duration {
	if getenv == nil {
		return DefaultHookTimeout
	}

	value := strings.TrimSpace(getenv("CODEMAP_HOOK_TIMEOUT"))
	if value == "" {
		return DefaultHookTimeout
	}

	d, err := time.ParseDuration(value)
	if err != nil {
		return DefaultHookTimeout
	}
	if d < 0 {
		return DefaultHookTimeout
	}
	return d
}

func IsHookTimeoutError(err error) bool {
	var timeoutErr *HookTimeoutError
	return errors.As(err, &timeoutErr)
}

func shouldRestartDaemon(root string, now time.Time) bool {
	if !watch.IsRunning(root) {
		return false
	}
	if !isOwnedDaemonProcess(root) {
		return false
	}

	state := currentDaemonState(root)
	if state == nil {
		// No state yet is a daemon still building its first graph, until it
		// has had longer than any build should take (#270).
		info, err := os.Stat(filepath.Join(projectpath.ProjectRuntimeDir(root), "watch.pid"))
		return err != nil || now.Sub(info.ModTime()) > daemonInitialBuildAllowance
	}

	return now.Sub(state.UpdatedAt) > daemonRestartStaleAfter || daemonGraphUnusable(root, state, now)
}

// currentDaemonState is the state the running daemon published, or nil while it
// is still building its first graph. Until then state.json holds what the
// daemon before it left behind.
func currentDaemonState(root string) *watch.State {
	state := watch.ReadState(root)
	if state == nil {
		return nil
	}
	pid, err := os.Stat(filepath.Join(projectpath.ProjectRuntimeDir(root), "watch.pid"))
	// The second allows for file systems with coarse timestamps.
	if err == nil && state.UpdatedAt.Before(pid.ModTime().Add(-time.Second)) {
		return nil
	}
	return state
}

// daemonGraphUnusable reports a daemon whose graph every reader rejects and
// that will not replace it: built with other filters than the project has now
// (the daemon does not watch the auto-detected config), or left stale for
// longer than a rebuild takes.
func daemonGraphUnusable(root string, state *watch.State, now time.Time) bool {
	if state.Graph == nil {
		return false
	}
	current := watch.NewGraphState(root, config.Load(root), state.Graph.Status, time.Time{}, nil)
	if state.Graph.BuilderRevision != current.BuilderRevision {
		return true
	}
	if state.Graph.Status == watch.GraphLifecycleStale {
		return now.Sub(state.UpdatedAt) > staleGraphRestartAfter
	}
	return state.Graph.FilterFingerprint != current.FilterFingerprint
}

// runSubagentStart never fails a subagent: any error leaves stdout empty.
func runSubagentStart(root string, budget time.Duration) {
	_ = emitHookContext("SubagentStart", func() error { return hookSubagentStart(root, budget) }, false)
}

// RunHook executes the named hook with the given project root
func RunHook(hookName, root string) error {
	return runHook(context.Background(), hookName, root)
}

// runHook runs the named hook; only session-start uses ctx's deadline.
func runHook(ctx context.Context, hookName, root string) error {
	if hookName == "subagent-start" {
		runSubagentStart(root, subagentStartTimeout)
		return nil
	}
	if hookName == subagentRefreshHook {
		refreshSubagentCache(root)
		return nil
	}
	resolvedRoot, _, err := ResolveNearestGitRoot(root)
	if err != nil {
		return err
	}
	root, err = ValidateProjectPath(resolvedRoot)
	if err != nil {
		return err
	}

	var fn func() error
	switch hookName {
	case "session-start":
		fn = func() error { return hookSessionStartContext(ctx, root) }
	case "pre-edit":
		fn = func() error { return hookPreEdit(root) }
	case "post-edit":
		fn = func() error { return hookPostEdit(root) }
	case "prompt-submit":
		fn = func() error { return hookPromptSubmit(root) }
	case "pre-compact":
		fn = func() error { return hookPreCompact(root) }
	case "session-stop":
		fn = func() error { return hookSessionStop(root) }
	default:
		return fmt.Errorf("unknown hook: %s\nAvailable: session-start, subagent-start, pre-edit, post-edit, prompt-submit, pre-compact, session-stop", hookName)
	}
	if config.Load(root).HookOff(hookName) {
		fn = func() error { return nil } // Codex still gets its envelope
	}
	err = runHookOutput(hookName, fn)
	// No safe place for state degrades features; it never fails the agent.
	if hookStateUnavailable(err) {
		return nil
	}
	return err
}

func hookStateUnavailable(err error) bool {
	return errors.Is(err, projectpath.ErrNoStateDir) || errors.Is(err, runtimefile.ErrUnsafe)
}

func runHookOutput(hookName string, fn func() error) error {
	if os.Getenv("CODEX") != "1" {
		// Claude Code shows a tool hook's plain stdout to the user only; the
		// model sees it solely as additionalContext in the envelope (#287).
		switch hookName {
		case "pre-edit":
			return emitToolHookContext("PreToolUse", fn)
		case "post-edit":
			return emitToolHookContext("PostToolUse", fn)
		}
		return fn()
	}
	if hookName == "session-stop" {
		return runHookWithoutStdout(fn)
	}

	event := ""
	// Codex treats a PostToolUse hook's empty stdout as an invalid JSON
	// response (#156), so post-edit always answers with one envelope, a
	// no-op when the payload named no file.
	alwaysEmit := false
	switch hookName {
	case "session-start":
		event = "SessionStart"
	case "prompt-submit":
		event = "UserPromptSubmit"
	case "pre-compact":
		event = "PreCompact"
	case "pre-edit":
		event = "PreToolUse"
	case "post-edit":
		event = "PostToolUse"
		alwaysEmit = true
	default:
		return fn()
	}
	return emitHookContext(event, fn, alwaysEmit)
}

// emitToolHookContext envelopes a tool hook's output, except for a human
// running the hook by hand at a terminal. An empty capture stays empty.
func emitToolHookContext(event string, fn func() error) error {
	if info, err := os.Stdout.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		return fn()
	}
	return emitHookContext(event, fn, false)
}

func runHookWithoutStdout(fn func() error) error {
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer devNull.Close()
	original := os.Stdout
	os.Stdout = devNull
	defer func() { os.Stdout = original }()
	return fn()
}

// hookSessionStart is hookSessionStartContext without a time limit.
func hookSessionStart(root string) error {
	return hookSessionStartContext(context.Background(), root)
}

// hookSessionStartContext shows project structure, starts daemon, and shows hub
// warnings. Past ctx's deadline it starts no more work and prints what it has.
func hookSessionStartContext(ctx context.Context, root string) error {
	fmt.Print(SessionStartNotice)
	// Handle meta-repo: parent directory containing child git repos.
	// Check this before the git guard so that non-repo parent directories
	// still get multi-repo context.
	childRepos := findChildRepos(root)
	// A host that keeps stdin open must not spend the time the map needs.
	stdinCtx, cancelStdin := context.WithTimeout(ctx, hookStdinWait)
	payload, _ := readHookPayload(stdinCtx)
	cancelStdin()
	// An agent picking its task up again must not be sent to tune a config first.
	compacted := afterCompaction(payload)
	if len(childRepos) > 1 {
		var roots []string
		for _, repo := range childRepos {
			roots = append(roots, filepath.Join(root, repo))
		}
		facts := startCompactFacts(ctx, payload, roots)()
		if facts == "" {
			return hookSessionStartMultiRepo(ctx, root, childRepos, compacted)
		}
		trees, err := captureStdout(func() error { return hookSessionStartMultiRepo(ctx, root, childRepos, compacted) })
		fmt.Print(cutAtLine(facts+trees, sessionStartOutputCap(), "... (truncated to fit the hook output cap)\n"))
		return err
	}

	// Guard: require git repo for single-repo analysis
	gitDir := filepath.Join(root, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		fmt.Println("📍 Not a git repository - skipping project context")
		fmt.Println("   (codemap hooks work best in git repos)")
		return nil
	}

	// Check for previous session context before starting new daemon
	lastSessionEvents := getLastSessionEvents(root)

	compactFacts := startCompactFacts(ctx, payload, []string{root})
	// Before the daemon starts: its graph is reusable only when both sides
	// read the same filters.
	configCtx, cancelConfig := partOfRemaining(ctx)
	within(configCtx, func() []scanner.FileInfo { return RefreshAutoConfig(root) })
	cancelConfig()
	ensureSessionDaemon(root, sessionIDFromHookInput(payload))

	projCfg := config.Load(root)
	view := scanTreeView(ctx, root, projCfg)
	fileCount, fileCountKnown := 0, view != nil
	if view != nil {
		fileCount = len(view.project.Files)
		countCtx, cancelCount := partOfRemaining(ctx)
		view.addLineCounts(countCtx)
		cancelCount()
		// The graph is the slow step and the one most worth waiting for, so it
		// comes last and gets all but what the branch's changes need.
		hubCtx, cancelHubs := allButLast(ctx, diffShare)
		view.addHubs(hubCtx)
		cancelHubs()
	}
	structureBudget := projCfg.SessionStartOutputBytes()
	maxHubs := projCfg.HubDisplayLimit()

	header, err := captureStdout(func() error {
		fmt.Print(compactFacts())
		fmt.Println("📍 Project Context:")
		fmt.Println()
		if !compacted {
			showConfigSetupHint(root)
		}
		if line := integrationDriftLine(hostCodemapMCPEntries(root, detectAgentID())); line != "" {
			fmt.Println(line)
			fmt.Println()
		}
		return nil
	})
	if err != nil {
		return err
	}

	hubBlock, err := captureStdout(func() error {
		// The tree marks its own hubs and says why any are missing. Without
		// a tree, only a list the daemon already has costs nothing.
		if view != nil {
			return nil
		}
		info := getHubInfo(root)
		if info != nil && len(info.Hubs) > 0 {
			fmt.Println("⚠️  High-impact files (hubs):")
			entries := scanner.CollapseGoPackageHubs(info.Hubs, info.Importers)
			for i, entry := range entries {
				if i >= maxHubs {
					fmt.Printf("   ... and %d more\n", len(entries)-maxHubs)
					break
				}
				if entry.IsPackage() {
					fmt.Printf("   ⚠️  HUB PACKAGE: %s (%d files, imported by %s)\n", entry.Path, len(entry.Files), filesText(entry.Importers))
					continue
				}
				fmt.Printf("   ⚠️  HUB FILE: %s (imported by %s)\n", entry.Path, filesText(entry.Importers))
			}
		} else {
			fmt.Println("ℹ️  No hub list: " + hubsNotReady)
		}
		return nil
	})
	if err != nil {
		return err
	}

	trailer, err := captureStdout(func() error {

		currentBranch, branchKnown := gitCurrentBranch(ctx, root)
		recentHandoff := getRecentHandoff(root)
		recentHandoffMatchesBranch := handoffMatchesBranch(recentHandoff, currentBranch, branchKnown)
		hasRecentHandoffChanges := recentHandoffMatchesBranch && handoffHasChangedFiles(recentHandoff)

		// Show diff vs main only when we do not already have a recent structured handoff.
		if !hasRecentHandoffChanges {
			graphReady := view == nil || view.project.HubNote != hubsNotReady
			showDiffVsMain(ctx, root, fileCount, fileCountKnown, graphReady, projCfg)
		}

		// Show last session context only when recent handoff is unavailable/incomplete.
		if len(lastSessionEvents) > 0 && !hasRecentHandoffChanges {
			showLastSessionContext(root, lastSessionEvents)
		}
		if recentHandoffMatchesBranch {
			showRecentHandoffSummary(recentHandoff)
		}
		return nil
	})
	if err != nil {
		return err
	}

	depth := limits.AdaptiveDepth(fileCount)
	if projCfg.Depth > 0 {
		depth = projCfg.Depth
	}
	maxBytes := sessionStartOutputCap()
	if view == nil {
		// The notice goes with the header so that no cut can drop it.
		header += topLevelNotice
		entries := topLevelEntries(root, projCfg)
		fmt.Print(fitSessionStart(header, hubBlock+trailer, 1, structureBudget, maxBytes, func(int) string { return entries }))
		return nil
	}
	trailer = cutAtLine(trailer, maxBytes/2, "... (truncated to fit the hook output cap)\n")
	treeBudget := min(structureBudget, maxBytes-len(header)-len(trailer))
	tree, ok := within(ctx, func() string { return view.fit(depth, treeBudget) })
	if !ok {
		// Fitting takes several renders. The first fn may still be running, so
		// this one works on its own copy.
		shallow := *view
		shallow.rendered = map[string]string{}
		tree = cutAtLine(shallow.at(1, "2"), treeBudget, "")
	}
	fmt.Print(cutAtLine(header+tree+trailer, maxBytes, ""))

	return nil
}

// hookStdinWait bounds the wait for a hook's payload. Hosts write it before
// the hook starts, so only a host that never sends one waits this long.
const hookStdinWait = time.Second

// topLevelNotice says that the tree is missing and how to get it.
const topLevelNotice = "(top-level entries only: the tree was not ready within the hook's time limit; run `codemap .` for it)\n\n"

// DiffDaemonGraphEnv lets the session-start child reuse the daemon's graph for
// its impact analysis. A plain `codemap --diff` builds its own, because it also
// runs right after an edit the daemon may not have seen yet.
const DiffDaemonGraphEnv = "CODEMAP_DIFF_DAEMON_GRAPH"

// killedRenderWait bounds the wait for a child stopped by its context: a
// process it started can still hold its output open.
const killedRenderWait = 100 * time.Millisecond

// subagentStartCap bounds the subagent orientation block.
const subagentStartCap = 2500

// subagentStartTimeout bounds the wait for a cache-miss render; past it the
// subagent gets the directories without hubs, and the background render fills
// the cache for later.
const subagentStartTimeout = 3 * time.Second

// renderSubagentBlock renders the orientation block; tests replace it.
var renderSubagentBlock = func(ctx context.Context, root string) (string, error) {
	within(ctx, func() []scanner.FileInfo { return RefreshAutoConfig(root) })
	view := scanTreeView(ctx, root, config.Load(root))
	if view != nil {
		view.addHubs(ctx)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if view == nil {
		return "", errors.New("scan failed")
	}
	return subagentBlock(view), nil
}

// renderSubagentFallback is the block without hubs, which needs no dependency
// graph, or the top-level entries when even the scan outlasts ctx. Both say
// what is missing. Tests replace it.
var renderSubagentFallback = func(ctx context.Context, root string) string {
	cfg := config.Load(root)
	if view := scanTreeView(ctx, root, cfg); view != nil {
		return subagentBlock(view)
	}
	header := "📍 codemap orientation:\n" + topLevelNotice
	return header + cutAtLine(topLevelEntries(root, cfg), subagentStartCap-len(header), "")
}

func subagentBlock(view *treeView) string {
	header := "📍 codemap orientation: top-level directories (⭐️ marks hubs), then the hub list. Run `codemap .` for the full tree.\n"
	return fitSubagentStart(header, view.at(1, treeLeanDirsOnly), subagentStartCap)
}

// hookSubagentStart orients a subagent, which never gets SessionStart: the
// top-level directories with hub marks, then the hub list. The payload's cwd
// wins over the process cwd because a worktree-isolated subagent runs elsewhere.
// ponytail: cached per HEAD, so a new top-level directory shows only after
// the next commit; key on a tree listing hash if that ever matters.
func hookSubagentStart(root string, budget time.Duration) error {
	started := time.Now()
	stdinCtx, cancel := context.WithTimeout(context.Background(), min(hookStdinWait, budget/2))
	defer cancel()
	var payload struct {
		Cwd string `json:"cwd"`
	}
	if input, err := readHookPayload(stdinCtx); err == nil && json.Unmarshal(input, &payload) == nil && payload.Cwd != "" {
		root = payload.Cwd
	}
	resolved, found, err := ResolveNearestGitRoot(root)
	if err != nil || !found {
		return nil
	}
	if root, err = ValidateProjectPath(resolved); err != nil {
		return err
	}
	if config.Load(root).HookOff("subagent-start") {
		return nil
	}
	fmt.Print(subagentStartBlock(root, budget-time.Since(started)))
	return nil
}

// fitSubagentStart keeps the tree's trailer (legend, hubs, Next) whole and
// cuts the directory lines to fit, ending them with a count of what was cut.
func fitSubagentStart(header, tree string, maxBytes int) string {
	split := len(tree)
	for _, marker := range []string{treeHubLegend, treeNoHubLegend} {
		if i := strings.Index(tree, marker); i >= 0 && i < split {
			split = strings.LastIndex(tree[:i], "\n") + 1
		}
	}
	dirs, trailer := tree[:split], cutAtLine(tree[split:], maxBytes/2, "")
	budget := maxBytes - len(header) - len(trailer)
	if len(dirs) <= budget {
		return header + dirs + trailer
	}
	lines := strings.SplitAfter(strings.TrimSuffix(dirs, "\n"), "\n")
	marker := func(n int) string { return fmt.Sprintf("... %d more directories\n", n) }
	kept, used := 0, 0
	for kept < len(lines) && used+len(lines[kept])+len(marker(len(lines))) <= budget {
		used += len(lines[kept])
		kept++
	}
	return header + strings.Join(lines[:kept], "") + marker(len(lines)-kept) + trailer
}

// Lean levels shed a tree's extras to fit a hook's cap: "" sheds nothing, "1"
// cuts the hub list to three, "2" also drops line counts. treeLeanDirsOnly
// keeps only directory lines and the full hub list, with no line counts.
const treeLeanDirsOnly = "dirs"

// Markers of the tree's own hub trailer (render/tree_compact.go).
const (
	treeHubLegend   = "⭐️ ←N = "
	treeNoHubLegend = "No ⭐️ hub marks:"
)

// pickTreeLean returns the richest lean level whose render fits budget. When
// none does, fits is false and the tree has to give up files or depth.
func pickTreeLean(render func(lean string) string, budget int) (lean string, fits bool) {
	for _, level := range []string{"", "1", "2"} {
		if len(render(level)) <= budget {
			return level, true
		}
	}
	return "2", false
}

// sessionStartOutputCap is the whole session-start budget; CODEMAP_HOOK_OUTPUT_CAP
// overrides it for hosts with a different limit.
func sessionStartOutputCap() int {
	if n, err := strconv.Atoi(os.Getenv("CODEMAP_HOOK_OUTPUT_CAP")); err == nil && n > 0 {
		return n
	}
	return limits.MaxHookOutputBytes
}

// fitSessionStart assembles header, tree and trailer within maxBytes. The
// trailer (hubs, diff, handoff) is reserved first, capped at half the budget;
// the tree then drops depth until it fits, and is cut at a line as a last resort.
func fitSessionStart(header, trailer string, depth, structureBudget, maxBytes int, renderTree func(depth int) string) string {
	trailer = cutAtLine(trailer, maxBytes/2, "... (truncated to fit the hook output cap)\n")
	treeBudget := maxBytes - len(header) - len(trailer)
	if structureBudget < treeBudget {
		treeBudget = structureBudget
	}
	notice := func(depth int) string {
		return fmt.Sprintf("(tree limited to depth %d to fit the %d-char hook cap; run `codemap .` for the full tree)\n\n", depth, maxBytes)
	}

	// Header and notice are uncapped, so a tiny cap can still overflow; the
	// final cut makes maxBytes a hard ceiling.
	fit := func(tree, notice string) string {
		return cutAtLine(header+tree+notice+trailer, maxBytes, "")
	}
	tree := renderTree(depth)
	if len(tree) <= treeBudget {
		return fit(tree, "")
	}
	for depth > 1 {
		depth--
		tree = renderTree(depth)
		if len(tree)+len(notice(depth)) <= treeBudget {
			return fit(tree, notice(depth))
		}
	}
	n := notice(depth)
	if len(n) > treeBudget {
		n = ""
	}
	return fit(cutAtLine(tree, treeBudget-len(n), ""), n)
}

// cutAtLine returns s if it fits in maxBytes, otherwise its longest prefix
// of whole lines that leaves room for suffix, followed by suffix.
func cutAtLine(s string, maxBytes int, suffix string) string {
	if len(s) <= maxBytes {
		return s
	}
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		return ""
	}
	return s[:strings.LastIndex(s[:limit], "\n")+1] + suffix
}

// showDiffVsMain shows files changed on this branch vs the default branch.
// For large/unknown repos, uses lightweight git output to avoid expensive scans.
func showDiffVsMain(ctx context.Context, root string, fileCount int, fileCountKnown, graphReady bool, projCfg config.ProjectConfig) {
	const notRead = "\n📝 Changes on this branch: not read within the hook's time limit; run `codemap --diff`"
	branch, ok := gitCurrentBranch(ctx, root)
	if !ok {
		if ctx.Err() != nil {
			fmt.Println(notRead)
		}
		return
	}
	if branch == "main" || branch == "master" {
		return // No diff to show on the default branch
	}
	base := scanner.DefaultBaseRef(ctx, root)
	if ctx.Err() != nil {
		fmt.Println(notRead) // a lookup that ctx stopped answers "main", which may not exist
		return
	}
	if branch == strings.TrimPrefix(base, "origin/") {
		return
	}

	// Run codemap --diff to show changes
	exe, err := os.Executable()
	if err != nil {
		return
	}

	fmt.Println()
	fmt.Printf("📝 Changes on branch '%s' vs %s:\n", branch, base)

	const notReady = "   (impact analysis not ready within the hook's time limit; run `codemap --diff` for it)"
	// Unknown file count means the scan was not ready.
	// Use cheap git-based output in that case to avoid startup blowups.
	if shouldUseLightweightDiff(fileCount, fileCountKnown) {
		if fileCountKnown {
			fmt.Printf("   (impact analysis skipped: %d files is above the %d-file graph limit; run `codemap --diff` for it)\n", fileCount, limits.LargeRepoFileCount)
		} else {
			fmt.Println(notReady)
		}
		showLightweightDiff(ctx, root, base)
		return
	}

	// Impact comes from the same graph the hubs do. If that was not ready, a
	// second build of it next to the first will not be either.
	if !graphReady {
		fmt.Println(notReady)
		showLightweightDiff(ctx, root, base)
		return
	}

	// Run codemap --diff to show richer impact analysis on manageable repos.
	diffBudget := projCfg.DiffOutputBytes()
	args := projectpath.PrependSetupRootArgs("--diff")
	if len(projCfg.Only) > 0 {
		args = append(args, "--only", strings.Join(projCfg.Only, ","))
	}
	if len(projCfg.Exclude) > 0 {
		args = append(args, "--exclude", strings.Join(projCfg.Exclude, ","))
	}
	args = append(args, root)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), DiffDaemonGraphEnv+"=1")
	cmd.WaitDelay = killedRenderWait
	captureLimit := diffBudget + diffCaptureSlackBytes
	if captureLimit < diffBudget {
		captureLimit = diffBudget
	}
	buf := newCappedStringWriter(captureLimit)
	cmd.Stdout = buf
	cmd.Stderr = os.Stderr
	cmd.Run()
	if ctx.Err() != nil {
		fmt.Println(notReady)
		showLightweightDiff(ctx, root, base)
		return
	}

	output := buf.String()
	if len(output) > diffBudget || buf.Truncated() {
		output = limits.TruncateAtLineBoundary(
			output,
			diffBudget,
			"\n\n... (diff output truncated, run `codemap --diff` for full output)\n",
		)
	}
	fmt.Print(output)
}

func shouldSkipHubAnalysis(fileCount int, fileCountKnown bool) bool {
	return fileCountKnown && fileCount > limits.LargeRepoFileCount
}

func shouldUseLightweightDiff(fileCount int, fileCountKnown bool) bool {
	return !fileCountKnown || fileCount > limits.LargeRepoFileCount
}

func showLightweightDiff(ctx context.Context, root, base string) {
	// Also the fallback once ctx has ended, so it gets a moment of its own.
	ctx, cancel := lastMoment(ctx)
	defer cancel()
	cmd := gitWithin(ctx, "diff", "--name-only", base+"...HEAD", "--")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		fmt.Println("   (unable to read git diff)")
		return
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		fmt.Println("   No files changed")
		return
	}

	const maxShown = 20
	for i, line := range lines {
		if i >= maxShown {
			fmt.Printf("   ... and %d more files\n", len(lines)-maxShown)
			break
		}
		fmt.Printf("   • %s\n", line)
	}
}

// getLastSessionEvents reads events.log for previous session context
func getLastSessionEvents(root string) []string {
	codemapDir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return nil
	}
	eventsFile := filepath.Join(codemapDir, "events.log")
	f, err := runtimefile.OpenRead(eventsFile)
	if err != nil {
		return nil
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return nil
	}

	readBytes := info.Size()
	maxTail := int64(limits.MaxEventLogReadBytes)
	if maxTail > 0 && readBytes > maxTail {
		readBytes = maxTail
	}
	if readBytes <= 0 {
		return nil
	}
	start := info.Size() - readBytes

	buf := make([]byte, int(readBytes))
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return nil
	}
	if n == 0 {
		return nil
	}

	text := string(buf[:n])
	if start > 0 {
		if idx := strings.IndexByte(text, '\n'); idx >= 0 && idx+1 < len(text) {
			text = text[idx+1:]
		}
	}

	lines := strings.Split(text, "\n")
	if len(lines) == 0 {
		return nil
	}

	// Get last 20 non-empty lines
	var recent []string
	for i := len(lines) - 1; i >= 0 && len(recent) < 20; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			recent = append([]string{lines[i]}, recent...)
		}
	}
	return recent
}

// showLastSessionContext displays what was worked on in previous session
func showLastSessionContext(root string, events []string) {
	// Extract unique files from events
	files := make(map[string]string) // file -> last operation
	for _, line := range events {
		parts := strings.Split(line, "|")
		if len(parts) >= 3 {
			op := strings.TrimSpace(parts[1])
			file := strings.TrimSpace(parts[2])
			if file != "" && op != "" {
				files[file] = op
			}
		}
	}

	if len(files) == 0 {
		return
	}

	// Fix atomic save artifacts: editors often do write-to-temp + rename,
	// which fsnotify sees as REMOVE. If file still exists, it was edited.
	for file, op := range files {
		if strings.EqualFold(op, "REMOVE") || strings.EqualFold(op, "RENAME") {
			if _, err := os.Stat(filepath.Join(root, file)); err == nil {
				files[file] = "edited"
			}
		}
	}

	fmt.Println()
	fmt.Println("🕐 Last session worked on:")
	orderedFiles := make([]string, 0, len(files))
	for file := range files {
		orderedFiles = append(orderedFiles, file)
	}
	sort.Strings(orderedFiles)

	for i, file := range orderedFiles {
		op := files[file]
		if i >= 5 {
			fmt.Printf("   ... and %d more files\n", len(files)-5)
			break
		}
		fmt.Printf("   • %s (%s)\n", file, strings.ToLower(op))
	}
}

func getRecentHandoff(root string) *handoff.Artifact {
	artifact, err := handoff.ReadLatest(root)
	if err != nil || artifact == nil {
		return nil
	}
	if time.Since(artifact.GeneratedAt) > 24*time.Hour {
		return nil
	}
	return artifact
}

func handoffHasChangedFiles(artifact *handoff.Artifact) bool {
	if artifact == nil {
		return false
	}
	return len(artifact.Delta.Changed) > 0 || len(artifact.ChangedFiles) > 0
}

func handoffMatchesBranch(artifact *handoff.Artifact, currentBranch string, branchKnown bool) bool {
	if artifact == nil || !branchKnown {
		return false
	}
	return strings.TrimSpace(artifact.Branch) == strings.TrimSpace(currentBranch)
}

func gitCurrentBranch(ctx context.Context, root string) (string, bool) {
	cmd := gitWithin(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" {
		return "", false
	}
	return branch, true
}

func showRecentHandoffSummary(artifact *handoff.Artifact) {
	if artifact == nil {
		return
	}
	summary := handoff.RenderCompact(artifact, 5)
	if summary == "" {
		return
	}

	if len(summary) > limits.MaxHandoffCompactBytes {
		summary = limits.TruncateAtLineBoundary(
			summary,
			limits.MaxHandoffCompactBytes,
			"\n   ... (handoff summary truncated)\n",
		)
	}

	fmt.Println()
	fmt.Println("🤝 Recent handoff:")
	fmt.Print(summary)
}

// startDaemon launches the watch daemon in background
func startDaemon(root string) {
	exe, err := hookExecutablePath()
	if err != nil {
		return
	}
	args := projectpath.PrependSetupRootArgs("watch", "start", root)
	cmd := hookExecCommand(exe, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	cmd.Start()
	// Give daemon a moment to initialize
	daemonStartupPause(200 * time.Millisecond)
}

// hookPreEdit warns before editing hub files (reads JSON from stdin)
func hookPreEdit(root string) error {
	filePaths, err := extractFilePathsFromStdin()
	if err != nil || len(filePaths) == 0 {
		return nil // silently skip if no file path
	}
	for _, filePath := range filePaths {
		if err := checkFileImportersWithPhase(root, filePath, "before"); err != nil {
			return err
		}
	}
	return nil
}

// hookPostEdit shows impact after editing (reads JSON from stdin)
func hookPostEdit(root string) error {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil
	}
	filePaths := parseHookFilePaths(input)
	if len(filePaths) == 0 {
		return nil
	}

	// Record provenance: these writes came from an agent tool call, which is
	// the signal the watch daemon can't observe on its own.
	sessionID := sessionIDFromHookInput(input)
	now := time.Now()
	for _, filePath := range filePaths {
		_ = recordAgentEdit(root, sessionID, filePath, now)
	}

	for _, filePath := range filePaths {
		if err := checkFileImportersWithPhase(root, filePath, "after"); err != nil {
			return err
		}
	}
	return nil
}

// emitHookContext runs fn with stdout captured and re-emits whatever it
// printed as one hook JSON envelope. With alwaysEmit, an empty capture
// still produces exactly one envelope, the no-op {"continue": true}, which
// carries no context and is valid under the common hook-output schema;
// without it, an empty capture stays silent.
func emitHookContext(event string, fn func() error, alwaysEmit bool) error {
	output, err := captureStdout(fn)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(output)) == 0 {
		if !alwaysEmit {
			return nil
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"continue": true})
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     event,
			"additionalContext": output,
		},
	})
}

// captureStdout runs fn with os.Stdout redirected and returns what it printed.
func captureStdout(fn func() error) (string, error) {
	original := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		return "", err
	}
	type readResult struct {
		output []byte
		err    error
	}
	readDone := make(chan readResult, 1)
	go func() {
		output, readErr := io.ReadAll(reader)
		readDone <- readResult{output: output, err: readErr}
	}()
	os.Stdout = writer
	callErr := fn()
	closeErr := writer.Close()
	os.Stdout = original
	result := <-readDone
	_ = reader.Close()
	if callErr != nil {
		return "", callErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return string(result.output), result.err
}

// hookPromptSubmit analyzes user prompt with code intelligence and shows context
func hookPromptSubmit(root string) error {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil
	}

	// Extract prompt from JSON
	var data map[string]interface{}
	if err := json.Unmarshal(input, &data); err != nil {
		return nil
	}

	prompt, ok := data["prompt"].(string)
	if !ok || prompt == "" {
		return nil
	}
	touchSessionLease(root, sessionIDFromHookInput(input))

	projCfg := config.Load(root)
	topK := projCfg.RoutingTopKOrDefault()
	info := getValidatedHubInfo(root)

	// Extract mentioned files and classify intent
	filesMentioned := extractMentionedFiles(prompt, topK)
	if info != nil {
		filesMentioned = resolveValidatedHookFiles(root, filesMentioned, projCfg)
	}
	// The cached graph has no content fingerprint, so it cannot support a
	// risk verdict after an in-place source edit.
	intent := classifyIntent(prompt, filesMentioned, nil, projCfg)

	// Emit structured intent marker (machine-readable for tools) only when the
	// classification is trustworthy — a zero/low-confidence category is a
	// guess, and downstream advice derived from it misleads the agent.
	if intent.Confidence >= intentConfidenceFloor {
		emitIntentMarker(intent)
	}

	// Human-readable file context (backwards compatible)
	var output []string
	if info != nil {
		for _, file := range filesMentioned {
			if importers := info.Importers[file]; len(importers) > 0 {
				if scanner.CountHubImporters(importers) >= scanner.HubThreshold {
					output = append(output, fmt.Sprintf("   ⚠️  %s is a HUB (imported by %s)", file, filesText(len(importers))))
				} else {
					output = append(output, fmt.Sprintf("   📍 %s (imported by %s)", file, filesText(len(importers))))
				}
			}
		}
	}

	if len(output) > 0 {
		fmt.Println()
		fmt.Println("📍 Context for mentioned files:")
		for _, line := range output {
			fmt.Println(line)
		}
	}

	// Show suggestions from intent analysis
	if len(intent.Suggestions) > 0 {
		fmt.Println()
		fmt.Printf("💡 Suggestions (risk: %s):\n", intent.RiskLevel)
		for _, s := range intent.Suggestions {
			fmt.Printf("   • [%s] %s — %s\n", s.Type, s.Target, s.Reason)
		}
	}

	showRouteSuggestions(prompt, projCfg, topK)

	// Match and inject relevant skills
	showMatchedSkills(root, intent)

	// Show drift warnings if configured
	if projCfg.Drift.Enabled {
		showDriftWarnings(root, projCfg.Drift, projCfg.Routing)
	}

	// Show working set and session progress
	promptSessionID := sessionIDFromHookInput(input)
	showWorkingSetSummary(root, promptSessionID)
	showSessionProgress(root, promptSessionID)

	// Write statusline state for terminal UI
	writeStatuslineState(root, intent)

	return nil
}

// writeStatuslineState writes a tiny file for the statusline to read.
func writeStatuslineState(root string, intent TaskIntent) {
	codemapDir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return
	}
	status := intent.Category
	if intent.RiskLevel != "low" {
		status += " " + intent.RiskLevel
	}
	_ = runtimefile.WriteAtomic(filepath.Join(codemapDir, "status"), []byte(status), 0o600)
}

// emitIntentMarker outputs a structured JSON comment for machine consumption.
func emitIntentMarker(intent TaskIntent) {
	data, err := json.Marshal(intent)
	if err != nil {
		return
	}
	fmt.Printf("<!-- codemap:intent %s -->\n", string(data))
}

// showMatchedSkills loads the skill index, matches against intent, and emits
// a compact marker. Skill bodies are pull-based (via `codemap skill show` or
// the get_skill MCP tool) to avoid context bloat on every prompt.
func showMatchedSkills(root string, intent TaskIntent) {
	idx, err := skills.LoadSkills(root)
	if err != nil || idx == nil || len(idx.Skills) == 0 {
		return
	}

	// Detect languages from mentioned files
	var langs []string
	langSeen := make(map[string]bool)
	for _, f := range intent.Files {
		lang := scanner.DetectLanguage(f)
		if lang != "" && !langSeen[lang] {
			langSeen[lang] = true
			langs = append(langs, lang)
		}
	}

	matches := idx.MatchSkills(intent.Category, intent.Files, langs, 3)
	matches = injectConfigSetupSkill(root, idx, matches)
	if len(matches) == 0 {
		return
	}

	// Emit structured marker only — no bodies (pull-based, not push-based)
	type skillRef struct {
		Name   string `json:"name"`
		Score  int    `json:"score"`
		Reason string `json:"reason"`
	}
	var refs []skillRef
	for _, m := range matches {
		refs = append(refs, skillRef{Name: m.Skill.Meta.Name, Score: m.Score, Reason: m.Reason})
	}
	if data, err := json.Marshal(refs); err == nil {
		fmt.Printf("<!-- codemap:skills %s -->\n", string(data))
	}

	// Compact human-readable hint with retrieval instruction
	names := make([]string, len(refs))
	for i, r := range refs {
		names[i] = r.Name
	}
	fmt.Printf("Skills matched: %s — run `codemap skill show <name>`%s for guidance\n", strings.Join(names, ", "), mcpToolHint(root)("codemap skill show <name>"))
}

// setupNeedsAttention is config.AssessSetup gated for #224 and #184: a
// project that never ran setup (no .codemap/ directory) is not asked to
// finish it on every prompt; only a set-up project missing its config is.
func setupNeedsAttention(root string) (config.SetupAssessment, bool) {
	assessment := config.AssessSetup(root)
	if !assessment.NeedsAttention() {
		return assessment, false
	}
	if assessment.State == config.SetupStateMissing && !projectpath.IsSetUp(root) {
		return assessment, false
	}
	return assessment, true
}

func injectConfigSetupSkill(root string, idx *skills.SkillIndex, matches []skills.MatchResult) []skills.MatchResult {
	assessment, needs := setupNeedsAttention(root)
	if !needs {
		return matches
	}

	skill, ok := idx.ByName["config-setup"]
	if !ok || skill == nil {
		return matches
	}
	for _, match := range matches {
		if match.Skill != nil && match.Skill.Meta.Name == "config-setup" {
			return matches
		}
	}

	reason := "config:" + string(assessment.State)
	if len(assessment.Reasons) > 0 {
		reason = reason + " " + assessment.Reasons[0]
	}

	injected := skills.MatchResult{
		Skill:  skill,
		Score:  100,
		Reason: reason,
	}
	matches = append([]skills.MatchResult{injected}, matches...)
	if len(matches) > 3 {
		matches = matches[:3]
	}
	return matches
}

func showConfigSetupHint(root string) {
	assessment, needs := setupNeedsAttention(root)
	if !needs {
		return
	}

	type configHint struct {
		State   string   `json:"state"`
		Reasons []string `json:"reasons,omitempty"`
	}
	if data, err := json.Marshal(configHint{
		State:   string(assessment.State),
		Reasons: assessment.Reasons,
	}); err == nil {
		fmt.Printf("<!-- codemap:config %s -->\n", string(data))
	}

	// The agent was started for the user's task, not for this.
	fmt.Println("codemap's config for this repo is missing or untuned. That does not block your task; offer to tune it if codemap's output is noisy.")
	for _, reason := range assessment.Reasons {
		fmt.Printf("   • %s\n", reason)
	}
	fmt.Println("How: codemap skill show config-setup" + mcpToolHint(root)("codemap skill show config-setup"))
	fmt.Println()
}

// showDriftWarnings checks and displays documentation drift warnings.
func showDriftWarnings(root string, cfg config.DriftConfig, routing config.RoutingConfig) {
	warnings := CheckDrift(root, cfg, routing)
	if len(warnings) == 0 {
		return
	}

	fmt.Println()
	fmt.Println("📖 Doc drift warnings:")
	for _, w := range warnings {
		fmt.Printf("   ⚠️  %s: %s\n", w.Subsystem, w.Reason)
	}
}

// showWorkingSetSummary displays session activity from daemon state, split by
// provenance: files this agent actually edited (recorded by the post-edit
// hook) versus files that merely changed on disk (git merges, checkouts,
// generated output). The daemon alone can't tell those apart, so without
// agent-edit records the output says "changed on disk" instead of claiming an
// agent working set that may be merge churn.
func showWorkingSetSummary(root, sessionID string) {
	state := watch.ReadState(root)
	if state == nil || state.WorkingSet == nil || state.WorkingSet.Size() == 0 {
		return
	}

	ws := state.WorkingSet
	hot := ws.HotFiles(5)
	if len(hot) == 0 {
		return
	}

	agentPaths := loadAgentEdits(root, time.Now().Add(-agentEditRecency)).paths
	if len(agentPaths) == 0 {
		fmt.Println()
		fmt.Printf("💾 Files changed on disk: %d (no agent edits recorded this session)\n", ws.Size())
		for _, wf := range hot {
			fmt.Printf("   • %s (%+d lines)\n", filepath.ToSlash(wf.Path), wf.NetDelta)
		}
		return
	}

	var agentFiles []*watch.WorkingFile
	for _, wf := range ws.Files {
		if agentPaths[filepath.ToSlash(wf.Path)] {
			agentFiles = append(agentFiles, wf)
		}
	}
	sort.Slice(agentFiles, func(i, j int) bool {
		return agentFiles[i].LastTouch.After(agentFiles[j].LastTouch)
	})

	hubCount := 0
	for _, wf := range agentFiles {
		if wf.IsHub {
			hubCount++
		}
	}

	fmt.Println()
	fmt.Printf("🔧 Working set: %d files", len(agentFiles))
	if hubCount > 0 {
		fmt.Printf(" (%d hubs)", hubCount)
	}
	fmt.Println()
	for i, wf := range agentFiles {
		if i >= 5 {
			break
		}
		hubStr := ""
		if wf.IsHub {
			hubStr = " ⚠️HUB"
		}
		fmt.Printf("   • %s (%d edits, %+d lines%s)\n", filepath.ToSlash(wf.Path), wf.EditCount, wf.NetDelta, hubStr)
	}
	if others := ws.Size() - len(agentFiles); others > 0 {
		fmt.Printf("   … %d other files changed on disk (not this agent's edits)\n", others)
	}
}

func extractMentionedFiles(prompt string, limit int) []string {
	if limit <= 0 {
		return nil
	}

	// Sort extensions longest-first so .cs matches before .c, .tsx before .ts
	exts := make([]string, len(promptFileExtensions))
	copy(exts, promptFileExtensions)
	sort.Slice(exts, func(i, j int) bool {
		return len(exts[i]) > len(exts[j])
	})

	var files []string
	seen := make(map[string]struct{})
	for _, ext := range exts {
		// Use word boundary (\b) to avoid .c matching inside .cs or .cpp
		pattern := regexp.MustCompile(`[a-zA-Z0-9_/.@-]+\.` + ext + `\b`)
		matches := pattern.FindAllString(prompt, -1)
		for _, match := range matches {
			if _, exists := seen[match]; exists {
				continue
			}
			seen[match] = struct{}{}
			files = append(files, match)
			if len(files) >= limit {
				return files
			}
		}
	}
	return files
}

type subsystemRouteMatch struct {
	ID           string   `json:"id"`
	Score        int      `json:"score"`
	Index        int      `json:"-"`
	Docs         []string `json:"docs,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
}

func matchSubsystemRoutes(prompt string, cfg config.ProjectConfig, topK int) []subsystemRouteMatch {
	if topK <= 0 || cfg.RoutingStrategyOrDefault() != "keyword" {
		return nil
	}

	promptLower := strings.ToLower(prompt)
	var matches []subsystemRouteMatch
	for index, subsystem := range cfg.Routing.Subsystems {
		score := 0
		for _, keyword := range subsystem.Keywords {
			keyword = strings.TrimSpace(strings.ToLower(keyword))
			if keyword != "" && strings.Contains(promptLower, keyword) {
				score++
			}
		}
		for _, pathHint := range subsystem.Paths {
			pathHint = strings.TrimSpace(strings.ToLower(pathHint))
			if pathHint != "" && strings.Contains(promptLower, pathHint) {
				score++
			}
		}
		if score <= 0 {
			continue
		}

		id := strings.TrimSpace(subsystem.ID)
		if id == "" {
			id = "(unnamed)"
		}
		matches = append(matches, subsystemRouteMatch{
			ID:           id,
			Score:        score,
			Index:        index,
			Docs:         subsystem.Docs,
			Agents:       subsystem.Agents,
			Instructions: subsystem.Instructions,
		})
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Score == matches[j].Score {
			if matches[i].ID == matches[j].ID {
				return matches[i].Index < matches[j].Index
			}
			return matches[i].ID < matches[j].ID
		}
		return matches[i].Score > matches[j].Score
	})
	if len(matches) > topK {
		matches = matches[:topK]
	}
	return matches
}

func showRouteSuggestions(prompt string, cfg config.ProjectConfig, topK int) {
	matches := matchSubsystemRoutes(prompt, cfg, topK)
	if len(matches) == 0 {
		return
	}

	// Emit structured JSON marker for machine consumption
	emitRouteMarker(matches)

	// Human-readable output (backwards compatible)
	fmt.Println()
	fmt.Println("📚 Suggested context routes:")
	for _, match := range matches {
		line := fmt.Sprintf("   • %s (score=%d)", match.ID, match.Score)
		if len(match.Docs) > 0 {
			line += fmt.Sprintf(" docs=%s", strings.Join(match.Docs, ", "))
		}
		if len(match.Agents) > 0 {
			line += fmt.Sprintf(" agents=%s", strings.Join(match.Agents, ", "))
		}
		fmt.Println(line)

		// Show subsystem instructions if available (handle multi-line)
		if match.Instructions != "" {
			instrLines := strings.Split(match.Instructions, "\n")
			for i, il := range instrLines {
				if i == 0 {
					fmt.Printf("     📝 %s\n", il)
				} else {
					fmt.Printf("        %s\n", il)
				}
			}
		}
	}
}

// emitRouteMarker outputs structured JSON for matched routes.
func emitRouteMarker(matches []subsystemRouteMatch) {
	data, err := json.Marshal(matches)
	if err != nil {
		return
	}
	fmt.Printf("<!-- codemap:routes %s -->\n", string(data))
}

// showSessionProgress reports what this agent session actually edited (from
// post-edit hook records). Daemon events cover everything that changed on disk
// — merges, checkouts, generated files — so they only back an honest
// "disk activity" fallback, never an "edited" claim.
func showSessionProgress(root, sessionID string) {
	edits := loadAgentEdits(root, time.Now().Add(-agentEditRecency))
	if sessionPaths := edits.bySession[sessionID]; len(sessionPaths) > 0 {
		info := getHubInfo(root)
		hubEdits := 0
		for path := range sessionPaths {
			if info != nil && info.isHub(path) {
				hubEdits++
			}
		}
		fmt.Println()
		fmt.Printf("📊 Session so far: %d files edited", len(sessionPaths))
		if hubEdits > 0 {
			fmt.Printf(", %d hub edits", hubEdits)
		}
		fmt.Println()
		return
	}

	state := watch.ReadState(root)
	if state == nil || len(state.RecentEvents) == 0 {
		return
	}
	changed := make(map[string]bool)
	for _, e := range state.RecentEvents {
		changed[e.Path] = true
	}
	if len(changed) == 0 {
		return
	}
	fmt.Println()
	fmt.Printf("📊 Recent disk activity: %d files changed\n", len(changed))
}

// hookPreCompact saves hub state before context compaction
func hookPreCompact(root string) error {
	codemapDir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return err
	}

	info := getHubInfo(root)
	if info == nil || len(info.Hubs) == 0 {
		return nil
	}

	// Write hub state
	hubsFile := filepath.Join(codemapDir, "hubs.txt")
	var hubs strings.Builder
	fmt.Fprintf(&hubs, "# Hub files at %s\n", time.Now().Format(time.RFC3339))
	for _, hub := range info.Hubs {
		fmt.Fprintln(&hubs, hub)
	}
	if err := runtimefile.WriteAtomic(hubsFile, []byte(hubs.String()), 0o600); err != nil {
		return err
	}

	fmt.Println()
	fmt.Printf("💾 Saved hub state to %s before compact\n", hubsFile)
	fmt.Printf("   (%d hub files tracked)\n", len(info.Hubs))
	fmt.Println()

	return nil
}

// hookSessionStop summarizes what changed in the session and stops the daemon
func hookSessionStop(root string) error {
	return hookSessionStopContext(context.Background(), root, os.Stdout)
}

func hookSessionStopContext(ctx context.Context, root string, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID, err := hookSessionIDFromStdinContext(ctx)
	if err != nil {
		return err
	}
	flushCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	state, flushErr := watch.FlushState(flushCtx, root)
	cancel()
	if flushErr != nil {
		state = watch.ReadState(root)
		fmt.Fprintln(out, "warning: session summary may be incomplete")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// The snapshot predates cleanup. Keep the summary and handoff even if
	// the stop failed, but still signal that failure to the caller.
	stopErr := finishSessionDaemonContext(ctx, root, sessionID)
	if err := ctx.Err(); err != nil {
		return err
	}
	summaryErr := writeSessionSummaryContext(ctx, root, out, state)
	// The entry points ignore unavailable state. Don't let an unwritable
	// handoff hide a separate failure to stop the daemon.
	if stopErr != nil && hookStateUnavailable(summaryErr) {
		return stopErr
	}
	return errors.Join(stopErr, summaryErr)
}

func writeSessionSummaryContext(ctx context.Context, root string, out io.Writer, state *watch.State) error {
	fmt.Fprintln(out)
	fmt.Fprintln(out, "📊 Session Summary")
	fmt.Fprintln(out, "==================")

	// Show timeline from daemon events (if available)
	if state != nil && len(state.RecentEvents) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Edit Timeline:")

		// Calculate stats
		totalDelta := 0
		fileEdits := make(map[string]int) // file -> edit count
		hubEdits := 0

		for _, e := range state.RecentEvents {
			totalDelta += e.Delta
			fileEdits[e.Path]++
			if e.IsHub {
				hubEdits++
			}
		}

		// Show last 10 events
		events := state.RecentEvents
		start := 0
		if len(events) > 10 {
			start = len(events) - 10
			fmt.Fprintf(out, "  ... %d earlier events\n", start)
		}

		for _, e := range events[start:] {
			deltaStr := ""
			if e.Delta > 0 {
				deltaStr = fmt.Sprintf(" +%d", e.Delta)
			} else if e.Delta < 0 {
				deltaStr = fmt.Sprintf(" %d", e.Delta)
			}

			hubStr := ""
			if e.IsHub {
				hubStr = " ⚠️HUB"
			}

			fmt.Fprintf(out, "  %s %-6s %s%s%s\n",
				e.Time.Format("15:04:05"),
				e.Op,
				e.Path,
				deltaStr,
				hubStr,
			)
		}

		// Show stats
		fmt.Fprintln(out)
		fmt.Fprintf(out, "Stats: %d events, %d files touched, %+d lines",
			len(state.RecentEvents), len(fileEdits), totalDelta)
		if hubEdits > 0 {
			fmt.Fprintf(out, ", %d hub edits", hubEdits)
		}
		fmt.Fprintln(out)
	} else {
		// Fallback to git diff if no daemon events
		gitCmd := exec.CommandContext(ctx, "git", "diff", "--name-only")
		gitCmd.Dir = root
		output, err := gitCmd.Output()
		if err != nil {
			fmt.Fprintln(out, "No changes tracked.")
			return nil
		}

		modified := strings.TrimSpace(string(output))
		if modified == "" {
			fmt.Fprintln(out, "No files modified.")
			return nil
		}

		info := getHubInfo(root)

		fmt.Fprintln(out)
		fmt.Fprintln(out, "Files modified:")
		lineScanner := bufio.NewScanner(strings.NewReader(modified))
		count := 0
		for lineScanner.Scan() {
			file := lineScanner.Text()
			count++
			if count > 10 {
				fmt.Fprintln(out, "  ... and more")
				break
			}

			if info != nil && info.isHub(file) {
				importers := len(info.Importers[file])
				fmt.Fprintf(out, "  ⚠️  %s (HUB - imported by %d files)\n", file, importers)
			} else {
				fmt.Fprintf(out, "  • %s\n", file)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) >= 250*time.Millisecond {
		if err := writeSessionHandoffContext(ctx, root, state); err != nil {
			return err
		}
		fmt.Fprintln(out, "🤝 Saved handoff to "+handoff.LatestPath(root))
	}

	fmt.Fprintln(out)
	return ctx.Err()
}

func writeSessionHandoffContext(ctx context.Context, root string, state *watch.State) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	baseRef := resolveHandoffBaseRefContext(ctx, root)
	artifact, err := handoff.Build(root, handoff.BuildOptions{
		Context: ctx,
		State:   state,
		BaseRef: baseRef,
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Record this agent session in handoff history
	agentEntry := handoff.AgentEntry{
		AgentID:   detectAgentID(),
		StartedAt: sessionStartTime(state),
		EndedAt:   time.Now(),
	}
	if state != nil {
		seen := make(map[string]bool)
		for _, e := range state.RecentEvents {
			if !seen[e.Path] {
				seen[e.Path] = true
				agentEntry.FilesEdited = append(agentEntry.FilesEdited, e.Path)
			}
		}
	}

	// Carry over history from previous artifact and append current session
	if prev, err := handoff.ReadLatest(root); err == nil && prev != nil {
		artifact.AgentHistory = prev.AgentHistory
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	artifact.AgentHistory = append(artifact.AgentHistory, agentEntry)

	// Cap history to last 20 entries
	if len(artifact.AgentHistory) > 20 {
		artifact.AgentHistory = artifact.AgentHistory[len(artifact.AgentHistory)-20:]
	}

	return handoff.WriteLatest(root, artifact)
}

// detectAgentID returns the current AI agent based on environment signals.
func detectAgentID() string {
	// The hook entrypoint records the agent named on its command line; it
	// wins over environment inherited from whichever agent launched this one.
	switch os.Getenv("CODEMAP_HOOK_AGENT") {
	case "claude":
		return "claude-code"
	case "codex":
		return "codex"
	}
	// Claude Code sets CLAUDE_CODE=1
	if os.Getenv("CLAUDE_CODE") == "1" || os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "" {
		return "claude-code"
	}
	// Codex sets CODEX=1
	if os.Getenv("CODEX") == "1" {
		return "codex"
	}
	// Cursor sets CURSOR_SESSION_ID
	if os.Getenv("CURSOR_SESSION_ID") != "" {
		return "cursor"
	}
	return "unknown"
}

// sessionStartTime estimates when this session started from daemon events.
func sessionStartTime(state *watch.State) time.Time {
	if state != nil && len(state.RecentEvents) > 0 {
		return state.RecentEvents[0].Time
	}
	return time.Now()
}

func resolveHandoffBaseRef(root string) string {
	return resolveHandoffBaseRefContext(context.Background(), root)
}

func resolveHandoffBaseRefContext(ctx context.Context, root string) string {
	if remoteDefault, ok := gitSymbolicRefContext(ctx, root, "refs/remotes/origin/HEAD"); ok && remoteDefault != "" {
		if gitRefExistsContext(ctx, root, remoteDefault) {
			return remoteDefault
		}
	}

	for _, ref := range []string{"main", "master", "trunk", "develop"} {
		if gitRefExistsContext(ctx, root, ref) {
			return ref
		}
	}

	for _, ref := range []string{"origin/main", "origin/master", "origin/trunk", "origin/develop"} {
		if gitRefExistsContext(ctx, root, ref) {
			return ref
		}
	}

	// Last-resort fallback that always exists in committed repos.
	return "HEAD"
}

func gitRefExistsContext(ctx context.Context, root, ref string) bool {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "--quiet", ref)
	cmd.Dir = root
	return cmd.Run() == nil
}

func gitSymbolicRefContext(ctx context.Context, root, ref string) (string, bool) {
	cmd := exec.CommandContext(ctx, "git", "symbolic-ref", "--quiet", "--short", ref)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		return "", false
	}
	return value, true
}

func hookSessionIDFromStdinContext(ctx context.Context) (string, error) {
	input, err := readHookPayload(ctx)
	if err != nil {
		return "", err
	}
	return sessionIDFromHookInput(input), nil
}

// readHookPayload returns the JSON object a host wrote to stdin, as soon as it
// is complete: the host may keep the pipe open. Empty or invalid input is nil;
// the only error is ctx's.
func readHookPayload(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stdin.Stat()
	if err == nil && info.Mode()&os.ModeCharDevice != 0 {
		return nil, nil
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := os.Stdin.SetReadDeadline(deadline); err == nil {
			defer os.Stdin.SetReadDeadline(time.Time{})
		}
	}
	// Pipes refuse read deadlines on Windows, so the read runs aside and the
	// context bounds it; a reader left blocked there ends with the process.
	type stdinResult struct {
		input json.RawMessage
		err   error
	}
	results := make(chan stdinResult, 1)
	stdin := os.Stdin // captured: a late reader must not race a caller swapping os.Stdin
	go func() {
		var input json.RawMessage
		err := json.NewDecoder(stdin).Decode(&input)
		results <- stdinResult{input, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-results:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(result.err, os.ErrDeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		if result.err != nil {
			return nil, nil
		}
		return result.input, nil
	}
}

// sessionIDFromHookInput extracts the agent session id from a raw hook payload.
func sessionIDFromHookInput(input []byte) string {
	var payload map[string]any
	if json.Unmarshal(input, &payload) != nil {
		return ""
	}
	for _, key := range []string{"session_id", "sessionId"} {
		if value, ok := payload[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func ensureSessionDaemon(root, sessionID string) {
	manage := func(_ int) {
		if shouldRestartDaemon(root, time.Now()) {
			stopDaemon(root)
		}
		if !hookWatchIsRunning(root) {
			startDaemon(root)
		}
	}
	if sessionID == "" || updateSessionLease(root, sessionID, true, time.Now(), manage) != nil {
		manage(0)
	}
}

func finishSessionDaemonContext(ctx context.Context, root, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sessionID == "" {
		return stopDaemonContext(ctx, root)
	}
	var stopErr error
	if err := updateSessionLeaseContext(ctx, root, sessionID, false, time.Now(), func(active int) {
		if active == 0 {
			stopErr = stopDaemonContext(ctx, root)
		}
	}); err != nil {
		return stopDaemonContext(ctx, root)
	}
	if stopErr != nil {
		return stopErr
	}
	return ctx.Err()
}

func sessionLeaseName(sessionID string) string {
	return fmt.Sprintf("%x.json", sha256.Sum256([]byte(detectAgentID()+"\x00"+sessionID)))
}

// touchSessionLease refreshes a lease's mtime so an active session keeps its
// daemon past sessionLeaseTTL; leases are otherwise written only at session
// start and stop, which is what DaemonShouldExit reads.
func touchSessionLease(root, sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	codemapDir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return
	}
	now := time.Now()
	_ = os.Chtimes(filepath.Join(codemapDir, "sessions", sessionLeaseName(sessionID)), now, now)
}

// DaemonShouldExit is the watch daemon's own liveness check (#155; the orphan
// class behind #227). It exits when its root is gone, when watch.pid names a
// different live daemon (this one was superseded), or when every session
// lease is older than sessionLeaseTTL. Zero leases means no hook manages this
// daemon (a manual `codemap watch`), so it is left alone.
func DaemonShouldExit(root string, now time.Time) bool {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return true
	}
	if pid, err := watch.ReadPID(root); err == nil && pid > 0 && pid != os.Getpid() {
		return true
	}
	codemapDir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return false
	}
	sessions := filepath.Join(codemapDir, "sessions")
	if runtimefile.CheckDir(sessions) != nil {
		return false
	}
	entries, err := os.ReadDir(sessions)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) <= sessionLeaseTTL {
			return false
		}
	}
	return true
}

func updateSessionLease(root, sessionID string, active bool, now time.Time, action func(int)) error {
	return updateSessionLeaseContext(context.Background(), root, sessionID, active, now, action)
}

func updateSessionLeaseContext(ctx context.Context, root, sessionID string, active bool, now time.Time, action func(int)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(sessionID) == "" {
		if action != nil {
			action(0)
		}
		return nil
	}
	codemapDir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return err
	}
	lockPath := filepath.Join(codemapDir, "sessions.lock")
	if err := acquireSessionLockContext(ctx, lockPath); err != nil {
		return err
	}
	defer os.Remove(lockPath)

	leaseDir := filepath.Join(codemapDir, "sessions")
	if err := runtimefile.EnsureDir(leaseDir); err != nil {
		return err
	}
	entries, err := os.ReadDir(leaseDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(leaseDir, entry.Name())
		info, infoErr := entry.Info()
		if infoErr == nil && now.Sub(info.ModTime()) > sessionLeaseTTL {
			_ = os.Remove(path)
		}
	}

	leasePath := filepath.Join(leaseDir, sessionLeaseName(sessionID))
	if active {
		if err := ctx.Err(); err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]any{
			"agent":      detectAgentID(),
			"updated_at": now.UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			return err
		}
		if err := runtimefile.WriteAtomic(leasePath, append(payload, '\n'), 0o600); err != nil {
			return err
		}
	} else if err := os.Remove(leasePath); err != nil && !os.IsNotExist(err) {
		return err
	}

	entries, err = os.ReadDir(leaseDir)
	if err != nil {
		return err
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			count++
		}
	}
	if action != nil {
		action(count)
	}
	return nil
}

func acquireSessionLockContext(ctx context.Context, lockPath string) error {
	deadline := time.Now().Add(sessionLockWait)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := os.Mkdir(lockPath, 0o700)
		if err == nil {
			return nil
		}
		if !os.IsExist(err) {
			return err
		}
		if info, statErr := os.Lstat(lockPath); statErr == nil && time.Since(info.ModTime()) > sessionLockStaleAfter {
			_ = os.RemoveAll(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for session lock %s", lockPath)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// stopDaemon stops the watch daemon
func stopDaemon(root string) {
	_ = stopDaemonContext(context.Background(), root)
}

func stopDaemonContext(ctx context.Context, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !hookWatchIsRunning(root) {
		return nil
	}
	exe, err := hookExecutablePath()
	if err != nil {
		return err
	}
	args := projectpath.PrependSetupRootArgs("watch", "stop", root)
	cmd := hookExecCommand(exe, args...)
	const stderrLimit = 4096
	stderr := newCappedStringWriter(stderrLimit)
	cmd.Stderr = stderr
	cmd.WaitDelay = killedRenderWait
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("codemap watch stop: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		// ErrWaitDelay alone means the command succeeded but a descendant
		// kept the stderr pipe open.
		if err == nil || errors.Is(err, exec.ErrWaitDelay) {
			return nil
		}
		detail := strings.TrimSpace(stderr.String())
		if stderr.Truncated() {
			return fmt.Errorf("codemap watch stop: %w: %q (stderr truncated at %d bytes)", err, detail, stderrLimit)
		}
		if detail == "" {
			return fmt.Errorf("codemap watch stop: %w", err)
		}
		return fmt.Errorf("codemap watch stop: %w: %q", err, detail)
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return ctx.Err()
	}
}

// extractFilePathsFromStdin reads Claude or Codex hook JSON from stdin and
// returns every edited file once, preserving patch order.
func extractFilePathsFromStdin() ([]string, error) {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, err
	}
	return parseHookFilePaths(input), nil
}

// parseHookFilePaths extracts edited file paths from a raw hook payload.
func parseHookFilePaths(input []byte) []string {
	paths, _ := parseHookFilePathsErr(input)
	return paths
}

func parseHookFilePathsErr(input []byte) ([]string, error) {
	var data map[string]interface{}
	if err := json.Unmarshal(input, &data); err != nil {
		// Try regex fallback for non-JSON or partial JSON
		re := regexp.MustCompile(`"file_path"\s*:\s*"([^"]+)"`)
		matches := re.FindAllSubmatch(input, -1)
		paths := make([]string, 0, len(matches))
		for _, match := range matches {
			if len(match) >= 2 {
				paths = appendUniquePath(paths, string(match[1]))
			}
		}
		if len(paths) > 0 {
			return paths, nil
		}
		return nil, err
	}

	// Legacy shape: some hosts put the path at the top level.
	if filePath, ok := data["file_path"].(string); ok {
		return []string{filePath}, nil
	}
	if toolInput, ok := data["tool_input"].(map[string]interface{}); ok {
		// Claude Code nests the target under tool_input: file_path for
		// Edit/Write, notebook_path for NotebookEdit. Missing these silently
		// disables agent-edit provenance and the post-edit blast-radius report,
		// because a well-formed payload parses cleanly and then matches nothing
		// (the regex fallback above only runs when Unmarshal fails).
		for _, key := range []string{"file_path", "notebook_path"} {
			if filePath, ok := toolInput[key].(string); ok {
				if paths := appendUniquePath(nil, filePath); len(paths) > 0 {
					return paths, nil
				}
			}
		}
		// Codex applies file edits through apply_patch, which stores the patch
		// text under tool_input.command rather than a path.
		if command, ok := toolInput["command"].(string); ok {
			matches := regexp.MustCompile(`(?m)^\*\*\* (?:Update|Add|Delete) File: (.+)$`).FindAllStringSubmatch(command, -1)
			paths := make([]string, 0, len(matches))
			for _, match := range matches {
				if len(match) == 2 {
					paths = appendUniquePath(paths, strings.TrimSpace(match[1]))
				}
			}
			return paths, nil
		}
	}

	return nil, nil
}

func extractFilePathFromStdin() (string, error) {
	paths, err := extractFilePathsFromStdin()
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

func appendUniquePath(paths []string, path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return paths
	}
	for _, existing := range paths {
		if existing == path {
			return paths
		}
	}
	return append(paths, path)
}

// projectRelPath returns a hook-supplied path relative to root, or false when
// it is outside root. Relative paths are taken as root-relative. The path
// counts as inside when it is spelled under root or under root's canonical
// form (/tmp vs /private/tmp); only its parent directory is canonicalised,
// so an in-repo symlink pointing outside the repo still counts as inside.
func projectRelPath(root, path string) (string, bool) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	paths := []string{path, filepath.Join(projectpath.CanonicalPath(filepath.Dir(path)), filepath.Base(path))}
	for _, r := range []string{root, projectpath.CanonicalPath(root)} {
		for _, p := range paths {
			rel, err := filepath.Rel(r, p)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return rel, true
			}
		}
	}
	return "", false
}

// checkFileImporters checks if a file is a hub and shows its importers
func checkFileImporters(root, filePath string) error {
	return checkFileImportersWithPhase(root, filePath, "")
}

func checkFileImportersWithPhase(root, filePath, phase string) error {
	filePath, inRoot := projectRelPath(root, filePath)
	if !inRoot {
		return nil
	}
	info := getHubInfo(root)
	if info == nil {
		return nil // silently skip if deps unavailable
	}

	// Graph keys are forward-slashed on every OS (scanner.keyPath).
	filePath = filepath.ToSlash(filePath)
	importers := info.Importers[filePath]
	if scanner.CountHubImporters(importers) >= scanner.HubThreshold {
		fmt.Println()
		switch phase {
		case "before":
			fmt.Printf("🛑 Before editing: %s is a hub with %d importers.\n", filePath, len(importers))
		case "after":
			fmt.Printf("⚠️  After editing: %s still fans out to %d importers.\n", filePath, len(importers))
		default:
			fmt.Printf("⚠️  HUB FILE: %s\n", filePath)
			fmt.Printf("   Imported by %d files - changes have wide impact!\n", len(importers))
		}
		if phase != "" {
			fmt.Printf("   Changes here have wide impact.\n")
		}
		fmt.Println()
		fmt.Println("   Dependents:")
		for i, imp := range importers {
			if i >= 5 {
				fmt.Printf("   ... and %d more\n", len(importers)-5)
				break
			}
			fmt.Printf("   • %s\n", imp)
		}
		fmt.Println()
	} else if len(importers) > 0 {
		fmt.Println()
		if phase == "after" {
			fmt.Printf("📍 After editing: %s\n", filePath)
		} else if phase == "before" {
			fmt.Printf("📍 Before editing: %s\n", filePath)
		} else {
			fmt.Printf("📍 File: %s\n", filePath)
		}
		fmt.Printf("   Imported by %d file(s): %s\n", len(importers), strings.Join(importers, ", "))
		fmt.Println()
	}

	// Also check if this file imports any hubs
	imports := info.Imports[filePath]
	var hubImports []string
	for _, imp := range imports {
		if info.isHub(imp) {
			hubImports = append(hubImports, imp)
		}
	}
	if len(hubImports) > 0 {
		hubs := scanner.CollapseGoPackageFiles(hubImports)
		fmt.Printf("   Imports %d hub(s): %s\n", len(hubs), strings.Join(hubs, ", "))
		fmt.Println()
	}

	return nil
}

// isHub checks if a file is a hub (has HubThreshold+ non-test importers).
func (h *hubInfo) isHub(path string) bool {
	if scanner.IsTestFile(path) {
		return false
	}
	return scanner.CountHubImporters(h.Importers[path]) >= scanner.HubThreshold
}

// findChildRepos returns subdirectories that are git repositories,
// excluding any that are listed in the parent's .gitignore.
func findChildRepos(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}

	// Check which directories are git-ignored using git check-ignore
	// This is more reliable than parsing .gitignore ourselves since it
	// handles all gitignore semantics (negation, nested, global, etc.)
	var candidates []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), ".git")); err == nil {
			candidates = append(candidates, e.Name())
		}
	}

	if len(candidates) == 0 {
		return nil
	}

	// Use git check-ignore to filter out ignored directories.
	// In non-git parents this silently fails and nothing is filtered,
	// which is correct — .gitignore is a git concept.
	args := append([]string{"check-ignore", "--"}, candidates...)
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, _ := cmd.Output()
	ignored := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			ignored[line] = true
		}
	}

	var repos []string
	for _, name := range candidates {
		if !ignored[name] {
			repos = append(repos, name)
		}
	}
	return repos
}

// minRepoBudget is the least output that makes a repository's map useful.
const minRepoBudget = 2000

// hookSessionStartMultiRepo handles meta-repos containing multiple child repos.
// Every emitted byte counts against sessionStartOutputCap, the host hook limit.
func hookSessionStartMultiRepo(ctx context.Context, root string, childRepos []string, compacted bool) error {
	exe, err := hookExecutablePath()
	if err != nil {
		return err
	}

	totalBudget := sessionStartOutputCap()
	perRepoBudget := totalBudget / len(childRepos)
	if perRepoBudget < minRepoBudget {
		// A map of the few repos that come first in the alphabet says nothing
		// about the one the session is for.
		fmt.Print(cutAtLine(fmt.Sprintf("📍 %d repositories in %s, too many to map here:\n   %s\nRun `codemap <name>` for the one you work in.\n",
			len(childRepos), filepath.Base(root), strings.Join(childRepos, "\n   ")), totalBudget, ""))
		return nil
	}
	const truncated = "\n   ... (repo output truncated)\n"
	more := func(n int) string {
		return fmt.Sprintf("   ... and %d more repos (output budget reached)\n", n)
	}

	var out strings.Builder
	fmt.Fprintf(&out, "📍 Multi-Repo Project Context:\n   %d repositories in %s\n\n", len(childRepos), filepath.Base(root))

	for i, repo := range childRepos {
		if ctx.Err() != nil {
			fmt.Fprintf(&out, "   ... and %d more repos (hook time limit reached; run `codemap .` in each)\n", len(childRepos)-i)
			break
		}
		repoPath := filepath.Join(root, repo)
		projCfg := config.Load(repoPath)
		hint, err := captureStdout(func() error {
			if !compacted {
				showConfigSetupHint(repoPath)
			}
			return nil
		})
		if err != nil {
			return err
		}

		reserve := 0
		if rest := len(childRepos) - i - 1; rest > 0 {
			reserve = len(more(rest))
		}
		budget := totalBudget - out.Len() - len(hint) - 1 - reserve - len(truncated)
		if budget > perRepoBudget {
			budget = perRepoBudget
		}
		if budget <= 0 {
			out.WriteString(more(len(childRepos) - i))
			break
		}

		depth := 2
		if projCfg.Depth > 0 {
			depth = projCfg.Depth
		}

		args := projectpath.PrependSetupRootArgs("--depth", strconv.Itoa(depth))
		if len(projCfg.Only) > 0 {
			args = append(args, "--only", strings.Join(projCfg.Only, ","))
		}
		if len(projCfg.Exclude) > 0 {
			args = append(args, "--exclude", strings.Join(projCfg.Exclude, ","))
		}
		args = append(args, repoPath)
		cmd := hookExecCommand(exe, args...)

		buf := newCappedStringWriter(budget + diffCaptureSlackBytes)
		cmd.Stdout = buf
		cmd.Stderr = os.Stderr
		if runUntil(ctx, cmd) {
			out.WriteString(hint + fmt.Sprintf("   %s: tree not ready within the hook's time limit; run `codemap %s`\n\n", repo, repo))
			continue
		}

		output := buf.String()
		if len(output) > budget || buf.Truncated() {
			output = limits.TruncateAtLineBoundary(output, budget, truncated)
		}
		out.WriteString(hint + output + "\n")
	}

	fmt.Print(cutAtLine(out.String(), totalBudget, ""))
	return nil
}

// filesText keeps counts grammatical: "1 file", "2 files".
func filesText(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}
