package session

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Schema versions the machine-readable map.
const Schema = "codemap.session/v0" // v0: a prototype, the shape will change

// Edit is one file the session changed, in one worktree.
type Edit struct {
	Path     string   `json:"path"`
	Worktree string   `json:"worktree,omitempty"`
	By       []Editor `json:"by"`
	// BeforeCompaction: every edit by the main agent predates its last
	// compaction, so its context holds at most a summary of them.
	BeforeCompaction bool `json:"before_compaction,omitempty"`
	Gone             bool `json:"gone,omitempty"`
	// Undone: the file is as it was before the session, so none of these edits
	// is left in it.
	Undone bool `json:"undone,omitempty"`
}

// Failure is an edit that did not happen, of a file nobody changed since.
type Failure struct {
	Path     string    `json:"path"`
	Worktree string    `json:"worktree,omitempty"`
	Agent    string    `json:"agent"`
	At       time.Time `json:"at"`
}

// Editor is one agent's edits to one file.
type Editor struct {
	Agent string    `json:"agent"`
	Edits int       `json:"edits"`
	Last  time.Time `json:"last"`
}

// Stale is a file an agent looked at, and another agent changed afterwards in
// the same worktree, while the first agent still had work to do.
type Stale struct {
	Path      string    `json:"path"`
	Worktree  string    `json:"worktree,omitempty"`
	Agent     string    `json:"agent"`
	Seen      time.Time `json:"seen"`
	ChangedBy string    `json:"changed_by"`
	Changed   time.Time `json:"changed"`
}

// Overlap is a file edited in more than one worktree whose copies differ now.
type Overlap struct {
	Path      string   `json:"path"`
	Worktrees []string `json:"worktrees"`
}

// NameUse is a name the session's edits touched, where another file uses it.
type NameUse struct {
	Name string `json:"name"`
	Line int    `json:"line"`
	// Removed: the edits took the name out, and no edited file has it now.
	Removed bool `json:"removed,omitempty"`
}

// Check is a file the session did not edit that is tied to one it did.
type Check struct {
	Path    string    `json:"path"`
	Names   []NameUse `json:"names,omitempty"`
	Imports []string  `json:"imports,omitempty"`
	// Record is "none" (no transcript record), "named" (a command named it),
	// "opened_before" (last opened before an edit it is tied to),
	// "opened_after", "opened" when the transcript does not say which came
	// first, or "unknown" when there is no transcript.
	Record   string     `json:"record"`
	OpenedBy string     `json:"opened_by,omitempty"`
	OpenedAt *time.Time `json:"opened_at,omitempty"`
	score    float64
	changed  time.Time
}

const (
	RecordNone         = "none"
	RecordNamed        = "named"
	RecordOpenedBefore = "opened_before"
	RecordOpenedAfter  = "opened_after"
	RecordOpened       = "opened"
	RecordUnknown      = "unknown"
)

// Map is what a session did to one repository.
type Map struct {
	Schema    string     `json:"schema"`
	Source    string     `json:"source"`
	ID        string     `json:"id"`
	Path      string     `json:"transcript,omitempty"`
	Root      string     `json:"root"`
	Start     time.Time  `json:"start"`
	Last      time.Time  `json:"last"`
	Agents    []Agent    `json:"agents"`
	Worktrees []Worktree `json:"worktrees"`
	Edits     []Edit     `json:"edits"`
	Opened    int        `json:"opened"`
	Stale     []Stale    `json:"stale"`
	Failed    []Failure  `json:"failed,omitempty"`
	Overlaps  []Overlap  `json:"overlaps"`
	// Unattributed files changed on disk since the start with no edit recorded.
	Unattributed []string       `json:"unattributed"`
	Checks       []Check        `json:"checks"`
	ImportOnly   int            `json:"import_only"`
	Unread       map[string]int `json:"unread_tool_calls,omitempty"`
	Skipped      int            `json:"skipped_records,omitempty"`

	Scripts int `json:"unread_scripts,omitempty"`
	Missing int `json:"missing_agents,omitempty"`
	// Unfinished counts sub-agent transcripts left unread when time ran out.
	Unfinished int `json:"unread_agents,omitempty"`
	// Unconfirmed: the transcript does not say which edits succeeded, and
	// dates only the user's messages.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
	Ignored     int  `json:"ignored_edits,omitempty"`
	// Outside counts the files edited in no worktree of this repository.
	Outside int `json:"edited_outside,omitempty"`
	// Focus is how many of the newest edited files the checks start from, 0
	// for all of them.
	Focus int `json:"focus,omitempty"`

	readWhole func(context.Context)
	names     map[string]*nameInfo
	editors   map[editKey]map[int]*Editor
	looks     map[string][]look // path -> every record of it, in time order
	editAt    map[int64]look    // the edits by time, for an Unconfirmed session
}

