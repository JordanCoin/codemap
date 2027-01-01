package render

import (
	"crypto/sha256"
	"fmt"
	"io"
	pathpkg "path"
	"sort"
	"strings"
)

// minAlikeDirs is how many sibling directories must hold the same names before
// they print as one entry.
const minAlikeDirs = 4

// maxAlikeNames bounds the directory names one folded entry lists, in bytes.
const maxAlikeNames = 600

// dirShape identifies a directory by every name below it, at any depth. Two
// directories with one shape differ only in their own name and in content.
func dirShape(node *treeNode) string {
	if node.shape != "" {
		return node.shape
	}
	names := make([]string, 0, len(node.children))
	for name := range node.children {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		child := node.children[name]
		if child.isFile {
			fmt.Fprintf(h, "f%q", name)
		} else {
			fmt.Fprintf(h, "d%q%x", name, dirShape(child))
		}
	}
	node.shape = string(h.Sum(nil))
	return node.shape
}

// foldAlikeDirs keeps the first of every minAlikeDirs+ siblings with one shape
// and returns the groups by that first member. A directory whose line carries
// information of its own (a hub, an untracked tree) is never folded.
func foldAlikeDirs(dirs []*treeNode, marks *treeMarks) ([]*treeNode, map[*treeNode][]*treeNode) {
	if len(dirs) < minAlikeDirs {
		return dirs, nil
	}
	byShape := make(map[string][]*treeNode)
	for _, dir := range dirs {
		if !marks.distinct[dir.path] {
			byShape[dirShape(dir)] = append(byShape[dirShape(dir)], dir)
		}
	}
	var kept []*treeNode
	alike := make(map[*treeNode][]*treeNode)
	for _, dir := range dirs {
		group := byShape[dirShape(dir)]
		if marks.distinct[dir.path] || len(group) < minAlikeDirs {
			kept = append(kept, dir)
		} else if group[0] == dir {
			kept = append(kept, dir)
			alike[dir] = group
		}
	}
	return kept, alike
}

// printAlikeDirs prints one group: every directory name that fits, then the
// contents they share, once and without per-file line counts, which differ.
func printAlikeDirs(w io.Writer, group []*treeNode, lead, prefix string, isLast bool, marks *treeMarks, currentDepth, maxDepth int) {
	var size int64
	files := 0
	var names []string
	used := 0
	for _, dir := range group {
		count, bytes := getDirStats(dir)
		files += count
		size += bytes
		if used += len(dir.name) + 2; used <= maxAlikeNames {
			names = append(names, dir.name)
		}
	}
	list := strings.Join(names, ", ")
	if more := len(group) - len(names); more > 0 {
		list += fmt.Sprintf(", +%d more", more)
	}
	fmt.Fprintf(w, "%s%s  %d directories, same file names in each:%s %s %s(%s)%s\n",
		lead, BoldBlue, len(group), Reset, list, Dim, marks.stats(files, size), Reset)

	if maxDepth > 0 && currentDepth >= maxDepth {
		return
	}
	shared := *marks
	shared.lines, shared.shared = nil, true
	printTreeNode(w, group[0], prefix, isLast, &shared, currentDepth+1, maxDepth)
}

// isTestsTree reports whether dir holds a project's tests by name. A nested
// "test" can be a shipped package (django/test), so that name counts only at
// the root.
func isTestsTree(dir *treeNode) bool {
	name := pathpkg.Base(dir.path)
	if name == "test" {
		return dir.path == name
	}
	return testDirNames[name]
}
