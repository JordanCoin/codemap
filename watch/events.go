package watch

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"codemap/internal/projectpath"
	"codemap/internal/runtimefile"
	"codemap/limits"
	"codemap/scanner"
	"codemap/topology"

	"github.com/fsnotify/fsnotify"
)

var isTopologyManifest = topology.IsManifestPath

// eventDebouncer coalesces rapid successive WRITE events for the same path.
// Non-WRITE operations are never debounced so create/remove transitions stay accurate.
type eventDebouncer struct {
	window     time.Duration
	pruneAfter time.Duration
	lastSeen   map[string]time.Time
	lastPruned time.Time
	pending    map[string]pendingWrite
}

type pendingWrite struct {
	event fsnotify.Event
	due   time.Time
}

type debounceAction uint8

const (
	debounceProcess debounceAction = iota
	debounceSkip
	debounceDefer
)

// controlRefreshWindow is how long the event loop waits for a control-event
// burst to settle before refreshing configured files once.
const controlRefreshWindow = 150 * time.Millisecond

// A checkout storm (rebase, branch switch) delivers one CREATE and one RENAME
// per touched file with no debounce, and handleEvent used to pay a git
// subprocess, a state write and a topology recompute for each one (#201).
// When more than burstThreshold source events arrive within burstDetectWindow
// the loop stops handling them one by one and queues them until burstSettle
// of quiet, or burstCeiling since the burst began, then handles the union in
// one batch: one git call, one state write, one topology pass, one graph kick.
const (
	burstThreshold    = 16                     // events within burstDetectWindow that open a burst
	burstDetectWindow = 250 * time.Millisecond // window the threshold is counted over
)

// Test seams: the storm test holds the burst open and moves the clock itself.
var (
	burstSettle  = 250 * time.Millisecond // quiet time that closes a burst
	burstCeiling = 2 * time.Second        // longest a burst may stay open before a forced flush
	arrivalClock = time.Now               // stamps each source event the loop receives
)

// burstBatch carries the per-batch results handleEvent reads instead of doing
// per-file work while a burst is being flushed. It is nil outside a flush.
type burstBatch struct {
	dirty        map[string]bool // relPath -> tracked and modified, from one git call
	wantState    bool            // a synchronous state write was requested
	wantTopology bool            // a topology recompute was requested
	invalidated  bool            // the dependency graph was invalidated
}

// isFileDirtyFn and dirtyPathsFn are seams so tests can count git calls.
var (
	isFileDirtyFn = isFileDirty
	dirtyPathsFn  = dirtyPaths
)

// daemonComputeTopology is a seam so tests can count topology recomputes.
var daemonComputeTopology = (*Daemon).computeTopology

// dirtyPaths answers isFileDirty for many paths with one git subprocess.
func dirtyPaths(root string, relPaths []string) map[string]bool {
	dirty := make(map[string]bool, len(relPaths))
	if len(relPaths) == 0 {
		return dirty
	}
	args := append([]string{"diff", "--name-only", "--"}, relPaths...)
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return dirty
	}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			dirty[filepath.FromSlash(line)] = true
		}
	}
	return dirty
}

func newEventDebouncer(window time.Duration) *eventDebouncer {
	pruneAfter := 10 * window
	if pruneAfter < time.Second {
		pruneAfter = time.Second
	}
	return &eventDebouncer{
		window:     window,
		pruneAfter: pruneAfter,
		lastSeen:   make(map[string]time.Time),
		pending:    make(map[string]pendingWrite),
	}
}

func (d *eventDebouncer) shouldSkip(event fsnotify.Event, now time.Time) bool {
	op := event.Op
	// Never debounce transitions that include create/remove/rename bits,
	// even if they also carry WRITE, so lifecycle tracking stays accurate.
	if op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 {
		return false
	}
	// Only debounce pure write events (allow CHMOD alongside WRITE).
	if op&fsnotify.Write == 0 {
		return false
	}
	allowedWriteMask := fsnotify.Write | fsnotify.Chmod
	if op&^allowedWriteMask != 0 {
		return false
	}

	last, exists := d.lastSeen[event.Name]
	d.lastSeen[event.Name] = now

	if d.lastPruned.IsZero() || now.Sub(d.lastPruned) >= d.pruneAfter {
		d.prune(now)
		d.lastPruned = now
	}

	return exists && now.Sub(last) < d.window
}

