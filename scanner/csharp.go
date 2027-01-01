package scanner

import (
	"bytes"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// C# imports name namespaces, and files in one namespace need no import at
// all, so edges come from type names: a file links to every file declaring a
// type it names in a namespace it can see.

var (
	// MSBuild <Using Include="X" />: a global using no .cs file spells.
	csharpUsingItem = regexp.MustCompile(`<Using\s+Include="([^"]+)"`)
)

// Method names LINQ, object, the collections and string already have. A call
// by one of these names is nearly always the standard one, so it links no
// extension method. shortcut: names, not receiver types.
var csharpStandardMethods = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range strings.Fields(`Add AddRange Aggregate All Any Append AsEnumerable Average
		Cast Chunk Clear CompareTo Concat Contains Count DefaultIfEmpty Dispose Distinct DistinctBy
		ElementAt ElementAtOrDefault EndsWith Equals Except ExceptBy First FirstOrDefault
		GetHashCode GetType GroupBy GroupJoin IndexOf Intersect IntersectBy Join Last LastOrDefault
		LongCount Max MaxBy Min MinBy OfType Order OrderBy OrderByDescending OrderDescending
		Prepend Remove Replace Reverse Select SelectMany SequenceEqual Single SingleOrDefault Skip
		SkipLast SkipWhile Split StartsWith Substring Sum Take TakeLast TakeWhile ThenBy
		ThenByDescending ToArray ToDictionary ToHashSet ToList ToLookup ToString Trim
		TryGetNonEnumeratedCount Union UnionBy Where Zip`) {
		names[name] = true
	}
	return names
}()

// Bounds every search that starts over at each token, which keeps parsing
// linear on input no one writes. shortcut: a type argument list or name longer
// than this is not read.
const csharpLookahead = 512

type csharpType struct {
	namespace string
	enclosing string // innermost enclosing type, "" at namespace level
	path      string
	arity     int // type parameters: Policy and Policy<T> are different types
}

type csharpFile struct {
	path       string
	tokens     []string
	namespaces []string // declared here
	usings     []string
	aliases    map[string]string // alias -> dotted target
	skip       map[int]bool      // tokens that are not a use of anything
}

type csharpIndex struct {
	types      map[string][]csharpType // simple name -> declarations
	extensions map[string][]csharpType // method name -> declaring static classes
}

// addCSharpTypeReferenceEdges reports whether any C# type was declared, which
// is what decides the coverage status.
//
// shortcut: names, not symbol resolution. A member reached without naming its
// type (order.Total() on a var) gets no edge, and a local or property named
// like a visible type gets one. A Roslyn pass is the upgrade.
func addCSharpTypeReferenceEdges(absRoot string, files []FileInfo, fg *FileGraph) bool {
	index := csharpIndex{types: map[string][]csharpType{}, extensions: map[string][]csharpType{}}
	var sources []string
	for _, info := range files {
		if fileInfoLanguage(info) == "csharp" {
			sources = append(sources, info.Path)
		}
	}
	var parsed []*csharpFile
	for i, tokens := range readCSharpTokens(absRoot, sources) {
		if tokens != nil {
			parsed = append(parsed, index.parse(keyPath(sources[i]), tokens))
		}
	}
	if len(index.types) == 0 {
		return false
	}

	projects := csharpProjects{root: absRoot, byDir: map[string]string{}, usings: map[string][]string{}}
	global := map[string][]string{} // project dir -> `global using` namespaces
	for _, f := range parsed {
		for i := 0; i+2 < len(f.tokens); i++ {
			if f.tokens[i] == "global" && f.tokens[i+1] == "using" && f.tokens[i+2] != "static" {
				if name, end := csharpDotted(f.tokens, i+2); end < len(f.tokens) && f.tokens[end] == ";" {
					project := projects.of(path.Dir(f.path))
					global[project] = append(global[project], name)
				}
			}
		}
	}

	for _, f := range parsed {
		project := projects.of(path.Dir(f.path))
		usings := slices.Concat(f.usings, global[project], projects.items(project))
		targets := index.references(f, usings)
		delete(targets, f.path)
		if len(targets) == 0 {
			continue
		}
		added := slices.Sorted(maps.Keys(targets))
		for _, target := range added {
			fg.Importers[target] = append(fg.Importers[target], f.path)
		}
		fg.Imports[f.path] = added
	}
	return true
}

