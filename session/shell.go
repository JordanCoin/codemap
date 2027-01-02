package session

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Commands that print a file's content, and commands that change the files
// they name. Everything else only names a file: `go test x_test.go` and
// `git add x.go` do not show what is in it.
var (
	shellReaders = map[string]bool{"cat": true, "bat": true, "head": true, "tail": true, "less": true, "more": true, "nl": true, "sed": true, "awk": true, "gawk": true}
	shellWriters = map[string]bool{"tee": true, "rm": true, "mv": true}
	shellPrefix  = map[string]bool{"sudo": true, "command": true, "time": true, "env": true, "nohup": true, "exec": true, "then": true, "do": true, "else": true, "if": true, "!": true, "{": true, "(": true}
	shellAssign  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	shellHeredoc = regexp.MustCompile(`<<-?\s*['"\\]?([A-Za-z_][A-Za-z0-9_]*)`)
)

// shell reads one command: the files it names, the worktrees it adds, and
// whether it runs a script that writes files codemap cannot name.
func (s *Session) shell(command, dir string) []Touch {
	command = expandLoops(expandAssigned(command))
	s.Added = append(s.Added, addedTrees(command, dir)...)
	touches := shellTouches(command, dir)
	if scriptRunner.MatchString(command) {
		found, blind := scriptWrites(command, dir)
		touches = append(touches, found...)
		if blind {
			s.Scripts++
		}
	}
	return touches
}

var (
	shellVariable = regexp.MustCompile(`(?m)(?:^|[;&|(]|export)[ \t]*([A-Za-z_][A-Za-z0-9_]*)=("[^"$` + "`" + `\n]*"|'[^'\n]*'|[^\s;&|"'$` + "`" + `()]+)`)
	shellUse      = regexp.MustCompile(`\$(?:\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))`)
)

// expandAssigned fills in variables the same command set to a plain string.
func expandAssigned(command string) string {
	if !strings.Contains(command, "$") {
		return command
	}
	values := map[string]string{}
	for _, m := range shellVariable.FindAllStringSubmatch(command, -1) {
		values[m[1]] = strings.Trim(m[2], `"'`)
	}
	if len(values) == 0 {
		return command
	}
	return shellUse.ReplaceAllStringFunc(command, func(use string) string {
		m := shellUse.FindStringSubmatch(use)
		if value, ok := values[firstOf(m[1], m[2])]; ok {
			return value
		}
		return use
	})
}

var (
	shellLoop    = regexp.MustCompile(`(?s)\bfor[ \t]+([A-Za-z_][A-Za-z0-9_]*)[ \t]+in[ \t]+([^;\n]*)[;\n]\s*do\b(.*?)\bdone\b`)
	shellComplex = regexp.MustCompile("[$`*?{]")
)

// maxLoopWords bounds how far one loop is written out.
const maxLoopWords = 200

// expandLoops writes out `for f in a b; do ...; done` when its words are plain
// names, one copy of the body for each.
func expandLoops(command string) string {
	return shellLoop.ReplaceAllStringFunc(command, func(loop string) string {
		m := shellLoop.FindStringSubmatch(loop)
		segments := shellSegments(m[2])
		if shellComplex.MatchString(m[2]) || len(segments) != 1 || len(segments[0]) > maxLoopWords || strings.Contains(m[3], "<<") {
			return loop
		}
		var out strings.Builder
		for _, word := range segments[0] {
			body := shellUse.ReplaceAllStringFunc(m[3], func(use string) string {
				if name := shellUse.FindStringSubmatch(use); firstOf(name[1], name[2]) == m[1] {
					return word.text
				}
				return use
			})
			out.WriteString(body)
			out.WriteString("\n")
		}
		return out.String()
	})
}

// gitCommand strips git's own options and returns the directory -C names.
func gitCommand(args []string, dir string) ([]string, string) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if (args[0] == "-C" || args[0] == "-c") && len(args) > 1 {
			if args[0] == "-C" {
				dir = absDir(dir, args[1])
			}
			args = args[1:]
		}
		args = args[1:]
	}
	return args, dir
}