func (d *eventDebouncer) prune(now time.Time) {
	cutoff := now.Add(-d.pruneAfter)
	for path, ts := range d.lastSeen {
		if ts.Before(cutoff) {
			delete(d.lastSeen, path)
		}
	}
}

func (d *eventDebouncer) deferEvent(event fsnotify.Event, now time.Time) {
	d.pending[event.Name] = pendingWrite{event: event, due: now.Add(d.window)}
}

func (d *eventDebouncer) cancelPending(path string) {
	delete(d.pending, path)
}

func (d *eventDebouncer) takeDue(now time.Time) []fsnotify.Event {
	var events []fsnotify.Event
	for path, pending := range d.pending {
		if pending.due.After(now) {
			continue
		}
		events = append(events, pending.event)
		delete(d.pending, path)
	}
	return events
}

func (d *eventDebouncer) takeDueBeforeEvent(event fsnotify.Event, now time.Time) []fsnotify.Event {
	if event.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 {
		d.cancelPending(event.Name)
	}
	return d.takeDue(now)
}

func (d *eventDebouncer) takeAll() []fsnotify.Event {
	events := make([]fsnotify.Event, 0, len(d.pending))
	for path, pending := range d.pending {
		events = append(events, pending.event)
		delete(d.pending, path)
	}
	return events
}

func (d *eventDebouncer) nextDelay(now time.Time) (time.Duration, bool) {
	var earliest time.Time
	for _, pending := range d.pending {
		if earliest.IsZero() || pending.due.Before(earliest) {
			earliest = pending.due
		}
	}
	if earliest.IsZero() {
		return 0, false
	}
	delay := earliest.Sub(now)
	if delay < 0 {
		delay = 0
	}
	return delay, true
}

// eventLoop processes file system events
// defaultWriteDebounceWindow is how long a burst of WRITE events for one
// path is coalesced before the trailing event is processed.
const defaultWriteDebounceWindow = 100 * time.Millisecond

// writeDebounceWindow returns the daemon's configured window, or the default
// when none was set. Tests widen it so a burst of writes always lands inside
// one window regardless of how slowly the runner schedules them (#135).
func (d *Daemon) writeDebounceWindow() time.Duration {
	if d.debounceWindow > 0 {
		return d.debounceWindow
	}
	return defaultWriteDebounceWindow
}