// readCSharpTokens returns each file's tokens, nil for an unreadable file.
// Reading and splitting is most of the work and needs no other file, so it
// runs on every core.
func readCSharpTokens(absRoot string, files []string) [][]string {
	tokens := make([][]string, len(files))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(files)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int(next.Add(1)) - 1; i < len(files); i = int(next.Add(1)) - 1 {
				if data, err := os.ReadFile(filepath.Join(absRoot, filepath.FromSlash(files[i]))); err == nil {
					tokens[i] = csharpTokens(data)
				}
			}
		}()
	}
	wg.Wait()
	return tokens
}

// csharpTokens splits source into identifiers and any other single characters
// that are not a space. It never returns nil.
func csharpTokens(data []byte) []string {
	src := string(blankCSharp(data))
	tokens := make([]string, 0, len(src)/6)
	for i := 0; i < len(src); {
		r, size := utf8.DecodeRuneInString(src[i:])
		end := i + size
		switch {
		case r == '_' || unicode.IsLetter(r):
			for end < len(src) {
				r, size := utf8.DecodeRuneInString(src[end:])
				if r != '_' && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
					break
				}
				end += size
			}
		case r == ' ' || '\t' <= r && r <= '\r' && r != '\v':
			i = end
			continue
		}
		tokens = append(tokens, src[i:end])
		i = end
	}
	return tokens
}

// parse reads one file's usings and records the types it declares.
func (ix *csharpIndex) parse(file string, tokens []string) *csharpFile {
	f := &csharpFile{path: file, tokens: tokens, aliases: map[string]string{}, skip: map[int]bool{}}
	t := f.tokens
	at := func(i int) string {
		if i >= 0 && i < len(t) {
			return t[i]
		}
		return ""
	}

	type scope struct {
		namespace, typeName string
		static              bool
	}
	stack := []scope{{}}
	var pending *scope // opened by the next brace
	for i := 0; i < len(t); i++ {
		top := stack[len(stack)-1]
		switch t[i] {
		case "{":
			next := top
			if pending != nil {
				next, pending = *pending, nil
			}
			stack = append(stack, next)
		case "}":
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case ";":
			pending = nil // a bodiless record or delegate
		case "namespace":
			name, end := csharpDotted(t, i+1)
			if top.namespace != "" {
				name = top.namespace + "." + name
			}
			for j := i + 1; j < end; j++ {
				f.skip[j] = true
			}
			f.namespaces = append(f.namespaces, name)
			if at(end) == ";" {
				stack[len(stack)-1].namespace = name
			} else {
				pending = &scope{namespace: name}
			}
			i = end - 1
		case "using":
			start := i + 1
			static := at(start) == "static"
			if static {
				start++
			}
			name, end := csharpDotted(t, start)
			switch {
			case at(end) == "=" && end == start+1: // alias
				f.aliases[name], _ = csharpDotted(t, end+1)
				f.skip[start] = true
				i = end
			case at(end) == ";" && name != "" && !static:
				f.usings = append(f.usings, name)
				for j := start; j < end; j++ {
					f.skip[j] = true
				}
				i = end - 1
			}
		case "class", "struct", "interface", "enum", "record", "delegate":
			n := i + 1
			if t[i] == "record" && (at(n) == "class" || at(n) == "struct") {
				n++
			}
			if t[i] == "delegate" {
				// The name precedes the parameter list, after the return type.
				for n < min(len(t), i+csharpLookahead) && t[n] != "(" && t[n] != "{" && t[n] != ";" {
					n++
				}
				if at(n) != "(" || at(n-1) == "delegate" { // anonymous method
					continue
				}
				n = csharpBeforeTypeParams(t, n-1)
			}
			name := at(n)
			// "where T : class" and an anonymous delegate name nothing.
			if !csharpIsName(name) || name == "where" || t[i] == "record" && !unicode.IsUpper([]rune(name)[0]) {
				continue
			}
			decl := csharpType{namespace: top.namespace, enclosing: top.typeName, path: file, arity: csharpArity(t, n+1)}
			ix.types[name] = append(ix.types[name], decl)
			f.skip[n] = true
			if t[i] != "delegate" {
				pending = &scope{namespace: top.namespace, typeName: name, static: at(i-1) == "static" || at(i-2) == "static"}
			}
			i = n
		case "this":
			// Name<T>(this X x): an extension method of a static class.
			if at(i-1) != "(" || !top.static {
				continue
			}
			n := csharpBeforeTypeParams(t, i-2)
			if csharpIsName(at(n)) {
				ix.extensions[at(n)] = append(ix.extensions[at(n)], csharpType{namespace: top.namespace, path: file})
				f.skip[n] = true
			}
		}
	}
	return f
}

