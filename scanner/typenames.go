package scanner

import (
	"maps"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// Java, Kotlin, Scala and PHP name a class, not a file, and a class of the
// file's own package needs no import at all. Their edges come from names: a
// file links to the files declaring the types, and the top-level functions, its
// imports and its code name.
//
// This is name resolution as the languages define it (own file, explicit
// import, own package, wildcard import, full name), not type checking: a member
// reached without naming its type gets no edge.

const typeNameNote = "edges matched by name; a member used without naming its type, or a class named only in a string or config file, gets no edge"

// nameDialect is what the lexer has to know about a language.
type nameDialect struct {
	nestedComments bool // /* /* */ */
	templates      bool // "${code}"
	php            bool
}

var nameDialects = map[string]nameDialect{
	"java":   {},
	"kotlin": {nestedComments: true, templates: true},
	"scala":  {nestedComments: true, templates: true},
	"php":    {php: true},
}

// resolvesTypeNames reports whether a language's imports are resolved here.
func resolvesTypeNames(language string) bool {
	_, ok := nameDialects[language]
	return ok
}

// namesType reports whether an import names a type to look up, not a path: a
// PHP include has a separator or an extension, a use has neither.
func namesType(language, imp string) bool {
	return resolvesTypeNames(language) && (language != "php" || !strings.ContainsAny(imp, "/."))
}

// nameIndex holds what a group of languages declares, by full name with dots.
type nameIndex struct {
	types   map[string][]string
	members map[string][]string // top-level functions and values
	// Full names declared as an extension.
	extensions map[string]bool
}

func (ix nameIndex) addType(name, file string)   { ix.types[name] = append(ix.types[name], file) }
func (ix nameIndex) addMember(name, file string) { ix.members[name] = append(ix.members[name], file) }

// nameFile is what one file declares and names.
type nameFile struct {
	path     string
	language string
	scopes   []string // packages whose names are visible unqualified, innermost first
	types    []string // declared, full names
	members  []string
	// Members with a receiver. A plain call reaches one only through an import:
	// contains(x) is nearly always a method of the class it stands in.
	extensions []string
	own        map[string]bool   // names declared at any depth
	imports    []string          // full names and wildcard prefixes the file imports
	bound      map[string]string // name an import binds -> full name
	wildcards  []string
	names      map[string]bool // simple names used
	calls      map[string]bool // lower-case names called
	full       map[string]bool // dotted names used in code
}

// typeNames is what addTypeNameEdges learned about the project.
type typeNames struct {
	languages map[string]bool // those with a declaration in the project
	php       nameIndex
}

// declaresPHP reports whether the project declares the class or function a PHP
// use statement names.
func (n typeNames) declaresPHP(use string) bool {
	name := strings.ToLower(strings.ReplaceAll(strings.Trim(use, `\`), `\`, "."))
	return len(n.php.types[name])+len(n.php.members[name]) > 0
}

// addTypeNameEdges links each Java, Kotlin, Scala and PHP file to the files
// declaring what it names.
func addTypeNameEdges(absRoot string, files []FileInfo, fg *FileGraph) typeNames {
	var sources []*nameFile
	for _, info := range files {
		if language := fileInfoLanguage(info); resolvesTypeNames(language) {
			sources = append(sources, &nameFile{path: keyPath(info.Path), language: language})
		}
	}
	if len(sources) == 0 {
		return typeNames{}
	}
	eachOnEveryCore(len(sources), func(i int) {
		f := sources[i]
		data, _ := readProjectFile(absRoot, f.path)
		tokens := nameTokens(data, nameDialects[f.language])
		if f.language == "php" {
			f.parsePHP(tokens)
		} else {
			f.parseJVM(tokens)
		}
	})

	jvm := nameIndex{types: map[string][]string{}, members: map[string][]string{}, extensions: map[string]bool{}}
	php := nameIndex{types: map[string][]string{}, members: map[string][]string{}, extensions: map[string]bool{}}
	indexOf := func(f *nameFile) nameIndex {
		if f.language == "php" {
			return php
		}
		return jvm
	}
	found := map[string]bool{}
	for _, f := range sources {
		index := indexOf(f)
		for _, name := range f.types {
			index.addType(name, f.path)
		}
		for _, name := range f.members {
			index.addMember(name, f.path)
		}
		for _, name := range f.extensions {
			index.extensions[name] = true
		}
		if len(f.types)+len(f.members) > 0 {
			found[f.language] = true
		}
	}

	targets := make([][]string, len(sources))
	eachOnEveryCore(len(sources), func(i int) {
		targets[i] = sources[i].references(indexOf(sources[i]))
	})
	for i, f := range sources {
		for _, target := range targets[i] {
			if !slices.Contains(fg.Imports[f.path], target) {
				fg.Imports[f.path] = append(fg.Imports[f.path], target)
				fg.Importers[target] = append(fg.Importers[target], f.path)
			}
		}
	}
	return typeNames{languages: found, php: php}
}

func eachOnEveryCore(n int, do func(int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				do(i)
			}
		}()
	}
	wg.Wait()
}

// references returns the files declaring what f names, sorted.
func (f *nameFile) references(ix nameIndex) []string {
	targets := map[string]bool{}
	link := func(files []string) bool {
		for _, file := range nearestDeclarations(files, f.path) {
			targets[file] = true
		}
		return len(files) > 0
	}
	find := func(name string) bool {
		if link(ix.types[name]) {
			return true
		}
		return link(ix.members[name])
	}
	// owner links the outermost type a dotted name goes through: a.b.Outer.Inner
	// and a.b.Outer.CONSTANT are both declared by the file of a.b.Outer.
	owner := func(name string) bool {
		if f.language != "php" {
			for end, c := range name {
				if c == '.' && link(ix.types[name[:end]]) {
					return true
				}
			}
		}
		return find(name)
	}
	// A Scala name may start at an imported package or any enclosing one.
	relative := func(name string) bool {
		if f.language == "scala" {
			first, rest, _ := strings.Cut(name, ".")
			if full, ok := f.bound[first]; ok && full != first && rest != "" {
				name = joinName(full, rest)
			}
			for _, scope := range f.scopes {
				if owner(joinName(scope, name)) {
					return true
				}
			}
		}
		return owner(name)
	}
	for _, name := range f.imports {
		relative(name)
	}
	for name := range f.full {
		relative(name)
	}
	for name := range f.names {
		if _, imported := f.bound[name]; imported || f.own[name] {
			continue
		}
		_ = slices.ContainsFunc(f.scopes, func(scope string) bool { return find(joinName(scope, name)) }) ||
			slices.ContainsFunc(f.wildcards, func(wildcard string) bool { return relative(joinName(wildcard, name)) })
	}
	for name := range f.calls {
		if _, imported := f.bound[name]; imported && f.language != "php" || f.own[name] {
			continue
		}
		scopes := slices.Concat(f.scopes, f.wildcards)
		if f.language == "php" {
			scopes = append(scopes, "") // a function falls back to the global one
		}
		_ = slices.ContainsFunc(scopes, func(scope string) bool {
			full := joinName(scope, name)
			return !ix.extensions[full] && link(ix.members[full])
		})
	}
	delete(targets, f.path)
	return slices.Sorted(maps.Keys(targets))
}

func joinName(scope, name string) string {
	if scope == "" {
		return name
	}
	return scope + "." + name
}

// nearestDeclarations picks among files declaring one name: those of the
// importing file's own module, else those sharing the most leading directories.
// Kotlin's expect and actual, and Scala's per-version sources, sit in one
// module, so all of them stay.
func nearestDeclarations(files []string, from string) []string {
	if len(files) < 2 {
		return files
	}
	module := sourceModule(from)
	var own []string
	for _, file := range files {
		if sourceModule(file) == module {
			own = append(own, file)
		}
	}
	if len(own) > 0 {
		return own
	}
	best := -1
	for _, file := range files {
		switch shared := sharedDirs(file, from); {
		case shared > best:
			best, own = shared, []string{file}
		case shared == best:
			own = append(own, file)
		}
	}
	return own
}

func sourceModule(file string) string {
	if at := strings.Index("/"+file, "/src/"); at >= 0 {
		return file[:at]
	}
	return path.Dir(file)
}

func sharedDirs(a, b string) int {
	shared := 0
	for i := 0; i < len(a) && i < len(b) && a[i] == b[i]; i++ {
		if a[i] == '/' {
			shared++
		}
	}
	return shared
}

// nameToken is an identifier or a piece of punctuation.
type nameToken struct {
	text     string
	indented bool // its line starts with white space: Scala 3 nests that way
	spaced   bool // white space or a comment precedes it: extends \A is no name
}

// No real source comes near these. They keep the time for a hostile file in
// proportion to its size.
const (
	maxTemplateDepth = 50  // deeper ones are read as text
	maxNameParts     = 50  // a.b.c has three; the rest is skipped
	maxPackageDepth  = 50  // deeper ones belong to the last
	maxAngleTokens   = 500 // in one <...>
	maxHeredocLabel  = 200
)

type nameLexer struct {
	src      string
	dialect  nameDialect
	tokens   []nameToken
	indented bool
	spaced   bool
}

func nameTokens(data []byte, dialect nameDialect) []nameToken {
	l := nameLexer{src: string(data), dialect: dialect, tokens: make([]nameToken, 0, len(data)/6)}
	start := 0
	if dialect.php {
		start = l.toPHP(0)
	}
	l.code(start, 0)
	return l.tokens
}

func (l *nameLexer) emit(text string) {
	l.tokens = append(l.tokens, nameToken{text, l.indented, l.spaced})
	l.spaced = false
}

// toPHP skips to the code after the next opening tag.
func (l *nameLexer) toPHP(i int) int {
	for {
		at := strings.Index(l.src[i:], "<?")
		if at < 0 {
			return len(l.src)
		}
		i += at + 2
		if strings.HasPrefix(l.src[i:], "php") {
			return i + 3
		}
		if strings.HasPrefix(l.src[i:], "=") {
			return i + 1
		}
	}
}

// code reads from i to the end, or inside a template to its closing brace, and
// returns where it stopped.
func (l *nameLexer) code(i, template int) int {
	src, braces := l.src, 0
	for i < len(src) {
		c := src[i]
		rest := src[i:]
		switch {
		case c == '\n':
			i++
			l.spaced = true
			l.indented = i < len(src) && (src[i] == ' ' || src[i] == '\t')
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			l.spaced = true
			i++
		case strings.HasPrefix(rest, "//"), l.dialect.php && c == '#' && !strings.HasPrefix(rest, "#["):
			for i < len(src) && src[i] != '\n' && !(l.dialect.php && strings.HasPrefix(src[i:], "?>")) {
				i++
			}
		case strings.HasPrefix(rest, "/*"):
			i = l.comment(i + 2)
		case l.dialect.php && strings.HasPrefix(rest, "?>"):
			l.emit(";")
			i = l.toPHP(i + 2)
		case l.dialect.php && strings.HasPrefix(rest, "<<<"):
			i = l.heredoc(i + 3)
		case l.dialect.php && c == '\'':
			i = l.quoted(i+1, '\'', true, template)
		case c == '"' && !l.dialect.php && strings.HasPrefix(rest, `"""`):
			i = l.rawString(i+3, template)
		case c == '"':
			i = l.quoted(i+1, '"', l.dialect.php, template)
		case c == '\'':
			i = l.char(i)
		case c == '`' && !l.dialect.php:
			end := strings.IndexAny(src[i+1:], "`\n")
			if end < 0 || src[i+1+end] == '\n' {
				i++
				continue
			}
			l.emit(src[i+1 : i+1+end])
			i += end + 2
		case template > 0 && c == '}' && braces == 0:
			return i + 1
		case c == '$' && l.dialect.php:
			end := identifierEnd(src, i+1)
			l.emit(src[i:end])
			i = end
		default:
			if end := identifierEnd(src, i); end > i {
				l.emit(src[i:end])
				i = end
				continue
			}
			switch {
			case strings.HasPrefix(rest, "::"), strings.HasPrefix(rest, "->"), strings.HasPrefix(rest, "=>"):
				l.emit(rest[:2])
				i += 2
				continue
			case c == '{':
				braces++
			case c == '}':
				braces--
			}
			_, size := utf8.DecodeRuneInString(rest)
			l.emit(rest[:size])
			i += size
		}
	}
	return i
}

func identifierEnd(src string, i int) int {
	for start := i; i < len(src); {
		c := src[i]
		if c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || i > start && '0' <= c && c <= '9' {
			i++
			continue
		}
		if c < utf8.RuneSelf {
			return i
		}
		r, size := utf8.DecodeRuneInString(src[i:])
		if !unicode.IsLetter(r) && (i == start || !unicode.IsNumber(r)) {
			return i
		}
		i += size
	}
	return i
}

func (l *nameLexer) comment(i int) int {
	for depth := 1; i < len(l.src); i++ {
		switch {
		case strings.HasPrefix(l.src[i:], "*/"):
			if depth--; depth == 0 {
				return i + 2
			}
			i++
		case l.dialect.nestedComments && strings.HasPrefix(l.src[i:], "/*"):
			depth++
			i++
		}
	}
	return i
}

func (l *nameLexer) quoted(i int, quote byte, multiline bool, template int) int {
	for i < len(l.src) {
		switch c := l.src[i]; {
		case c == '\\':
			i += 2
		case c == quote:
			return i + 1
		case c == '\n' && !multiline:
			return i
		case l.opensTemplate(i, template):
			i = l.code(i+2, template+1)
		default:
			i++
		}
	}
	return len(l.src)
}

func (l *nameLexer) opensTemplate(i, template int) bool {
	return l.dialect.templates && template < maxTemplateDepth && strings.HasPrefix(l.src[i:], "${")
}

func (l *nameLexer) rawString(i, template int) int {
	for i < len(l.src) {
		switch {
		case strings.HasPrefix(l.src[i:], `"""`):
			for i += 3; i < len(l.src) && l.src[i] == '"'; i++ {
			}
			return i
		case l.src[i] == '\\' && !l.dialect.templates: // a Java text block escapes
			i += 2
		case l.opensTemplate(i, template):
			i = l.code(i+2, template+1)
		default:
			i++
		}
	}
	return len(l.src)
}

// char reads a character literal. A quote that opens none, as in a Scala
// symbol, is one character of punctuation.
func (l *nameLexer) char(i int) int {
	if strings.HasPrefix(l.src[i+1:], `\`) {
		if end := strings.IndexAny(l.src[min(i+3, len(l.src)):], "'\n"); end >= 0 {
			return i + 3 + end + 1
		}
		return i + 1
	}
	if _, size := utf8.DecodeRuneInString(l.src[i+1:]); strings.HasPrefix(l.src[i+1+size:], "'") {
		return i + 1 + size + 1
	}
	return i + 1
}

func (l *nameLexer) heredoc(i int) int {
	line := strings.IndexByte(l.src[i:min(i+maxHeredocLabel, len(l.src))], '\n')
	if line < 0 {
		return i
	}
	label := strings.Trim(l.src[i:i+line], " \t\r'\"")
	if label == "" || identifierEnd(label, 0) != len(label) {
		return i
	}
	for i += line + 1; i < len(l.src); {
		end := strings.IndexByte(l.src[i:], '\n')
		if end < 0 {
			end = len(l.src) - i
		}
		trimmed := strings.TrimLeft(l.src[i:i+end], " \t")
		if strings.HasPrefix(trimmed, label) && identifierEnd(trimmed, 0) == len(label) {
			return i + end - len(trimmed) + len(label)
		}
		i += end + 1
	}
	return len(l.src)
}

func startsUpper(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

func isIdentifier(token string) bool { return identifierEnd(token, 0) > 0 }

func (f *nameFile) init() {
	f.own, f.bound = map[string]bool{}, map[string]string{}
	f.names, f.calls, f.full = map[string]bool{}, map[string]bool{}, map[string]bool{}
}