func (d *Daemon) eventLoop() {
	debouncer := newEventDebouncer(d.writeDebounceWindow())
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()

	var timerC <-chan time.Time
	handleEvent := func(event fsnotify.Event) {
		if d.handleEvent(event) {
			daemonRefreshDependencies(d)
		}
	}
	armTimer := func(now time.Time) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		delay, ok := debouncer.nextDelay(now)
		if publishDelay, publishOK := d.publisher.nextDelay(now); publishOK && (!ok || publishDelay < delay) {
			delay, ok = publishDelay, true
		}
		if !ok {
			timerC = nil
			return
		}
		timer.Reset(delay)
		timerC = timer.C
	}
	flushDue := func(now time.Time) {
		for _, event := range debouncer.takeDue(now) {
			handleEvent(event)
		}
		if d.publisher.due(now) {
			d.reportPublicationError(d.publisher.publish())
		}
	}

	// Control events are coalesced separately from file events; a trailing-edge
	// debounce keeps one save to one graph rebuild.
	controlTimer := time.NewTimer(time.Hour)
	controlTimer.Stop()
	defer controlTimer.Stop()
	var controlTimerC <-chan time.Time
	controlResetIgnoreCache := false
	armControlTimer := func() {
		if !controlTimer.Stop() {
			select {
			case <-controlTimer.C:
			default:
			}
		}
		controlTimer.Reset(controlRefreshWindow)
		controlTimerC = controlTimer.C
	}
	refreshConfigured := func() {
		controlTimerC = nil
		resetIgnoreCache := controlResetIgnoreCache
		controlResetIgnoreCache = false
		if err := daemonRefreshConfiguredFiles(d, resetIgnoreCache); err == nil {
			d.reportPublicationError(d.writeState())
		}
	}
	defer func() {
		for _, event := range debouncer.takeAll() {
			d.handleEvent(event)
		}
		if d.publisher.dirty || len(d.publisher.pending) > 0 {
			d.reportPublicationError(d.publisher.publish())
		}
	}()

	// A checkout storm is detected and queued by burstDetector, which takes
	// the clock from this loop so tests can drive it deterministically. The
	// loop owns only the timer that fires the flush.
	var burst burstDetector
	burstTimer := time.NewTimer(time.Hour)
	burstTimer.Stop()
	defer burstTimer.Stop()
	var burstC <-chan time.Time
	armBurst := func(delay time.Duration) {
		if !burstTimer.Stop() {
			select {
			case <-burstTimer.C:
			default:
			}
		}
		burstTimer.Reset(delay)
		burstC = burstTimer.C
	}
	flushBurst := func() {
		burstC = nil
		d.handleBurst(burst.take())
	}
	defer func() {
		if burst.pending() {
			d.handleBurst(burst.take())
		}
	}()

	for {
		select {
		case <-d.done:
			d.drainQueued(debouncer, d.watcher.Events)
			return

		case <-burstC:
			flushBurst()
			armTimer(time.Now())

		case <-timerC:
			now := time.Now()
			flushDue(now)
			armTimer(time.Now())

		case <-controlTimerC:
			refreshConfigured()

		case result := <-d.dependencyResults:
			d.handleDependencyGraphResult(result)
			armTimer(time.Now())

		case event, ok := <-d.watcher.Events:
			if !ok {
				return
			}
			rawName := event.Name
			event.Name = projectpath.CanonicalPath(event.Name)
			now := arrivalClock()
			if filepath.Clean(filepath.Dir(event.Name)) == filepath.Clean(d.publisher.flushDir) {
				d.publisher.scanRequests(now)
				armTimer(now)
				continue
			}
			if resetIgnoreCache, control := d.filterControlEvent(event.Name); control {
				// OR the flag across the burst: a coalesced refresh must still
				// reset the ignore cache if any event in it was a .gitignore.
				controlResetIgnoreCache = controlResetIgnoreCache || resetIgnoreCache
				armControlTimer()
				continue
			}
			if d.isLinkedEvent(rawName) {
				continue
			}
			for _, pending := range debouncer.takeDueBeforeEvent(event, now) {
				handleEvent(pending)
			}
			if d.handleTopologyControlEvent(event) {
				continue
			}

			// Allow directory creates through (to add new dirs to watcher)
			// but skip non-source files otherwise
			isCreate := event.Op&fsnotify.Create != 0
			if !d.isSourceFile(event.Name) && !isTopologyManifest(event.Name) {
				// Check if it's a directory create - let those through
				if isCreate {
					if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
						// Directory create - let it through to handleEvent
					} else {
						if d.handleConfiguredMembershipEvent(event) {
							daemonRefreshDependencies(d)
						}
						continue
					}
				} else {
					if d.handleConfiguredMembershipEvent(event) {
						daemonRefreshDependencies(d)
					}
					continue
				}
			}

			// Skip build-tool temp files (e.g. vite's
			// vite.config.ts.timestamp-*.mjs) so transient churn never
			// reaches the event log or working set.
			if isTransientFile(event.Name) {
				continue
			}

			if burst.observe(now) {
				debouncer.cancelPending(event.Name)
				armBurst(burst.enqueue(event, now))
				continue
			}

			switch d.debounceAction(debouncer, event, now) {
			case debounceSkip:
				debouncer.cancelPending(event.Name)
			case debounceDefer:
				debouncer.deferEvent(event, now)
			case debounceProcess:
				handleEvent(event)
			}
			armTimer(time.Now())

		case err, ok := <-d.watcher.Errors:
			if !ok {
				return
			}
			if d.verbose {
				fmt.Printf("[watch] Error: %v\n", err)
			}
			d.reportPublicationError(d.publisher.failPending("watch_error"))
		}
	}
}

func (d *Daemon) filterControlEvent(path string) (resetIgnoreCache, control bool) {
	clean := projectpath.CanonicalPath(path)
	if clean == filepath.Join(projectpath.CanonicalPath(d.configDir), "config.json") {
		return false, true
	}
	if base := filepath.Base(clean); base == ".gitignore" || base == ".ignore" {
		return true, true
	}
	return false, false
}