// references returns the files declaring what f names.
func (ix *csharpIndex) references(f *csharpFile, usings []string) map[string]bool {
	// Enclosing namespaces hide usings, innermost first.
	var levels []string
	for _, namespace := range f.namespaces {
		for ; namespace != ""; namespace = csharpParent(namespace) {
			levels = append(levels, namespace)
		}
	}
	slices.SortFunc(levels, func(a, b string) int { return len(b) - len(a) })
	levels = append(slices.Compact(levels), "")

	visible := func(namespace string) bool {
		return slices.Contains(levels, namespace) || slices.Contains(usings, namespace)
	}
	named := map[string]bool{}
	for _, token := range f.tokens {
		named[token] = true
	}
	// A nested type is reached through its enclosing type's name.
	reachable := func(d csharpType) bool { return d.enclosing == "" || named[d.enclosing] }

	targets := map[string]bool{}
	link := func(decls []csharpType) bool {
		for _, d := range decls {
			targets[d.path] = true
		}
		return len(decls) > 0
	}
	declared := func(name string, arity int, ok func(csharpType) bool) []csharpType {
		var out []csharpType
		for _, d := range ix.types[name] {
			if (arity < 0 || d.arity == arity) && ok(d) {
				out = append(out, d)
			}
		}
		return out
	}
	simple := func(name string, arity int) bool {
		for _, level := range levels {
			if link(declared(name, arity, func(d csharpType) bool { return d.namespace == level && reachable(d) })) {
				return true
			}
		}
		return link(declared(name, arity, func(d csharpType) bool { return slices.Contains(usings, d.namespace) && reachable(d) }))
	}
	// qualified resolves Namespace.Type written in full or relative to an
	// enclosing namespace, and returns how many segments it consumed.
	qualified := func(chain []string, arity int) int {
		for i := min(len(chain)-1, csharpLookahead); i > 0; i-- {
			prefix := strings.Join(chain[:i], ".")
			segment := 0
			if i == len(chain)-1 {
				segment = arity
			}
			if link(declared(chain[i], segment, func(d csharpType) bool {
				if d.namespace == prefix {
					return true
				}
				for _, level := range levels {
					if level != "" && d.namespace == level+"."+prefix {
						return true
					}
				}
				return false
			})) {
				return i + 1
			}
		}
		return 0
	}

	t := f.tokens
	for i := 0; i < len(t); i++ {
		if f.skip[i] || !csharpIsName(t[i]) {
			continue
		}
		if csharpNamesValue(t, i) {
			continue
		}
		member := i > 0 && t[i-1] == "."
		chain := []string{t[i]}
		end := i + 1
		for end+1 < len(t) && t[end] == "." && csharpIsName(t[end+1]) {
			chain = append(chain, t[end+1])
			end += 2
		}
		next := ""
		if end < len(t) {
			next = t[end]
		}

		arity := csharpArity(t, end)
		// Only the last segment of a chain can carry type arguments.
		arityOf := func(segment int) int {
			if segment == len(chain)-1 {
				return arity
			}
			return 0
		}
		used := 0 // segments that name a type
		if !member {
			if target, ok := f.aliases[chain[0]]; ok {
				qualified(strings.Split(target, "."), -1)
				used = 1
			} else if used = qualified(chain, arity); used == 0 {
				found := simple(chain[0], arityOf(0))
				// [Audited] names AuditedAttribute.
				if i > 0 && (t[i-1] == "[" || t[i-1] == ",") && (next == "]" || next == "(" || next == ",") {
					found = simple(chain[0]+"Attribute", 0) || found
				}
				if found {
					used = 1
				}
			}
		}
		// What follows a type is a nested type or a member of it.
		for ; used > 0 && used < len(chain); used++ {
			outer := chain[used-1]
			if !link(declared(chain[used], arityOf(used), func(d csharpType) bool { return d.enclosing == outer })) {
				break
			}
		}
		// value.Method(...) may be an extension method, whose class is unnamed.
		if last := len(chain) - 1; (member || last > 0) && used <= last && (next == "(" || next == "<") && !csharpStandardMethods[chain[last]] {
			for _, d := range ix.extensions[chain[last]] {
				if visible(d.namespace) {
					targets[d.path] = true
				}
			}
		}
		i = end - 1
	}
	return targets
}