type look struct {
	tree, agent int
	kind        Kind
	at          time.Time
	compactions int
	from, until time.Time // the touch happened between these
}

type nameInfo struct {
	last          time.Time // when an edit last touched it
	added, struck bool
}

// Touches reports whether the session has a record of a file in the repository.
func Touches(s *Session, trees []Worktree) bool { return has(s, trees, false) }

// Edits reports whether the session edited a file in the repository.
func Edits(s *Session, trees []Worktree) bool { return has(s, trees, true) }

func has(s *Session, trees []Worktree, edits bool) bool {
	l := newLocator(append([]Worktree(nil), trees...))
	l.addRemoved(s.Added)
	for _, touch := range s.Touches {
		path, ok := touch.abs()
		if !ok || (edits && touch.Kind != Edited) {
			continue
		}
		if _, _, ok = l.locate(path); ok && (!touch.MustExist || isFile(path)) {
			return true
		}
	}
	return false
}

func (t Touch) abs() (string, bool) {
	if t.Path == "" {
		return "", false
	}
	if filepath.IsAbs(t.Path) {
		return t.Path, true
	}
	return filepath.Join(t.Dir, t.Path), t.Dir != ""
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func readSmall(path string) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxNameFileBytes {
		return nil, false
	}
	data, err := os.ReadFile(path)
	return data, err == nil
}

type editKey struct {
	tree int
	path string
}

