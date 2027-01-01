package render

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"regexp"
	"sort"
	"strings"

	"codemap/scanner"
)

var sgrPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// visibleLen is the byte length without colour codes, so a terminal and a pipe
// get the same tree.
func visibleLen(s string) int { return len(sgrPattern.ReplaceAllString(s, "")) }

// TreeWithin prints the project tree cut down to maxBytes, giving up the least
// useful lines first: the insides of tests directories, then depth, then, for
// one huge flat directory, file lines. The header and the hub list are always
// whole, and the last line says what was cut.
func TreeWithin(w io.Writer, project scanner.Project, maxBytes int) {
	var cut treeCuts
	at := func(depth int) string {
		p := project
		p.Depth = depth
		var buf bytes.Buffer
		treeWith(&buf, p, cut)
		return buf.String()
	}
	out := at(project.Depth)
	whole := visibleLen(out)
	if whole <= maxBytes {
		_, _ = io.WriteString(w, out)
		return
	}

	var cuts []string
	cut.foldTests = true
	if shorter := at(project.Depth); visibleLen(shorter) < visibleLen(out) {
		out = shorter
		cuts = append(cuts, "tests directories to one line")
	}
	if visibleLen(out) > maxBytes {
		// Every deeper tree is longer, so the first that does not fit ends this.
		depth := 1
		out = at(depth)
		for project.Depth == 0 || depth+1 < project.Depth {
			next := at(depth + 1)
			if visibleLen(next) > maxBytes {
				break
			}
			depth, out = depth+1, next
		}
		if visibleLen(out) <= maxBytes {
			out = openCheapest(at, &cut, depth, out, maxBytes)
		}
		cuts = append(cuts, fmt.Sprintf("the rest to depth %d, deeper where it fits", depth))
	}
	if visibleLen(out) > maxBytes {
		var trailer bytes.Buffer
		printHubTrailer(&trailer, project)
		body := strings.SplitAfter(strings.TrimSuffix(out, trailer.String()), "\n")
		budget := maxBytes - visibleLen(trailer.String())
		kept := 0
		for kept < len(body) && visibleLen(body[kept]) <= budget {
			budget -= visibleLen(body[kept])
			kept++
		}
		// The last element is the empty string after the final newline.
		cuts = append(cuts, fmt.Sprintf("%d more lines", len(body)-1-kept))
		out = strings.Join(body[:kept], "") + trailer.String()
	}
	fmt.Fprintf(w, "%sTree cut to stay under %d bytes (whole: %d): %s. codemap <dir> opens one directory; --depth 0 lifts the limit\n",
		out, maxBytes, whole, strings.Join(cuts, ", "))
}

// openCheapest spends what is left of maxBytes on directories the depth limit
// closed, smallest listing first, so the most directories get their names
// shown. Opening one can uncover more, so it repeats until nothing else fits.
func openCheapest(at func(int) string, cut *treeCuts, depth int, out string, maxBytes int) string {
	type closed struct {
		path string
		size int
	}
	for {
		var dirs []closed
		cut.onCut = func(path string, size int) { dirs = append(dirs, closed{path, size}) }
		at(depth)
		cut.onCut = nil
		sort.Slice(dirs, func(i, j int) bool {
			if dirs[i].size != dirs[j].size {
				return dirs[i].size < dirs[j].size
			}
			return dirs[i].path < dirs[j].path
		})

		// Each size ignores the "... N files" line it replaces, so what is
		// picked here fits.
		open := maps.Clone(cut.open)
		if open == nil {
			open = map[string]bool{}
		}
		left := maxBytes - visibleLen(out)
		before := len(open)
		for _, dir := range dirs {
			if dir.size > left {
				break
			}
			left -= dir.size
			open[dir.path] = true
		}
		if len(open) == before {
			return out
		}
		previous := cut.open
		cut.open = open
		opened := at(depth)
		if visibleLen(opened) > maxBytes {
			cut.open = previous
			return out
		}
		out = opened
	}
}
