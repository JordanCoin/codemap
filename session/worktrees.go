package session

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Worktree is one checkout of the repository.
type Worktree struct {
	Name string `json:"name"` // "" for the checkout codemap was asked about
	Path string `json:"path"`
	Gone bool   `json:"gone,omitempty"`
}

// Worktrees lists the checkouts that share root's repository, root first.
func Worktrees(ctx context.Context, root string) []Worktree {
	trees := []Worktree{{Path: root}}
	out, err := git(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return trees
	}
	gone := false
	var path string
	flush := func() {
		if path != "" && resolve(path) != resolve(root) {
			trees = append(trees, Worktree{Name: filepath.Base(path), Path: filepath.FromSlash(path), Gone: gone})
		}
		path, gone = "", false
	}
	for _, line := range strings.Split(out, "\n") {
		if value, ok := strings.CutPrefix(line, "worktree "); ok {
			flush()
			path = value
		} else if strings.HasPrefix(line, "prunable") {
			gone = true
		}
	}
	flush()
	return trees
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.quotePath=false"}, args...)...).Output()
	return string(out), err
}

func resolve(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// removedWorktree matches the directory Claude Code makes sub-agent worktrees
// in, which git no longer lists once the worktree is cleaned up.
var removedWorktree = regexp.MustCompile(`^\.claude/worktrees/([^/]+)/(.+)$`)

type locator struct {
	trees []Worktree
	roots []struct {
		path string
		tree int
	}
	known map[string]place // a long session names the same files thousands of times
}

type place struct {
	tree int
	rel  string
	ok   bool
}

func newLocator(trees []Worktree) *locator {
	l := &locator{trees: trees, known: map[string]place{}}
	for i := range trees {
		l.addRoot(i)
	}
	return l
}

func (l *locator) addRoot(i int) {
	clear(l.known)
	for _, path := range []string{filepath.Clean(l.trees[i].Path), resolve(l.trees[i].Path)} {
		l.roots = append(l.roots, struct {
			path string
			tree int
		}{path, i})
	}
	// The longest root wins: worktrees are often inside the main checkout.
	sort.SliceStable(l.roots, func(a, b int) bool { return len(l.roots[a].path) > len(l.roots[b].path) })
}

// locate turns an absolute path into a worktree and a slash-separated path in it.
func (l *locator) locate(path string) (tree int, rel string, ok bool) {
	at, known := l.known[path]
	if !known {
		at.tree, at.rel, at.ok = l.search(filepath.Clean(path))
		l.known[path] = at
	}
	return at.tree, at.rel, at.ok
}

func (l *locator) search(path string) (tree int, rel string, ok bool) {
	for _, root := range l.roots {
		if runtime.GOOS != "windows" && !strings.HasPrefix(path, root.path) {
			continue // the common case, without the cost of Rel
		}
		rest, err := filepath.Rel(root.path, path)
		if err != nil || rest == "." || rest == ".." || strings.HasPrefix(rest, ".."+string(filepath.Separator)) || filepath.IsAbs(rest) {
			continue
		}
		rel = filepath.ToSlash(rest)
		if m := removedWorktree.FindStringSubmatch(rel); m != nil {
			l.trees = append(l.trees, Worktree{Name: m[1], Path: filepath.Join(root.path, ".claude", "worktrees", m[1]), Gone: true})
			l.addRoot(len(l.trees) - 1)
			return len(l.trees) - 1, m[2], true
		}
		return root.tree, rel, true
	}
	return 0, "", false
}

// addRemoved adds the worktrees the session made that no longer exist. One
// made from a directory outside the repository belongs to another repository.
func (l *locator) addRemoved(added []AddedTree) {
	for _, a := range added {
		if _, err := os.Stat(a.Path); err == nil || !filepath.IsAbs(a.Path) || !l.holds(a.Dir) {
			continue
		}
		known := false
		for _, tree := range l.trees {
			known = known || filepath.Clean(tree.Path) == filepath.Clean(a.Path)
		}
		if !known {
			l.trees = append(l.trees, Worktree{Name: filepath.Base(a.Path), Path: a.Path, Gone: true})
			l.addRoot(len(l.trees) - 1)
		}
	}
}

// holds reports whether dir is a known checkout or inside one.
func (l *locator) holds(dir string) bool {
	for _, root := range l.roots {
		if rest, err := filepath.Rel(root.path, dir); err == nil && rest != ".." && !strings.HasPrefix(rest, ".."+string(filepath.Separator)) && !filepath.IsAbs(rest) {
			return true
		}
	}
	return false
}

// ignored returns the paths git ignores in dir.
func ignored(ctx context.Context, dir string, paths []string) map[string]bool {
	found := map[string]bool{}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "check-ignore", "--stdin", "-z")
	cmd.Stdin = strings.NewReader(strings.Join(paths, "\x00") + "\x00")
	out, _ := cmd.Output() // exits 1 when nothing is ignored
	for _, path := range strings.Split(string(out), "\x00") {
		found[path] = true
	}
	return found
}