// Build maps a session onto the repository checked out at trees[0].
func Build(ctx context.Context, s *Session, trees []Worktree) *Map {
	trees = append([]Worktree(nil), trees...)
	for _, agent := range s.Agents {
		known := agent.Worktree == ""
		for _, tree := range trees {
			known = known || resolve(tree.Path) == resolve(agent.Worktree)
		}
		// Only a path inside a known checkout can be this repository's.
		if !known {
			if _, _, ok := newLocator(trees).locate(agent.Worktree); ok {
				trees = append(trees, Worktree{Name: filepath.Base(agent.Worktree), Path: agent.Worktree, Gone: true})
			}
		}
	}
	l := newLocator(trees)
	l.addRemoved(s.Added)
	m := &Map{
		Schema: Schema, Source: s.Source, ID: s.ID, Path: s.Path, Root: trees[0].Path,
		Start: s.Start(), Last: s.Last(), Agents: s.Agents, Unread: s.Unread, Skipped: s.Skipped,
		Scripts: s.Scripts, Missing: s.Missing, Unfinished: s.Unfinished, Unconfirmed: s.Unconfirmed,
		names: map[string]*nameInfo{}, looks: map[string][]look{}, editAt: map[int64]look{},
	}

	d := newDisk(ctx, l, m.Start)
	editors := map[editKey]map[int]*Editor{}
	shellOnly := map[editKey]bool{}
	whole := map[int][]string{}
	var order []editKey
	opened, outside := map[string]bool{}, map[string]bool{}
	var place func(Touch)
	place = func(touch Touch) {
		abs, ok := touch.abs()
		if !ok {
			return
		}
		tree, rel, ok := l.locate(abs)
		if !ok && touch.Kind == Edited && !touch.Shell {
			outside[abs] = true
		}
		if ok {
			if files, whole := d.files(touch, tree, rel, abs); whole {
				for _, file := range files {
					place(file)
				}
				if len(files) == 0 {
					m.Scripts++
				}
				return
			}
		}
		if !ok || strings.HasPrefix(rel, ".git/") || (touch.MustExist && !d.known(tree, rel)) {
			if ok && touch.Kind == Edited && !touch.Tree {
				d.made[editKey{tree, rel}] = true // mv DIR may have taken it along
			}
			return
		}
		m.looks[rel] = append(m.looks[rel], look{tree, touch.Agent, touch.Kind, touch.At, touch.Compactions, firstTime(touch.From, touch.At), firstTime(touch.Until, touch.At)})
		if touch.Kind == Opened {
			opened[rel] = true
		}
		if touch.Kind != Edited {
			return
		}
		if s.Unconfirmed {
			m.editAt[touch.At.UnixNano()] = m.looks[rel][len(m.looks[rel])-1]
		}
		key := editKey{tree, rel}
		d.removed[key], d.made[key] = touch.Tree, true
		if editors[key] == nil {
			editors[key] = map[int]*Editor{}
			order = append(order, key)
		}
		editor := editors[key][touch.Agent]
		if editor == nil {
			editor = &Editor{Agent: s.Agents[touch.Agent].Name}
			editors[key][touch.Agent] = editor
		}
		editor.Edits++
		editor.Last = touch.At
		if touch.Whole || touch.Shell {
			if !shellOnly[key] {
				whole[tree] = append(whole[tree], rel)
			}
			shellOnly[key] = true
			return
		}
		m.changed(touch.Removed, touch.Added, touch.At)
	}
	// Agents worked side by side, and their logs come one after the other.
	touches := slices.Clone(s.Touches)
	slices.SortStableFunc(touches, func(a, b Touch) int { return a.At.Compare(b.At) })
	for _, touch := range touches {
		place(touch)
	}
	var paths []string
	for _, key := range order {
		paths = append(paths, key.path)
	}
	if skip := ignored(ctx, m.Root, paths); len(skip) > 0 {
		var kept []editKey
		for _, key := range order {
			if skip[key.path] {
				m.Ignored++
			} else {
				kept = append(kept, key)
			}
		}
		order = kept
	}
	m.Opened = len(opened)
	m.Worktrees = l.trees

	// What a whole-file write or a shell command changed is only in git, and
	// only the checks need it.
	m.readWhole = func(ctx context.Context) {
		for tree, paths := range whole {
			if l.trees[tree].Gone {
				continue
			}
			base := s.ID
			if s.Source != SourceGit {
				base = commitBefore(ctx, l.trees[tree].Path, m.Start)
			}
			removed, added := changedLines(ctx, l.trees[tree].Path, base, paths)
			for _, rel := range paths {
				var last time.Time
				for _, editor := range editors[editKey{tree, rel}] {
					if editor.Last.After(last) {
						last = editor.Last
					}
				}
				if removed[rel] == "" && added[rel] == "" {
					// Untracked, so git shows no diff: every line is new.
					if data, ok := readSmall(filepath.Join(l.trees[tree].Path, filepath.FromSlash(rel))); ok {
						if _, err := git(ctx, l.trees[tree].Path, "ls-files", "--error-unmatch", "--", rel); err != nil {
							added[rel] = string(data)
						}
					}
				}
				m.changed(removed[rel], added[rel], last)
			}
		}
	}

	m.Outside = len(outside)
	m.collectEdits(s, order, editors, d)
	m.collectStale(s, d)
	m.collectFailed(s, d)
	m.editors = editors
	return m
}