func (d *Daemon) handleConfiguredMembershipEvent(event fsnotify.Event) bool {
	event.Name = projectpath.CanonicalPath(event.Name)
	cfg := d.loadConfig()
	relPath, err := filepath.Rel(projectpath.CanonicalPath(d.root), event.Name)
	if err != nil {
		return false
	}
	if path := filepath.ToSlash(relPath); path == ".codemap" || strings.HasPrefix(path, ".codemap/") {
		return false
	}
	present := event.Op&(fsnotify.Remove|fsnotify.Rename) == 0
	if present {
		info, err := os.Stat(event.Name)
		if err != nil || info.IsDir() || (d.gitCache != nil && d.gitCache.ShouldIgnore(event.Name)) || !matchesConfiguredFile(relPath, cfg) {
			present = false
		}
	}
	d.graph.mu.Lock()
	_, existed := d.graph.ConfiguredFiles[relPath]
	if present {
		d.graph.ConfiguredFiles[relPath] = struct{}{}
	} else {
		delete(d.graph.ConfiguredFiles, relPath)
	}
	changed := present != existed
	if changed {
		d.markGraphLifecycleLocked(newGraphState(d.root, cfg, graphLifecycleStale, time.Time{}, nil))
	}
	d.graph.mu.Unlock()
	if changed {
		d.reportPublicationError(d.writeState())
	}
	return changed
}

func (d *Daemon) processQueuedEvent(debouncer *eventDebouncer, event fsnotify.Event, now time.Time) {
	if filepath.Clean(filepath.Dir(event.Name)) == filepath.Clean(d.publisher.flushDir) {
		d.publisher.scanRequests(now)
		return
	}
	for _, pending := range debouncer.takeDueBeforeEvent(event, now) {
		d.handleEvent(pending)
	}
	if d.handleTopologyControlEvent(event) {
		return
	}
	isCreate := event.Op&fsnotify.Create != 0
	if !d.isSourceFile(event.Name) && !isTopologyManifest(event.Name) {
		if !isCreate {
			return
		}
		if info, err := os.Stat(event.Name); err != nil || !info.IsDir() {
			return
		}
	}
	if isTransientFile(event.Name) {
		return
	}
	switch d.debounceAction(debouncer, event, now) {
	case debounceSkip:
		debouncer.cancelPending(event.Name)
	case debounceDefer:
		debouncer.deferEvent(event, now)
	case debounceProcess:
		d.handleEvent(event)
	}
}

func (d *Daemon) drainQueued(debouncer *eventDebouncer, events <-chan fsnotify.Event) {
	quiet := time.NewTimer(5 * time.Millisecond)
	deadline := time.NewTimer(50 * time.Millisecond)
	defer quiet.Stop()
	defer deadline.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				goto drained
			}
			d.processQueuedEvent(debouncer, event, time.Now())
			if !quiet.Stop() {
				select {
				case <-quiet.C:
				default:
				}
			}
			quiet.Reset(5 * time.Millisecond)
		case <-quiet.C:
			goto drained
		case <-deadline.C:
			goto drained
		}
	}

drained:
	for _, event := range debouncer.takeAll() {
		d.handleEvent(event)
	}
	d.publisher.scanRequests(time.Now())
}
func (d *Daemon) handleTopologyControlEvent(event fsnotify.Event) bool {
	event.Name = projectpath.CanonicalPath(event.Name)
	rel, err := filepath.Rel(projectpath.CanonicalPath(d.configDir), event.Name)
	if err != nil || filepath.Clean(rel) != "config.json" {
		return false
	}
	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
		d.computeTopology()
	}
	return true
}