// csharpProjects finds each file's project and its MSBuild global usings.
// MSBuild conditions are not evaluated, so a conditional using counts.
type csharpProjects struct {
	root   string
	byDir  map[string]string
	usings map[string][]string
}

// of returns the nearest directory at or above dir holding a .csproj.
func (p *csharpProjects) of(dir string) string {
	if found, ok := p.byDir[dir]; ok {
		return found
	}
	found := "."
	if matches := p.entries(dir, ".csproj"); len(matches) > 0 {
		found = dir
	} else if dir != "." {
		found = p.of(path.Dir(dir))
	}
	p.byDir[dir] = found
	return found
}

func (p *csharpProjects) entries(dir, suffix string) []string {
	var out []string
	entries, _ := os.ReadDir(filepath.Join(p.root, filepath.FromSlash(dir)))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			out = append(out, filepath.Join(p.root, filepath.FromSlash(dir), e.Name()))
		}
	}
	return out
}

func (p *csharpProjects) items(project string) []string {
	if found, ok := p.usings[project]; ok {
		return found
	}
	files := p.entries(project, ".csproj")
	for dir := project; ; dir = path.Dir(dir) {
		files = append(files, p.entries(dir, "Directory.Build.props")...)
		files = append(files, p.entries(dir, "Directory.Build.targets")...)
		if dir == "." {
			break
		}
	}
	var usings []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, m := range csharpUsingItem.FindAllStringSubmatch(string(data), -1) {
			usings = append(usings, m[1])
		}
	}
	p.usings[project] = usings
	return usings
}

// Words after which a name followed by ; , = ) or { can still be a type.
var csharpBeforeType = map[string]bool{"new": true, "is": true, "as": true, "not": true, "or": true, "and": true, "case": true, "return": true}

// csharpNamesValue reports a name that is being declared or assigned, so it is
// not a type even when a type shares it (public Customer Customer { get; }).
func csharpNamesValue(t []string, i int) bool {
	if i == 0 || i+1 >= len(t) {
		return false
	}
	assigned := t[i+1] == "=" && (i+2 >= len(t) || t[i+2] != "=" && t[i+2] != ">")
	if assigned {
		return true
	}
	switch t[i+1] {
	case ";", ",", ")", "{":
	default:
		return false
	}
	prev := t[i-1]
	// "Type name" or "List<Type> name"; "=>" also ends in ">".
	return csharpIsName(prev) && !csharpBeforeType[prev] || prev == ">" && i > 1 && t[i-2] != "=" ||
		prev == "]" && i > 1 && t[i-2] == "["
}

// csharpArity counts the type arguments of a list opening at t[i].
func csharpArity(t []string, i int) int {
	if i >= len(t) || t[i] != "<" {
		return 0
	}
	depth, arity := 0, 1
	for end := min(len(t), i+csharpLookahead); i < end; i++ {
		switch t[i] {
		case "<", "(", "[":
			depth++
		case ">", ")", "]":
			if depth--; depth == 0 {
				return arity
			}
		case ",":
			if depth == 1 {
				arity++
			}
		case ";", "{", "&", "|": // a less-than, not a type argument list
			return 0
		}
	}
	return 0
}

// csharpBeforeTypeParams returns the index of the name at or before i, stepping
// back over a type parameter list that ends there.
func csharpBeforeTypeParams(t []string, i int) int {
	if i < 0 || t[i] != ">" {
		return i
	}
	for depth, start := 0, max(0, i-csharpLookahead); i > start; i-- {
		switch t[i] {
		case ">":
			depth++
		case "<":
			if depth--; depth == 0 {
				return i - 1
			}
		}
	}
	return i
}