func (m *Map) collectEdits(s *Session, order []editKey, editors map[editKey]map[int]*Editor, d *disk) {
	inTrees := map[string][]Worktree{}
	for _, key := range order {
		edit := Edit{Path: key.path, Worktree: m.Worktrees[key.tree].Name}
		inTrees[key.path] = append(inTrees[key.path], m.Worktrees[key.tree])
		var who []int
		for agent := range editors[key] {
			who = append(who, agent)
		}
		sort.Ints(who)
		for _, agent := range who {
			edit.By = append(edit.By, *editors[key][agent])
		}
		if _, ok := editors[key][0]; ok && s.Agents[0].Compactions > 0 {
			edit.BeforeCompaction = true
			for _, seen := range m.looks[key.path] {
				if seen.agent == 0 && seen.kind != Named && seen.compactions == s.Agents[0].Compactions {
					edit.BeforeCompaction = false
				}
			}
		}
		edit.Gone = !m.Worktrees[key.tree].Gone && !d.exists(key.tree, key.path)
		edit.Undone = d.unchanged(key.tree, key.path)
		m.Edits = append(m.Edits, edit)
	}
	last := func(e Edit) (at time.Time) {
		for _, by := range e.By {
			if by.Last.After(at) {
				at = by.Last
			}
		}
		return at
	}
	sort.SliceStable(m.Edits, func(i, j int) bool { return last(m.Edits[i]).After(last(m.Edits[j])) })
	for path, trees := range inTrees {
		if !copiesDiffer(trees, path) {
			continue
		}
		overlap := Overlap{Path: path}
		for _, tree := range trees {
			if !tree.Gone {
				overlap.Worktrees = append(overlap.Worktrees, tree.Name)
			}
		}
		sort.Strings(overlap.Worktrees)
		m.Overlaps = append(m.Overlaps, overlap)
	}
	// The copy touched last is the one most likely to matter next. Edits is
	// already newest first.
	newest := map[string]int{}
	for i, edit := range m.Edits {
		if _, ok := newest[edit.Path]; !ok {
			newest[edit.Path] = i
		}
	}
	sort.Slice(m.Overlaps, func(i, j int) bool { return newest[m.Overlaps[i].Path] < newest[m.Overlaps[j].Path] })
}

// collectFailed lists the last failed edit of each file that no edit followed.
// An agent's summary of its work can count such an edit as done.
func (m *Map) collectFailed(s *Session, d *disk) {
	last := map[editKey]Touch{}
	for _, touch := range s.Failed {
		abs, ok := touch.abs()
		if !ok {
			continue
		}
		tree, rel, ok := d.l.locate(abs)
		if !ok || d.l.trees[tree].Gone || !d.exists(tree, rel) {
			continue
		}
		if key := (editKey{tree, rel}); touch.At.After(last[key].At) {
			last[key] = touch
		}
	}
	for key, touch := range last {
		if slices.ContainsFunc(m.looks[key.path], func(l look) bool {
			return l.kind == Edited && l.tree == key.tree && !l.at.Before(touch.At)
		}) {
			continue
		}
		m.Failed = append(m.Failed, Failure{key.path, m.Worktrees[key.tree].Name, s.Agents[touch.Agent].Name, touch.At})
	}
	slices.SortFunc(m.Failed, func(a, b Failure) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(a.Worktree+a.Path, b.Worktree+b.Path)
	})
}

func (m *Map) collectStale(s *Session, d *disk) {
	for path, looks := range m.looks {
		type seat struct{ tree, agent int }
		seen := map[seat]look{}
		for _, l := range looks {
			if l.kind != Named {
				seen[seat{l.tree, l.agent}] = l
			}
		}
		for where, last := range seen {
			if !d.known(where.tree, path) {
				continue // a scratch file, made and gone within the session
			}
			for i := len(looks) - 1; i >= 0; i-- {
				l := looks[i]
				if l.kind == Edited && l.tree == where.tree && l.agent != where.agent && l.from.After(last.until) &&
					(where.agent == 0 || s.Agents[where.agent].Last.After(l.from)) {
					m.Stale = append(m.Stale, Stale{
						Path: path, Worktree: m.Worktrees[where.tree].Name, Agent: s.Agents[where.agent].Name, Seen: last.at,
						ChangedBy: s.Agents[l.agent].Name, Changed: l.at,
					})
					break
				}
			}
		}
	}
	sort.Slice(m.Stale, func(i, j int) bool {
		a, b := m.Stale[i], m.Stale[j]
		if (a.Agent == "main") != (b.Agent == "main") {
			return a.Agent == "main"
		}
		if !a.Changed.Equal(b.Changed) {
			return a.Changed.After(b.Changed)
		}
		return a.Path+a.Agent < b.Path+b.Agent
	})
}