func (d *Daemon) debounceAction(debouncer *eventDebouncer, event fsnotify.Event, now time.Time) debounceAction {
	event.Name = projectpath.CanonicalPath(event.Name)
	if event.Op&fsnotify.Write == 0 || event.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 || event.Op&^(fsnotify.Write|fsnotify.Chmod) != 0 {
		return debounceProcess
	}
	last, seen := debouncer.lastSeen[event.Name]
	if seen && now.Sub(last) >= debouncer.pruneAfter {
		seen = false
	}
	rapid := debouncer.shouldSkip(event, now)
	relPath, err := filepath.Rel(projectpath.CanonicalPath(d.root), event.Name)
	if err != nil {
		return debounceProcess
	}

	d.graph.mu.RLock()
	cached := d.graph.State[relPath]
	var cachedSize, cachedModTime int64
	if cached != nil {
		cachedSize = cached.Size
		cachedModTime = cached.ModTime
	}
	d.graph.mu.RUnlock()
	if cached == nil {
		return debounceProcess
	}

	info, err := os.Stat(event.Name)
	if err != nil {
		return debounceProcess
	}
	// os.WriteFile truncates before it writes, and on Linux inotify reports
	// the empty file as its own WRITE. Recording it replaced the line
	// baseline with 0, so the content WRITE a moment later was measured
	// against that instead of the user's file: 3 lines edited to 5 reported
	// +5 (#135). Hold the empty observation through the window; the trailing
	// event is measured against the last real snapshot, and a file that
	// truly became empty still reports 0 lines with the right delta.
	if info.Size() == 0 && cachedSize > 0 {
		return debounceDefer
	}
	if !rapid && !seen {
		return debounceProcess
	}
	// An unchanged repeat can arrive after a rebuild delayed the event loop.
	if seen && cachedModTime != 0 && cachedSize == info.Size() && cachedModTime == info.ModTime().UnixNano() {
		return debounceSkip
	}
	if !rapid {
		return debounceProcess
	}
	return debounceDefer
}

// isSourceFile checks if a file should be tracked.
// Derives from the canonical extension registry in scanner.
func (d *Daemon) isSourceFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return scanner.IsSourceExt(ext)
}

// isTransientFile reports whether a path is a build-tool temp artifact that
// happens to carry a source extension and so slips past isSourceFile. These
// files flap CREATE/REMOVE within milliseconds and only add noise to the
// timeline and working set.
func isTransientFile(path string) bool {
	base := filepath.Base(path)
	// Vite/esbuild bundle the config to a sibling temp file named
	// e.g. vite.config.ts.timestamp-1782838234865-c8aa76ee.mjs
	if strings.Contains(base, ".timestamp-") {
		return true
	}
	return false
}

// handleBurst handles a storm's events as one batch: the git dirty check
// runs once over every path, and the state write, topology recompute and
// dependency refresh that handleEvent would have issued per file run once
// after the last event.
func (d *Daemon) handleBurst(events []fsnotify.Event) {
	if len(events) == 0 {
		return
	}
	batch := &burstBatch{}
	if d.graph.IsGitRepo {
		paths := make([]string, 0, len(events))
		for _, event := range events {
			if event.Op&(fsnotify.Create|fsnotify.Write) == 0 {
				continue
			}
			if rel, err := filepath.Rel(projectpath.CanonicalPath(d.root), projectpath.CanonicalPath(event.Name)); err == nil {
				paths = append(paths, rel)
			}
		}
		batch.dirty = dirtyPathsFn(d.root, paths)
	}
	d.batch = batch
	for _, event := range events {
		if d.handleEvent(event) {
			batch.invalidated = true
		}
	}
	d.batch = nil
	if batch.wantState {
		d.reportPublicationError(d.writeState())
	}
	if batch.wantTopology {
		daemonComputeTopology(d)
	}
	if batch.invalidated {
		daemonRefreshDependencies(d)
	}
}

