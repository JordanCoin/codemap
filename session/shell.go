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
		if name == "git" && len(rest) > 0 && (rest[0] == "mv" || rest[0] == "rm") {
			name, rest = rest[0], rest[1:]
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
		if shellWriters[name] || ((name == "sed" || name == "perl") && hasInPlace(rest)) {
			kind = Edited
		}
		for _, word := range rest {
			add(word, kind)
		}
		if strings.Contains(args[0], "/") {
			add(args[0], Named)
		}
	}
	return touches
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