// FindUnattributed lists uncommitted files that changed during the session and
// that no agent's transcript accounts for.
func (m *Map) FindUnattributed(ctx context.Context) {
	if m.Source == SourceGit || m.Start.IsZero() {
		return
	}
	for tree, worktree := range m.Worktrees {
		if worktree.Gone {
			continue
		}
		for _, path := range uncommitted(ctx, worktree.Path) {
			// codemap keeps its own state there.
			if m.editors[editKey{tree, path}] != nil || strings.HasPrefix(path, ".codemap/") {
				continue
			}
			info, err := os.Stat(filepath.Join(worktree.Path, filepath.FromSlash(path)))
			if err != nil || info.ModTime().Before(m.Start) || !info.Mode().IsRegular() {
				continue
			}
			if worktree.Name != "" {
				path = worktree.Name + ":" + path
			}
			m.Unattributed = append(m.Unattributed, path)
		}
	}
	sort.Strings(m.Unattributed)
}

var word = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]{4,}`)

func words(text string) map[string]bool {
	found := map[string]bool{}
	for _, w := range word.FindAllString(text, -1) {
		found[w] = true
	}
	return found
}

// plainWord is a capitalised word such as Welcome or Settings: a name in some
// repositories and interface text in others, so it needs a definition.
var plainWord = regexp.MustCompile(`^[A-Z][a-z]+$`)

var (
	defKeyword = regexp.MustCompile(`\b(?:func|function|def|class|type|struct|enum|interface|trait|const|let|var|val|fn|mod|protocol|typealias|static)\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)`)
	defAssign  = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_]\w*)\s*(?::=|=(?:[^=]|$)|\??:)`)
	defField   = regexp.MustCompile("^\\s*([A-Z]\\w*)\\s+[\\w\\[\\]*.{}]+(?:\\s+[`/].*)?$")
	defMethod  = regexp.MustCompile(`^\s*(?:(?:async|public|private|protected|static|export)\s+)*([A-Za-z_]\w*)\([^)]*\)[^;=]*\{\s*$`)
)

func defines(line, name string) bool {
	for _, m := range defKeyword.FindAllStringSubmatch(line, -1) {
		if m[1] == name {
			return true
		}
	}
	for _, form := range []*regexp.Regexp{defAssign, defField, defMethod} {
		if m := form.FindStringSubmatch(line); m != nil && m[1] == name {
			return true
		}
	}
	return false
}

var trailingComment = regexp.MustCompile(`\s(?://|#)\s.*$`)

// uncomment blanks a comment line and cuts a trailing comment. Capitalised
// prose would otherwise pass for a name.
func uncomment(line string) string {
	text := strings.TrimSpace(line)
	for _, mark := range []string{"//", "#", "/*", "* ", "*/", "<!--"} {
		if strings.HasPrefix(text, mark) {
			return ""
		}
	}
	return trailingComment.ReplaceAllString(line, "")
}

// changed records the names on lines that differ between the two texts.
func (m *Map) changed(removed, added string, at time.Time) {
	before, after := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(removed, "\n") {
		before[line] = true
	}
	for _, line := range strings.Split(added, "\n") {
		after[line] = true
	}
	note := func(lines, other map[string]bool, struck bool) {
		for line := range lines {
			if other[line] {
				continue
			}
			for w := range words(uncomment(line)) {
				if !looksLikeCode(w) {
					continue
				}
				info := m.names[w]
				if info == nil {
					info = &nameInfo{}
					m.names[w] = info
				}
				if at.After(info.last) {
					info.last = at
				}
				info.struck = info.struck || struck
				info.added = info.added || !struck
			}
		}
	}
	note(before, after, true)
	note(after, before, false)
}

// maxNameFiles: a name in more files than this ties a file to nothing.
const maxNameFiles = 50