// isLinkedEvent reports whether an event path, before canonicalization
// resolves it, is a symlink or lands outside the root. Neither is read or
// recorded, as the initial walk never follows one either.
func (d *Daemon) isLinkedEvent(raw string) bool {
	if info, err := os.Lstat(raw); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	rel, err := filepath.Rel(projectpath.CanonicalPath(d.root), projectpath.CanonicalPath(raw))
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// handleEvent processes a single file event
func (d *Daemon) handleEvent(fsEvent fsnotify.Event) bool {
	if d.isLinkedEvent(fsEvent.Name) {
		return false
	}
	fsEvent.Name = projectpath.CanonicalPath(fsEvent.Name)
	absPath := fsEvent.Name
	if d.gitCache != nil {
		// Ignore gitignored paths entirely so watcher churn cannot come from excluded trees.
		if d.gitCache.ShouldIgnore(absPath) {
			return false
		}
	}

	relPath, err := filepath.Rel(projectpath.CanonicalPath(d.root), fsEvent.Name)
	if err != nil {
		relPath = fsEvent.Name
	}

	// Determine operation
	var op string
	switch {
	case fsEvent.Op&fsnotify.Create != 0:
		op = "CREATE"
	case fsEvent.Op&fsnotify.Write != 0:
		op = "WRITE"
	case fsEvent.Op&fsnotify.Remove != 0:
		op = "REMOVE"
	case fsEvent.Op&fsnotify.Rename != 0:
		op = "RENAME"
	default:
		return false
	}
	cfg := d.loadConfig()

	event := Event{
		Time:     time.Now(),
		Op:       op,
		Path:     relPath,
		Language: scanner.DetectLanguage(relPath),
	}
	topologyManifest := isTopologyManifest(relPath)
	sourceMembershipChange := d.isSourceFile(relPath) && op != "WRITE"

	// Update graph and calculate deltas
	d.graph.mu.Lock()
	_, wasConfigured := d.graph.ConfiguredFiles[relPath]
	var isConfigured bool
	switch op {
	case "CREATE", "WRITE":
		info, err := os.Lstat(fsEvent.Name)
		if err != nil {
			// Event delivery can race file deletion (e.g., atomic saves or temp
			// files); if the path disappeared, clear any stale tracked entry.
			if os.IsNotExist(err) {
				delete(d.graph.Files, relPath)
				delete(d.graph.ConfiguredFiles, relPath)
				delete(d.graph.State, relPath)
				if wasConfigured {
					state := newGraphState(d.root, cfg, graphLifecycleStale, time.Time{}, nil)
					d.markGraphLifecycleLocked(state)
				}
			}
			d.graph.mu.Unlock()
			if wasConfigured {
				d.reportPublicationError(d.writeState())
			}
			return wasConfigured
		}

		// A symlink is never followed: it can lead outside the root, which
		// the initial walk never watches or reads either.
		if info.Mode()&os.ModeSymlink != 0 {
			d.graph.mu.Unlock()
			return false
		}

		// If a new directory was created, add it to the watcher
		if info.IsDir() {
			name := filepath.Base(fsEvent.Name)
			if d.gitCache != nil {
				dirPath := absPath
				d.gitCache.EnsureDir(dirPath)
				if d.gitCache.ShouldIgnore(dirPath) {
					d.graph.mu.Unlock()
					return false
				}
			}
			// Skip hidden directories and common ignores
			if !strings.HasPrefix(name, ".") && name != "node_modules" && name != "vendor" {
				d.watcher.Add(fsEvent.Name)
			}
			d.graph.mu.Unlock()
			return false
		}

		// Count new lines
		newLines := countLines(fsEvent.Name)
		event.Lines = newLines

		// Calculate deltas from cached state
		if prev, exists := d.graph.State[relPath]; exists {
			event.Delta = newLines - prev.Lines
			event.SizeDelta = info.Size() - prev.Size
		} else {
			event.Delta = newLines // new file, all lines are added
			event.SizeDelta = info.Size()
		}

		// Update cached state
		d.graph.State[relPath] = &FileState{
			Lines:   newLines,
			Size:    info.Size(),
			ModTime: info.ModTime().UnixNano(),
		}

		// Update file info
		d.graph.Files[relPath] = &scanner.FileInfo{
			Path: relPath,
			Size: info.Size(),
			Ext:  filepath.Ext(relPath),
		}
		if d.graph.ConfiguredFiles == nil {
			d.graph.ConfiguredFiles = make(map[string]struct{})
		}
		if matchesConfiguredFile(relPath, cfg) {
			d.graph.ConfiguredFiles[relPath] = struct{}{}
			isConfigured = true
		} else {
			delete(d.graph.ConfiguredFiles, relPath)
		}

	case "REMOVE", "RENAME":
		// Record what was lost
		if prev, exists := d.graph.State[relPath]; exists {
			event.Lines = 0
			event.Delta = -prev.Lines
			event.SizeDelta = -prev.Size
		}
		delete(d.graph.Files, relPath)
		delete(d.graph.ConfiguredFiles, relPath)
		delete(d.graph.State, relPath)
	}
	graphInvalidated := wasConfigured || isConfigured
	if graphInvalidated {
		state := newGraphState(d.root, cfg, graphLifecycleStale, time.Time{}, nil)
		d.markGraphLifecycleLocked(state)
	}

	// Check if file is dirty (uncommitted) - only if git repo
	if d.graph.IsGitRepo && (op == "CREATE" || op == "WRITE") {
		if d.batch != nil {
			event.Dirty = d.batch.dirty[relPath]
		} else {
			event.Dirty = isFileDirtyFn(d.root, relPath)
		}
	}

	// Enrich with structural context from file graph (if available)
	if d.graph.HasDeps && d.graph.FileGraph != nil {
		fg := d.graph.FileGraph
		event.Imports = len(fg.Imports[relPath])
		event.Importers = len(fg.Importers[relPath])
		event.IsHub = fg.IsHub(relPath)

		// Find related hot files - connected files also edited recently (last 5 min)
		event.RelatedHot = d.findRelatedHot(relPath, 5*time.Minute)
	}
	if d.graph.Topology != nil {
		event.ModuleIDs = d.graph.Topology.OwnersForFile(relPath)
		if len(event.ModuleIDs) == 1 {
			event.ModuleDependents = countTopologyDependents(d.graph.Topology, event.ModuleIDs[0])
		}
	}

	d.graph.Events = appendBoundedEvents(d.graph.Events, event)

	// Update working set for create/write events
	if d.graph.WorkingSet != nil && (op == "CREATE" || op == "WRITE") {
		d.graph.WorkingSet.Touch(relPath, event.Delta, event.IsHub, event.Importers)
	} else if d.graph.WorkingSet != nil && (op == "REMOVE" || op == "RENAME") {
		d.graph.WorkingSet.Remove(relPath)
	}

	d.graph.mu.Unlock()
	if d.publisher != nil {
		d.publisher.markDirty(time.Now())
	}
	// Persist the stale graph state synchronously so hooks and direct callers
	// observe the invalidation even when the coalesced publish loop is idle.
	if wasConfigured || isConfigured {
		if d.batch != nil {
			d.batch.wantState = true
		} else {
			d.reportPublicationError(d.writeState())
		}
	}

	// Log event
	d.logEvent(event)

	if topologyManifest || sourceMembershipChange {
		if d.batch != nil {
			d.batch.wantTopology = true
		} else {
			daemonComputeTopology(d)
		}
	}

	if d.verbose {
		deltaStr := ""
		if event.Delta != 0 {
			deltaStr = fmt.Sprintf(" (%+d lines)", event.Delta)
		}
		dirtyStr := ""
		if event.Dirty {
			dirtyStr = " [dirty]"
		}
		hubStr := ""
		if event.IsHub {
			hubStr = fmt.Sprintf(" [HUB:%d importers]", event.Importers)
		}
		hotStr := ""
		if len(event.RelatedHot) > 0 {
			hotStr = fmt.Sprintf(" [related:%d]", len(event.RelatedHot))
		}
		fmt.Printf("[watch] %s %s %s%s%s%s%s\n", event.Time.Format("15:04:05"), op, relPath, deltaStr, dirtyStr, hubStr, hotStr)
	}
	return graphInvalidated
}

func countTopologyDependents(graph *topology.Graph, id topology.ID) int {
	dependents := make(map[topology.ID]bool)
	for _, edge := range graph.Dependents[id] {
		if edge.Kind == topology.EdgeDependency {
			dependents[edge.From] = true
		}
	}
	return len(dependents)
}

// findRelatedHot finds connected files that were also recently edited
// Must be called while holding d.graph.mu lock
func (d *Daemon) findRelatedHot(path string, window time.Duration) []string {
	if d.graph.FileGraph == nil {
		return nil
	}

	fileGraph := d.graph.FileGraph
	imports := fileGraph.Imports[path]
	importers := fileGraph.Importers[path]
	if len(imports) == 0 && len(importers) == 0 {
		return nil
	}

	connected := make(map[string]struct{}, len(imports)+len(importers))
	for _, related := range imports {
		if related != path {
			connected[related] = struct{}{}
		}
	}
	for _, related := range importers {
		if related != path {
			connected[related] = struct{}{}
		}
	}

	// Process newest events first and keep only the latest event for each path.
	cutoff := time.Now().Add(-window)
	var hot []string
	for i := len(d.graph.Events) - 1; i >= 0; i-- {
		e := d.graph.Events[i]
		if e.Time.Before(cutoff) {
			break
		}
		if e.Op != "CREATE" && e.Op != "WRITE" {
			continue
		}
		if _, found := connected[e.Path]; found {
			hot = append(hot, e.Path)
			delete(connected, e.Path)
			if len(connected) == 0 {
				break
			}
		}
	}

	return hot
}

// logEvent appends an event to the log file
func (d *Daemon) logEvent(e Event) {
	if err := requireRegularRuntimeFile(d.eventLog); err != nil && !os.IsNotExist(err) {
		return
	}
	f, err := runtimefile.OpenAppend(d.eventLog, 0o600)
	if err != nil {
		return
	}

	// Format: timestamp | OP | path | lines | delta | dirty
	deltaStr := ""
	if e.Delta > 0 {
		deltaStr = fmt.Sprintf("+%d", e.Delta)
	} else if e.Delta < 0 {
		deltaStr = fmt.Sprintf("%d", e.Delta)
	}

	dirtyStr := ""
	if e.Dirty {
		dirtyStr = "dirty"
	}

	line := fmt.Sprintf("%s | %-6s | %-40s | %4d | %6s | %s\n",
		e.Time.Format("2006-01-02 15:04:05"),
		e.Op,
		e.Path,
		e.Lines,
		deltaStr,
		dirtyStr,
	)
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}

	_ = trimEventLogToBytes(d.eventLog, int64(limits.MaxEventLogBytes), int64(limits.EventLogTrimToBytes))

}