// csharpDotted reads A.B.C from tokens[i:] and returns it with the next index.
func csharpDotted(t []string, i int) (string, int) {
	if i >= len(t) || !csharpIsName(t[i]) {
		return "", i
	}
	end := i + 1
	for end+1 < len(t) && t[end] == "." && csharpIsName(t[end+1]) {
		end += 2
	}
	return strings.Join(t[i:end], ""), end
}

func csharpIsName(token string) bool {
	for _, r := range token {
		return r == '_' || unicode.IsLetter(r)
	}
	return false
}

func csharpParent(namespace string) string {
	return namespace[:max(strings.LastIndex(namespace, "."), 0)]
}

// blankCSharp returns src with comments, literals and preprocessor lines
// spaced out. Interpolation holes are code and stay.
func blankCSharp(src []byte) []byte {
	out := slices.Clone(src)
	blankCSharpCode(out, 0, 0)
	return out
}

// blankCSharpCode walks code from i. Inside an interpolation hole (braces > 0)
// it returns at the brace that closes the hole.
func blankCSharpCode(b []byte, i, braces int) int {
	depth := 0
	for i < len(b) {
		switch c := b[i]; {
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			i = blankCSharpLine(b, i)
		case c == '#' && csharpStartsLine(b, i):
			i = blankCSharpLine(b, i)
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			next := len(b) // unterminated
			if end := bytes.Index(b[i+2:], []byte("*/")); end >= 0 {
				next = i + end + 4
			}
			blankSwiftRange(b, i, next)
			i = next
		case c == '"' || c == '$' || c == '@':
			i = blankCSharpString(b, i)
		case c == '\'':
			j := i + 1
			for j < len(b) && b[j] != '\'' && b[j] != '\n' {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			blankSwiftRange(b, i, min(j+1, len(b)))
			i = j + 1
		case c == '{':
			depth++
			i++
		case c == '}':
			if depth == 0 && braces > 0 {
				return i
			}
			depth--
			i++
		default:
			i++
		}
	}
	return i
}

// csharpStartsLine reports only blanks between the line's start and b[i].
func csharpStartsLine(b []byte, i int) bool {
	head := bytes.TrimRight(b[:i], " \t")
	return len(head) == 0 || head[len(head)-1] == '\n'
}

func blankCSharpLine(b []byte, i int) int {
	j := len(b)
	if n := bytes.IndexByte(b[i:], '\n'); n >= 0 {
		j = i + n
	}
	blankSwiftRange(b, i, j)
	return j
}

// blankCSharpString blanks a regular, verbatim, raw or interpolated literal
// opening at i and returns the index after it.
func blankCSharpString(b []byte, i int) int {
	j, dollars, verbatim := i, 0, false
	for j < len(b) && (b[j] == '$' || b[j] == '@') {
		if b[j] == '$' {
			dollars++
		} else {
			verbatim = true
		}
		j++
	}
	quotes := 0
	for j+quotes < len(b) && b[j+quotes] == '"' {
		quotes++
	}
	if quotes == 0 {
		return max(j, i+1) // @identifier
	}
	raw := quotes >= 3
	if !raw {
		quotes = 1
	}
	j += quotes
	segment := i
	for j < len(b) {
		switch {
		case !raw && !verbatim && b[j] == '\\':
			j += 2
			continue
		case verbatim && !raw && b[j] == '"' && j+1 < len(b) && b[j+1] == '"':
			j += 2
			continue
		case b[j] == '"':
			n := 0
			for j+n < len(b) && b[j+n] == '"' {
				n++
			}
			if n >= quotes {
				blankSwiftRange(b, segment, j+n)
				return j + n
			}
			j += n
			continue
		case dollars > 0 && b[j] == '{':
			n := 0
			for j+n < len(b) && b[j+n] == '{' {
				n++
			}
			// A doubled brace is a literal one, unless raw with more dollars.
			if !raw && n%2 == 0 || raw && n < dollars {
				j += n
				continue
			}
			blankSwiftRange(b, segment, j+n)
			end := blankCSharpCode(b, j+n, 1)
			segment, j = end, end+1
			for raw && j < len(b) && b[j] == '}' {
				j++
			}
			continue
		}
		j++
	}
	blankSwiftRange(b, segment, len(b))
	return len(b)
}