// maxPlainDefiners: a plain word, such as Create, that more files than this
// define is part of the repository's vocabulary and not one thing's name.
const maxPlainDefiners = 2

// focusFiles is how many recently edited files a long session is judged by.
const focusFiles = 20

// maxNameFileBytes skips bundles and generated tables.
const maxNameFileBytes = 1 << 20

// shownNames bounds the evidence listed for one file.
const shownNames = 3

// looksLikeCode keeps names such as parseHook, MAX_DF and Status and drops
// words that are as likely prose.
func looksLikeCode(name string) bool {
	return strings.Contains(name, "_") || strings.IndexFunc(name, unicode.IsUpper) >= 0 || strings.IndexFunc(name, unicode.IsDigit) >= 0
}

// FindChecks ranks the files in inventory that the session did not edit by
// the rare names they share with its edits, then by an import of an edited
// file. importers maps an edited file to the files that import it.
func (m *Map) FindChecks(ctx context.Context, inventory []string, importers func(string) []string) {
	if m.readWhole != nil {
		m.readWhole(ctx)
	}
	edited, editedAt := map[string]bool{}, map[string]time.Time{}
	for _, edit := range m.Edits {
		edited[edit.Path] = true
		for _, by := range edit.By {
			if by.Last.After(editedAt[edit.Path]) {
				editedAt[edit.Path] = by.Last
			}
		}
	}
	imports := map[string][]string{}
	for path := range edited {
		for _, importer := range importers(path) {
			if !edited[importer] {
				imports[importer] = append(imports[importer], path)
			}
		}
	}

	// A long session touches so many names that chance matches fill the list,
	// so start from the files it edited last: the work in hand.
	var cutoff time.Time
	if len(m.Edits) > focusFiles {
		m.Focus = focusFiles
		cutoff = editedAt[m.Edits[focusFiles-1].Path]
	}
	inHand := func(name string) bool {
		info := m.names[name]
		return info != nil && !info.last.Before(cutoff)
	}

	present := map[string]bool{}
	for path := range edited {
		if data, ok := readSmall(filepath.Join(m.Root, filepath.FromSlash(path))); ok {
			for w := range words(string(data)) {
				present[w] = true
			}
		}
	}
	defined := map[string]map[string]bool{} // plain capitalised word -> files that define it
	define := func(w, path string) {
		if defined[w] == nil {
			defined[w] = map[string]bool{}
		}
		defined[w][path] = true
	}
	for path := range edited {
		if data, ok := readSmall(filepath.Join(m.Root, filepath.FromSlash(path))); ok {
			for _, line := range strings.Split(string(data), "\n") {
				line = uncomment(line)
				for _, w := range word.FindAllString(line, -1) {
					if inHand(w) && plainWord.MatchString(w) && defines(line, w) {
						define(w, path)
					}
				}
			}
		}
	}
	uses := map[string]map[string]int{} // file -> name -> first line
	files := map[string]int{}
	total := 0
	for _, path := range inventory {
		if edited[path] {
			continue
		}
		data, ok := readSmall(filepath.Join(m.Root, filepath.FromSlash(path)))
		if !ok {
			continue
		}
		total++
		found := map[string]int{}
		for i, line := range strings.Split(string(data), "\n") {
			line = uncomment(line)
			for _, w := range word.FindAllString(line, -1) {
				if !inHand(w) {
					continue
				}
				if plainWord.MatchString(w) && defines(line, w) {
					define(w, path)
				}
				if found[w] == 0 {
					found[w] = i + 1
					files[w]++
				}
			}
		}
		uses[path] = found
	}

	for _, path := range inventory {
		if edited[path] {
			continue
		}
		check := Check{Path: path, Imports: imports[path]}
		sort.Strings(check.Imports)
		type use struct {
			NameUse
			weight float64
			at     time.Time
		}
		var found []use
		var changed time.Time
		for name, line := range uses[path] {
			if files[name] > maxNameFiles || (plainWord.MatchString(name) && (len(defined[name]) == 0 || len(defined[name]) > maxPlainDefiners)) {
				continue
			}
			weight := math.Log(float64(total+1) / float64(files[name]))
			info := m.names[name]
			gone := info.struck && !info.added && !present[name]
			found = append(found, use{NameUse{name, line, gone}, weight, info.last})
		}
		// Only the rarest few count: a long file shares many names with
		// anything, and a sum over all of them ranks files by length.
		sort.Slice(found, func(i, j int) bool { return found[i].weight > found[j].weight })
		for _, use := range found[:min(len(found), shownNames)] {
			check.score += use.weight
		}
		sort.Slice(found, func(i, j int) bool {
			if found[i].Removed != found[j].Removed {
				return found[i].Removed
			}
			if found[i].weight != found[j].weight {
				return found[i].weight > found[j].weight
			}
			return found[i].Name < found[j].Name
		})
		for i, use := range found {
			if i < shownNames {
				check.Names = append(check.Names, use.NameUse)
			}
			if use.at.After(changed) {
				changed = use.at
			}
		}
		if len(check.Names) == 0 {
			if len(check.Imports) > 0 {
				m.ImportOnly++
			}
			continue
		}
		for _, target := range check.Imports {
			if editedAt[target].After(changed) {
				changed = editedAt[target]
			}
		}
		check.changed = changed
		m.setRecord(&check, changed)
		m.Checks = append(m.Checks, check)
	}
	sort.SliceStable(m.Checks, func(i, j int) bool {
		a, b := m.Checks[i], m.Checks[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if (len(a.Imports) > 0) != (len(b.Imports) > 0) {
			return len(a.Imports) > 0
		}
		if !a.changed.Equal(b.changed) {
			return a.changed.After(b.changed)
		}
		return a.Path < b.Path
	})
}

// ordered reports whether it is certain which came first, a look or the edit
// at a given time: they are one agent's, or their times cannot overlap.
func (m *Map) ordered(l look, changed time.Time) bool {
	edit, ok := m.editAt[changed.UnixNano()]
	return ok && (edit.agent == l.agent || edit.from.After(l.until) || l.from.After(edit.until))
}

func (m *Map) setRecord(check *Check, changed time.Time) {
	if m.Source == SourceGit {
		check.Record = RecordUnknown
		return
	}
	check.Record = RecordNone
	for _, l := range m.looks[check.Path] {
		switch l.kind {
		case Named:
			if check.Record == RecordNone {
				check.Record = RecordNamed
			}
		case Opened:
			at := l.at
			check.OpenedBy, check.OpenedAt = m.Agents[l.agent].Name, &at
			check.Record = RecordOpenedBefore
			if at.After(changed) {
				check.Record = RecordOpenedAfter
			}
			if m.Unconfirmed && !m.ordered(l, changed) {
				check.Record = RecordOpened
			}
		}
	}
}

// Of narrows the map to what concerns one agent: the files it edited and the
// ones that changed under it. It reports whether the session has that agent.
func (m *Map) Of(agentID string) (name string, ok bool) {
	index := -1
	for i, agent := range m.Agents {
		if agent.ID == agentID && agentID != "" {
			index, name = i, agent.Name
		}
	}
	if index < 0 {
		return "", false
	}
	m.Opened = 0
	for _, looks := range m.looks {
		for _, l := range looks {
			if l.agent == index && l.kind == Opened {
				m.Opened++
				break
			}
		}
	}
	mine := map[string]bool{}
	var edits []Edit
	for _, edit := range m.Edits {
		for _, by := range edit.By {
			if by.Agent == name {
				edits = append(edits, edit)
				mine[edit.Path] = true
				break
			}
		}
	}
	var stale []Stale
	for _, s := range m.Stale {
		if s.Agent == name {
			stale = append(stale, s)
		}
	}
	var overlaps []Overlap
	for _, o := range m.Overlaps {
		if mine[o.Path] {
			overlaps = append(overlaps, o)
		}
	}
	m.Edits, m.Stale, m.Overlaps = edits, stale, overlaps
	return name, true
}