// writeState persists current state for hooks to read.
func (d *Daemon) writeState() error {
	if err := d.ensurePublisher(); err != nil {
		return err
	}
	return d.publisher.publish()
}

// reportPublicationError logs a state-write failure once per failure streak
// and its recovery once, so a daemon that cannot write state.json says so
// without repeating itself on every debounce tick. The publisher's sidecar
// carries the detail to `codemap watch status` (#140).
func (d *Daemon) reportPublicationError(err error) {
	if err == nil {
		if d.publishFailureLogged {
			d.publishFailureLogged = false
			if d.verbose {
				fmt.Printf("[watch] State publication recovered\n")
			}
		}
		return
	}
	if d.publishFailureLogged {
		return
	}
	d.publishFailureLogged = true
	if d.verbose {
		fmt.Printf("[watch] State publication failing: %v (retrying; `codemap watch status` reports this until it recovers)\n", err)
	}
}

func appendBoundedEvents(events []Event, event Event) []Event {
	events = append(events, event)
	if len(events) <= limits.MaxDaemonEvents {
		return events
	}

	// Reallocate to release references to the old backing array.
	trimmed := append([]Event(nil), events[len(events)-limits.MaxDaemonEvents:]...)
	return trimmed
}

func trimEventLogToBytes(path string, maxBytes, keepBytes int64) error {
	if maxBytes <= 0 || keepBytes <= 0 || keepBytes > maxBytes {
		return nil
	}

	info, err := os.Stat(path)
	if err != nil || info.Size() <= maxBytes {
		return nil
	}

	f, err := runtimefile.OpenRead(path)
	if err != nil {
		return err
	}
	defer f.Close()

	if keepBytes > info.Size() {
		keepBytes = info.Size()
	}
	start := info.Size() - keepBytes
	tail := make([]byte, keepBytes)
	n, err := f.ReadAt(tail, start)
	if err != nil && err != io.EOF {
		return err
	}
	tail = tail[:n]
	if len(tail) == 0 {
		return nil
	}

	if idx := bytes.IndexByte(tail, '\n'); start > 0 && idx >= 0 && idx+1 < len(tail) {
		tail = tail[idx+1:]
	}

	// Close before replacing: Windows refuses to replace a file that is still open.
	f.Close()
	return runtimefile.WriteAtomic(path, tail, 0o600)
}

// countLines counts lines in a file efficiently (no full read into memory)
func countLines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()

	count := 0
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		count++
	}
	return count
}

// isFileDirty checks if a file has uncommitted changes (fast git check)
func isFileDirty(root, relPath string) bool {
	cmd := exec.Command("git", "diff", "--quiet", "--", relPath)
	cmd.Dir = root
	err := cmd.Run()
	return err != nil // non-zero exit = dirty
}
