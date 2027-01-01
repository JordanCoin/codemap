package scanner

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"sync"

	"codemap/limits"
)

type walkMemoKey struct{}

// walkMemo remembers the file walks of one operation. A scan and the graph
// built from it used to walk the same tree four or five times.
type walkMemo struct {
	mu    sync.Mutex
	walks map[string][]FileInfo // by root: every file, before any filter
}

// ShareWalks returns a context under which the files of a root are walked once,
// whatever filters each caller has. Use it for the length of one command or request, never
// for a process that outlives it: files that appear later are not seen. The
// ignore cache passed to a walk that is answered from memory stays as it was.
func ShareWalks(ctx context.Context) context.Context {
	if ctx.Value(walkMemoKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, walkMemoKey{}, &walkMemo{walks: make(map[string][]FileInfo)})
}

// ScanFilesBounded walks like ScanFiles but keeps at most the configured
// number of files (limits.ScanFileBound) and reports how many matched in
// total, so a caller can say "scanned N of M" instead of presenting the
// prefix as the repository. The walk continues past the bound to count; a
// repo that is too large to graph is still cheap to measure.
func ScanFilesBounded(ctx context.Context, root string, cache *GitIgnoreCache, filters Filters) ([]FileInfo, int, error) {
	memo, _ := ctx.Value(walkMemoKey{}).(*walkMemo)
	if memo == nil || cache == nil {
		return walkFiles(ctx, root, cache, filters)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	memo.mu.Lock()
	defer memo.mu.Unlock()
	key := cache.root + "\x00" + root
	if filters.IncludeSymlinks {
		key += "\x00symlinks"
	}
	all, known := memo.walks[key]
	if !known {
		var err error
		if all, _, err = walkFiles(ctx, root, cache, Filters{MaxFiles: -1, IncludeSymlinks: filters.IncludeSymlinks}); err != nil {
			return nil, 0, err
		}
		memo.walks[key] = all
	}
	files := slices.Clone(all)
	if len(filters.Only) > 0 || len(filters.Exclude) > 0 {
		excluded := make(map[string]bool)
		files = slices.DeleteFunc(files, func(f FileInfo) bool {
			return !shouldIncludeFile(filepath.FromSlash(f.Path), f.Ext, filters.Only, filters.Exclude) ||
				inExcludedDir(path.Dir(f.Path), filters.Exclude, excluded)
		})
	}
	total := len(files)
	if bound := limits.ScanFileBound(filters.MaxFiles); bound > 0 && total > bound {
		files = files[:bound]
	}
	return files, total, nil
}

// inExcludedDir reports whether a walk would have skipped dir, a slash path
// relative to the root, or a directory above it.
func inExcludedDir(dir string, exclude []string, known map[string]bool) bool {
	if dir == "." {
		return false
	}
	skip, ok := known[dir]
	if !ok {
		skip = slices.ContainsFunc(exclude, func(pattern string) bool { return excludesDir(filepath.FromSlash(dir), pattern) }) ||
			inExcludedDir(path.Dir(dir), exclude, known)
		known[dir] = skip
	}
	return skip
}
