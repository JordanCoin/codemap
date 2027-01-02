package session

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// disk answers what a repository's checkouts hold now and held when the
// session started. Each git question is asked once, and only when needed.
type disk struct {
	ctx     context.Context
	l       *locator
	start   time.Time
	now     map[string]bool
	atStart map[int]map[string]bool
	changes map[int][]string
	differs map[int]map[string]bool // from the start; nil when git cannot tell
	// What the session's commands did so far, in time order: files it took
	// away, and files it put somewhere new.
	removed map[editKey]bool
	made    map[editKey]bool
}

func newDisk(ctx context.Context, l *locator, start time.Time) *disk {
	return &disk{ctx, l, start, map[string]bool{}, map[int]map[string]bool{}, map[int][]string{}, map[int]map[string]bool{}, map[editKey]bool{}, map[editKey]bool{}}
}

// standIn is the checkout to ask about tree. A removed worktree has no files
// left, so the main checkout answers for it.
func (d *disk) standIn(tree int) int {
	if d.l.trees[tree].Gone {
		return 0
	}
	return tree
}

func (d *disk) exists(tree int, rel string) bool {
	path := filepath.Join(d.l.trees[d.standIn(tree)].Path, filepath.FromSlash(rel))
	found, known := d.now[path]
	if !known {
		found = isFile(path)
		d.now[path] = found
	}
	return found
}

func (d *disk) startFiles(tree int) map[string]bool {
	tree = d.standIn(tree)
	if d.atStart[tree] == nil {
		dir := d.l.trees[tree].Path
		d.atStart[tree] = filesAt(d.ctx, dir, commitBefore(d.ctx, dir, d.start))
	}
	return d.atStart[tree]
}

// known says whether rel is, or was at the start, a file: a command names
// files that a later one deletes.
func (d *disk) known(tree int, rel string) bool {
	return d.exists(tree, rel) || d.startFiles(tree)[rel]
}

// changed lists the files that differ from the start of the session.
func (d *disk) changed(tree int) []string {
	if d.l.trees[tree].Gone {
		return nil
	}
	if _, asked := d.changes[tree]; !asked {
		dir := d.l.trees[tree].Path
		paths := append(uncommitted(d.ctx, dir), committedSince(d.ctx, dir, commitBefore(d.ctx, dir, d.start))...)
		slices.Sort(paths)
		d.changes[tree] = slices.Compact(paths)
	}
	return d.changes[tree]
}

// within lists the files under dir that are gone now and that no earlier
// command took away.
func (d *disk) within(tree int, dir string) []string {
	var found []string
	add := func(path string) {
		if strings.HasPrefix(path, dir+"/") && !d.exists(tree, path) && !d.removed[editKey{tree, path}] {
			found = append(found, path)
		}
	}
	for path := range d.startFiles(tree) {
		add(path)
	}
	for key := range d.made {
		if key.tree == tree && !d.startFiles(tree)[key.path] {
			add(key.path)
		}
	}
	slices.Sort(found)
	return found
}

// unchanged says whether rel, in a checkout, is as it was before the session:
// what the session did to it was undone. It says no when git cannot tell.
func (d *disk) unchanged(tree int, rel string) bool {
	if d.l.trees[tree].Gone || !d.startFiles(tree)[rel] {
		return false
	}
	if _, asked := d.differs[tree]; !asked {
		d.differs[tree] = nil
		dir := d.l.trees[tree].Path
		if base := commitBefore(d.ctx, dir, d.start); base != "" {
			if out, err := git(d.ctx, dir, "diff", "--name-only", "--no-renames", "--relative", "-z", base); err == nil {
				d.differs[tree] = map[string]bool{}
				for _, path := range strings.Split(out, "\x00") {
					d.differs[tree][path] = true
				}
			}
		}
	}
	return d.differs[tree] != nil && !d.differs[tree][rel]
}

// files names the files behind a directory that was moved or removed whole,
// and behind a glob. ok is false when touch is neither.
func (d *disk) files(touch Touch, tree int, rel, abs string) (found []Touch, ok bool) {
	add := func(path string) {
		file := touch
		file.Path, file.To, file.Glob = path, "", false
		found = append(found, file)
	}
	switch {
	case touch.Glob:
		// Only what really changed: the shell knew the matches, not the log.
		for _, path := range d.changed(tree) {
			if !d.startFiles(tree)[path] && !d.made[editKey{tree, path}] {
				continue // not there yet, as far as the log tells
			}
			if hit, _ := filepath.Match(filepath.FromSlash(rel), filepath.FromSlash(path)); hit && !d.removed[editKey{tree, path}] {
				add(filepath.Join(d.l.trees[tree].Path, filepath.FromSlash(path)))
			}
		}
		return found, true
	case touch.Tree && !d.known(tree, rel):
		for _, path := range d.within(tree, rel) {
			rest := filepath.FromSlash(strings.TrimPrefix(path, rel+"/"))
			d.removed[editKey{tree, path}] = true
			add(filepath.Join(abs, rest))
			to, known := Touch{Path: touch.To, Dir: touch.Dir}.abs()
			if touch.To == "" || !known {
				continue
			}
			// mv DIR TO renames DIR, or puts it inside TO when TO exists.
			at, name, ok := d.l.locate(filepath.Join(to, rest))
			if inside := filepath.Join(to, filepath.Base(abs), rest); !ok || !d.exists(at, name) {
				if at2, name2, ok := d.l.locate(inside); ok && d.exists(at2, name2) {
					at, name, to = at2, name2, filepath.Join(to, filepath.Base(abs))
				}
			}
			if !ok {
				continue
			}
			d.made[editKey{at, name}], d.removed[editKey{at, name}] = true, false
			if d.exists(at, name) && !d.startFiles(at)[name] {
				add(filepath.Join(to, rest))
			}
		}
		return found, len(found) > 0
	}
	return nil, false
}
