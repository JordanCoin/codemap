package render

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"

	"codemap/scanner"
)

var sgrPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// visibleLen is the byte length without colour codes, so a terminal and a pipe
// get the same tree.
func visibleLen(s string) int { return len(sgrPattern.ReplaceAllString(s, "")) }

// TreeWithin prints the project tree at the greatest depth, up to
// project.Depth, whose output fits maxBytes, and says so when that is not the
// whole tree. The header and the hub list are always whole: when even depth 1
// is too long, its file lines are cut instead.
func TreeWithin(w io.Writer, project scanner.Project, maxBytes int) {
	at := func(depth int) string {
		p := project
		p.Depth = depth
		var buf bytes.Buffer
		Tree(&buf, p)
		return buf.String()
	}
	full := at(project.Depth)
	fullLen := visibleLen(full)
	if fullLen <= maxBytes {
		_, _ = io.WriteString(w, full)
		return
	}

	// Every deeper tree is longer, so the first that does not fit ends this.
	depth, out := 1, at(1)
	for project.Depth == 0 || depth+1 < project.Depth {
		next := at(depth + 1)
		if visibleLen(next) > maxBytes {
			break
		}
		depth, out = depth+1, next
	}

	cut := ""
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
		cut = fmt.Sprintf(" and %d more lines", len(body)-1-kept)
		out = strings.Join(body[:kept], "") + trailer.String()
	}
	fmt.Fprintf(w, "%sTree cut below depth %d%s to stay under %d bytes (whole: %d). codemap <dir> opens one directory; --depth 0 prints everything\n",
		out, depth, cut, maxBytes, fullLen)
}