// addedTrees finds git worktree add. A worktree removed later is gone from
// git worktree list, and this is the only record of where it was.
func addedTrees(command, dir string) []AddedTree {
	if !strings.Contains(command, "worktree") {
		return nil
	}
	var added []AddedTree
	for _, words := range shellSegments(stripHeredocs(command)) {
		var args []string
		for _, w := range words {
			if w.op {
				break
			}
			args = append(args, w.text)
		}
		for len(args) > 0 && (shellPrefix[args[0]] || shellAssign.MatchString(args[0])) {
			args = args[1:]
		}
		if len(args) > 1 && args[0] == "cd" && !strings.ContainsAny(args[1], "$*`~") {
			dir = absDir(dir, args[1])
			continue
		}
		if len(args) == 0 || filepath.Base(args[0]) != "git" {
			continue
		}
		rest, at := gitCommand(args[1:], dir)
		// A removal names a worktree that an earlier session may have added.
		if len(rest) < 3 || rest[0] != "worktree" || (rest[1] != "add" && rest[1] != "remove") {
			continue
		}
		for rest = rest[2:]; len(rest) > 0 && strings.HasPrefix(rest[0], "-"); rest = rest[1:] {
			if (rest[0] == "-b" || rest[0] == "-B" || rest[0] == "--reason") && len(rest) > 1 {
				rest = rest[1:]
			}
		}
		if len(rest) > 0 && !strings.ContainsAny(rest[0], "$*`~") {
			added = append(added, AddedTree{Path: absDir(at, rest[0]), Dir: at})
		}
	}
	return added
}