// changedLines returns the lines git says were removed and added in paths
// since base, or since the last commit when base is "".
func changedLines(ctx context.Context, dir, base string, paths []string) (removed, added map[string]string) {
	removed, added = map[string]string{}, map[string]string{}
	args := append([]string{"diff", "--no-renames", "--no-ext-diff", "--no-color", "--relative", "-U0", firstOf(base, "HEAD"), "--"}, paths...)
	out, err := git(ctx, dir, args...)
	if err != nil {
		return removed, added
	}
	path, before := "", ""
	header := true
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			header, path = true, ""
		case strings.HasPrefix(line, "@@"):
			header = false
		case header && strings.HasPrefix(line, "--- "):
			before = strings.TrimPrefix(strings.TrimRight(line[4:], "\t"), "a/")
		case header && strings.HasPrefix(line, "+++ "):
			path = strings.TrimPrefix(strings.TrimRight(line[4:], "\t"), "b/")
			if path == "/dev/null" {
				path = before
			}
		case !header && strings.HasPrefix(line, "-"):
			removed[path] += line[1:] + "\n"
		case !header && strings.HasPrefix(line, "+"):
			added[path] += line[1:] + "\n"
		}
	}
	return removed, added
}

// commitBefore is the commit a checkout was on when the session started.
func commitBefore(ctx context.Context, dir string, start time.Time) string {
	if start.IsZero() {
		return ""
	}
	out, err := git(ctx, dir, "rev-list", "-1", "--before="+start.UTC().Format(time.RFC3339), "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// committedSince lists the files that differ between commit and HEAD.
func committedSince(ctx context.Context, dir, commit string) []string {
	if commit == "" {
		return nil
	}
	out, err := git(ctx, dir, "diff", "--name-only", "--no-renames", "--relative", "-z", commit, "HEAD")
	if err != nil {
		return nil
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 })
}

// filesAt is what commit holds, or HEAD when the session is older than every
// commit here.
func filesAt(ctx context.Context, dir, commit string) map[string]bool {
	out, err := git(ctx, dir, "ls-tree", "-r", "--name-only", "-z", firstOf(commit, "HEAD"))
	files := map[string]bool{}
	if err == nil {
		for _, path := range strings.Split(out, "\x00") {
			files[path] = true
		}
	}
	return files
}

// uncommitted lists files that differ from the last commit, untracked included.
func uncommitted(ctx context.Context, dir string) []string {
	var paths []string
	for _, args := range [][]string{{"diff", "--name-only", "--no-renames", "--relative", "-z", "HEAD"}, {"ls-files", "--others", "--exclude-standard", "-z"}} {
		if out, err := git(ctx, dir, args...); err == nil {
			for _, path := range strings.Split(out, "\x00") {
				if path != "" {
					paths = append(paths, path)
				}
			}
		}
	}
	return paths
}

// FromGit stands in for a transcript when an agent leaves none codemap can
// read: it knows what changed since ref, and nothing about who opened what.
func FromGit(ctx context.Context, root, ref string) (*Session, error) {
	out, err := git(ctx, root, "diff", "--name-only", "--no-renames", "--relative", "-z", ref, "--")
	if err != nil {
		return nil, err
	}
	s := newSession(SourceGit, ref, "")
	s.Agents = []Agent{{Name: "git", Main: true}}
	paths := strings.Split(out, "\x00")
	if untracked, err := git(ctx, root, "ls-files", "--others", "--exclude-standard", "-z"); err == nil {
		paths = append(paths, strings.Split(untracked, "\x00")...)
	}
	for _, path := range paths {
		if path != "" {
			s.Touches = append(s.Touches, Touch{Path: path, Dir: root, Kind: Edited, Whole: true})
		}
	}
	return s, nil
}

// copiesDiffer compares one file across checkouts that still exist.
func copiesDiffer(trees []Worktree, path string) bool {
	var first []byte
	seen := false
	for _, tree := range trees {
		data, err := os.ReadFile(filepath.Join(tree.Path, filepath.FromSlash(path)))
		if tree.Gone || err != nil {
			continue
		}
		if seen && !bytes.Equal(first, data) {
			return true
		}
		first, seen = data, true
	}
	return false
}