var (
	scriptRunner  = regexp.MustCompile(`\b(?:python[0-9.]*|node|ruby|perl|bun|deno)\b[^\n]*(?:<<|\s-[ce]\b)`)
	scriptAssign  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(?:pathlib\.)?(?:Path\()?["']([^"'\n]+)["']`)
	scriptWriteTo = regexp.MustCompile(`(?:\bopen\(\s*|\bPath\(\s*)(?:["']([^"'\n]+)["']|([A-Za-z_][A-Za-z0-9_]*))\s*(?:,\s*(?:mode\s*=\s*)?["'][wax]|\)\.write_)`)
	scriptNodeTo  = regexp.MustCompile(`\b(?:writeFile|writeFileSync|appendFile|appendFileSync)\(\s*(?:["']([^"'\n]+)["']|([A-Za-z_][A-Za-z0-9_]*))\s*,`)
	scriptMethod  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\.write_(?:text|bytes)\(`)
	scriptWrites_ = regexp.MustCompile(`\.write\(|write_text|write_bytes|writeFile|appendFile|File\.write|json\.dump\(`)
)

// scriptWrites reads the write calls of an inline script whose target is a
// quoted path, or a variable the script sets to one. blind says the script
// writes and no target could be read.
func scriptWrites(command, dir string) (touches []Touch, blind bool) {
	if !scriptWrites_.MatchString(command) {
		return nil, false
	}
	if at := cdBefore(command); at != "" {
		dir = absDir(dir, at)
	}
	// The value a variable has at a write is the last one assigned above it.
	assigned := scriptAssign.FindAllStringSubmatchIndex(command, -1)
	valueAt := func(name string, at int) string {
		value := ""
		for _, m := range assigned {
			if m[0] < at && command[m[2]:m[3]] == name {
				value = command[m[4]:m[5]]
			}
		}
		return value
	}
	seen := map[string]bool{"": true}
	add := func(path string) {
		if !seen[path] {
			seen[path] = true
			touches = append(touches, Touch{Path: path, Dir: dir, Kind: Edited, Shell: true, MustExist: true})
		}
	}
	for _, form := range []*regexp.Regexp{scriptWriteTo, scriptNodeTo} {
		for _, m := range form.FindAllStringSubmatchIndex(command, -1) {
			if m[2] >= 0 {
				add(command[m[2]:m[3]])
			} else {
				add(valueAt(command[m[4]:m[5]], m[0]))
			}
		}
	}
	for _, m := range scriptMethod.FindAllStringSubmatchIndex(command, -1) {
		add(valueAt(command[m[2]:m[3]], m[0]))
	}
	return touches, len(touches) == 0
}

var leadingCd = regexp.MustCompile(`^\s*cd\s+["']?([^\s"';&$]+)`)

func cdBefore(command string) string {
	if m := leadingCd.FindStringSubmatch(command); m != nil {
		return m[1]
	}
	return ""
}

// shellTouches lists the words of a command line that could be files. It is
// not a shell: variables, globs and scripts passed to an interpreter are not
// followed, so a miss is possible and an invented path is dropped later
// because it does not exist.
func shellTouches(command, dir string) []Touch {
	if strings.Contains(command, "*** Begin Patch") {
		touches := patchTouches(command)
		for i := range touches {
			touches[i].Dir = dir
		}
		return touches
	}
	var touches []Touch
	add := func(word string, kind Kind) {
		if word == "" || strings.ContainsAny(word, "$*?`\n") || strings.HasPrefix(word, "-") {
			return
		}
		// rg and compilers print path:line, and people paste it back.
		if i := strings.IndexByte(word, ':'); i > 1 {
			word = word[:i]
		}
		touches = append(touches, Touch{Path: word, Dir: dir, Kind: kind, Shell: true, MustExist: true})
	}
	for _, words := range shellSegments(stripHeredocs(command)) {
		var args []string
		for i := 0; i < len(words); i++ {
			if words[i].op {
				if i+1 < len(words) {
					if strings.HasPrefix(words[i].text, ">") {
						add(words[i+1].text, Edited)
					} else {
						add(words[i+1].text, Opened)
					}
					i++
				}
				continue
			}
			args = append(args, words[i].text)
		}
		for len(args) > 0 && (shellPrefix[args[0]] || shellAssign.MatchString(args[0])) {
			args = args[1:]
		}
		if len(args) == 0 {
			continue
		}
		name, rest := filepath.Base(args[0]), args[1:]
		here := dir
		if name == "git" {
			rest, dir = gitCommand(rest, dir)
			if len(rest) > 0 && (rest[0] == "mv" || rest[0] == "rm") {
				name, rest = rest[0], rest[1:]
			} else if restored := restoredPaths(rest); restored != nil {
				name, rest = "git checkout", restored
			} else if len(rest) > 0 && rest[0] == "show" {
				for _, word := range rest[1:] {
					if _, path, ok := strings.Cut(word, ":"); ok { // git show REV:path
						add(strings.TrimPrefix(path, "./"), Opened)
					}
				}
			}
		}
		switch {
		case name == "cd" || name == "pushd":
			if len(rest) > 0 && !strings.ContainsAny(rest[0], "$*`~") && rest[0] != "-" {
				if filepath.IsAbs(rest[0]) || dir == "" {
					dir = rest[0]
				} else {
					dir = filepath.Join(dir, rest[0])
				}
			}
			continue
		case (name == "bash" || name == "sh" || name == "zsh") && len(rest) > 1 && strings.HasPrefix(rest[0], "-") && strings.HasSuffix(rest[0], "c"):
			touches = append(touches, shellTouches(rest[1], dir)...)
			continue
		}
		kind := Named
		if shellReaders[name] {
			kind = Opened
		}
		if name == "mv" && len(rest) > 1 {
			to := rest[len(rest)-1]
			for _, from := range rest[:len(rest)-1] {
				add(filepath.Join(to, filepath.Base(from)), Edited)
			}
		}
		if shellWriters[name] || name == "git checkout" || ((name == "sed" || name == "perl") && hasInPlace(rest)) {
			kind = Edited
		}
		for i, word := range rest {
			n := len(touches)
			add(word, kind)
			if len(touches) > n && (name == "rm" || name == "mv" && i < len(rest)-1) {
				touches[n].Tree = true
				if name == "mv" && len(rest) > 1 {
					touches[n].To = rest[len(rest)-1]
				}
			}
			// A glob names files only the shell knew then. Of sed's words only
			// the last is surely a file.
			if kind == Edited && strings.ContainsAny(word, "*?") && !strings.ContainsAny(word, "$`") && (i == len(rest)-1 || name == "rm" || name == "mv") {
				touches = append(touches, Touch{Path: word, Dir: dir, Kind: Edited, Shell: true, Glob: true})
			}
		}
		if name == "cp" && len(rest) > 1 {
			to := rest[len(rest)-1]
			add(to, Edited)
			for _, from := range rest[:len(rest)-1] {
				add(filepath.Join(to, filepath.Base(from)), Edited)
			}
		}
		if strings.Contains(args[0], "/") {
			add(args[0], Named)
		}
		dir = here
	}
	return touches
}

// restoredPaths lists the files `git checkout -- FILE` or `git restore FILE`
// puts back. nil: args is another command.
func restoredPaths(args []string) []string {
	if len(args) < 2 {
		return nil
	}
	switch args[0] {
	case "checkout":
		for i, arg := range args {
			if arg == "--" {
				return args[i+1:]
			}
		}
	case "restore":
		var paths []string
		staged, worktree := false, false
		for i := 1; i < len(args); i++ {
			switch arg := args[i]; {
			case arg == "--staged" || arg == "-S":
				staged = true
			case arg == "--worktree" || arg == "-W":
				worktree = true
			case arg == "-s" || arg == "--source":
				i++
			case !strings.HasPrefix(arg, "-"):
				paths = append(paths, arg)
			}
		}
		if staged && !worktree {
			return nil // only the index
		}
		return paths
	}
	return nil
}

func hasInPlace(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--in-place") ||
			(strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "i")) {
			return true
		}
	}
	return false
}

func stripHeredocs(command string) string {
	if !strings.Contains(command, "<<") {
		return command
	}
	var kept []string
	end := ""
	for _, line := range strings.Split(command, "\n") {
		if end != "" {
			if strings.TrimSpace(line) == end {
				end = ""
			}
			continue
		}
		if m := shellHeredoc.FindStringSubmatchIndex(line); m != nil && !strings.Contains(line, "<<<") {
			end = line[m[2]:m[3]]
			rest := strings.TrimLeft(line[m[1]:], `'"`)
			line = line[:m[0]] + rest
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

type shellWord struct {
	text string
	op   bool // a redirection; the next word is its target
}

// shellSegments splits a command line into simple commands.
func shellSegments(command string) [][]shellWord {
	var segments [][]shellWord
	var segment []shellWord
	var word strings.Builder
	started := false
	endWord := func() {
		if started {
			segment = append(segment, shellWord{text: word.String()})
		}
		word.Reset()
		started = false
	}
	endSegment := func() {
		endWord()
		if len(segment) > 0 {
			segments = append(segments, segment)
		}
		segment = nil
	}
	quote := byte(0)
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(command) {
				i++
				word.WriteByte(command[i])
			} else {
				word.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, started = c, true
		case c == '\\' && i+1 < len(command):
			i++
			if command[i] != '\n' {
				word.WriteByte(command[i])
				started = true
			}
		case c == '#' && !started:
			for i+1 < len(command) && command[i+1] != '\n' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '>' || c == '<':
			// 2>&1 and 2>/dev/null: the number belongs to the operator.
			if n := word.String(); started && strings.Trim(n, "0123456789&") == "" {
				word.Reset()
				started = false
			}
			endWord()
			op := string(c)
			for i+1 < len(command) && (command[i+1] == '>' || command[i+1] == '<') {
				i++
				op += string(command[i])
			}
			if i+1 < len(command) && command[i+1] == '&' {
				for i+1 < len(command) && !strings.ContainsRune(" \t\n;|", rune(command[i+1])) {
					i++
				}
				continue
			}
			segment = append(segment, shellWord{text: op, op: true})
		case c == '&' && i+1 < len(command) && command[i+1] == '>':
			endWord()
		case c == ';' || c == '|' || c == '&' || c == '\n' || c == '(' || c == ')':
			endSegment()
		default:
			word.WriteByte(c)
			started = true
		}
	}
	endSegment()
	return segments
}
