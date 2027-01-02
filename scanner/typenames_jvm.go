package scanner

import (
	"path"
	"strings"
)

// jvmTypeWords introduce a type's name. Java, Kotlin and Scala reserve
// different ones; the others read them as plain identifiers.
var jvmTypeWords = map[string]map[string]bool{
	"java":   {"class": true, "interface": true, "enum": true, "record": true},
	"kotlin": {"class": true, "interface": true, "object": true, "typealias": true},
	"scala":  {"class": true, "trait": true, "object": true, "type": true, "enum": true},
}

var jvmMemberWords = map[string]map[string]bool{
	"kotlin": {"fun": true, "val": true, "var": true},
	"scala":  {"def": true, "val": true, "var": true},
}

func (f *nameFile) parseJVM(tokens []nameToken) {
	f.init()
	at := func(i int) string {
		if i >= 0 && i < len(tokens) {
			return tokens[i].text
		}
		return ""
	}
	// dotted reads a.b.c and returns the index after it.
	dotted := func(i int) (string, int) {
		if !isIdentifier(at(i)) {
			return "", i
		}
		name := at(i)
		parts := 1
		for i++; at(i) == "." && isIdentifier(at(i+1)) && at(i+1) != "_"; i += 2 {
			if parts++; parts <= maxNameParts {
				name += "." + at(i+1)
			}
		}
		return name, i
	}
	// outer counts the braces that only open a package, closed the packages to
	// go back to when they close, and opening a package object waiting for one.
	pkg, depth, outer, opening := "", 0, 0, ""
	var closed []string
	parens := 0 // a constructor's val parameters are no members of the package
	typeWords, memberWords := jvmTypeWords[f.language], jvmMemberWords[f.language]
	scala := f.language == "scala"

	for i := 0; i < len(tokens); i++ {
		token := tokens[i].text
		topLevel := depth == outer && parens == 0 && !(scala && outer == 0 && tokens[i].indented)
		switch {
		case token == "{":
			if depth == outer && opening != "" {
				closed, pkg, opening = append(closed, pkg), opening, ""
				outer++
			}
			depth++
			continue
		case token == "}":
			depth = max(depth-1, 0)
			if depth < outer {
				outer--
				pkg, closed = closed[outer], closed[:outer]
			}
			continue
		case token == "(":
			parens++
			continue
		case token == ")":
			parens = max(parens-1, 0)
			continue
		case !isIdentifier(token):
			continue
		case at(i-1) == ".":
			continue
		case token == "package" && depth == outer && at(i+1) != "object":
			name, end := dotted(i + 1)
			if name == "" || outer >= maxPackageDepth {
				continue
			}
			if at(end) == "{" {
				closed = append(closed, pkg)
				depth++
				outer++
				end++
			}
			pkg = joinName(pkg, name)
			f.scopes = append([]string{pkg}, f.scopes...)
			i = end - 1
			continue
		case token == "object" && at(i-1) == "package" && depth == outer && isIdentifier(at(i+1)):
			// What a package object holds are names of the package.
			opening = joinName(pkg, at(i+1))
			f.scopes = append([]string{opening}, f.scopes...)
			i++
			continue
		case token == "import" && (scala || depth == 0):
			i = f.jvmImport(i+1, at, dotted) - 1
			continue
		case typeWords[token] && at(i-1) != "::" && isIdentifier(at(i+1)):
			n := i + 1
			if token == "enum" && (at(n) == "class" || at(n) == "case") || token == "record" && at(n+1) != "(" && at(n+1) != "<" {
				continue
			}
			f.own[at(n)] = true
			if topLevel {
				f.types = append(f.types, joinName(pkg, at(n)))
			}
			i = n
			continue
		case memberWords[token]:
			name, extension := f.memberName(i+1, at, len(tokens))
			if name == "" {
				continue
			}
			f.own[name] = true // a member of any class here hides a function elsewhere
			if topLevel {
				f.members = append(f.members, joinName(pkg, name))
				if extension {
					f.extensions = append(f.extensions, joinName(pkg, name))
				}
			}
			continue
		}
		name, _ := dotted(i)
		switch first, next := token, at(i+1); {
		case startsUpper(first) || scala && next == ".":
			f.names[first] = true
		case next == "(" && f.language != "java":
			f.calls[first] = true
		}
		if strings.Contains(name, ".") && !startsUpper(token) {
			f.full[name] = true
		}
	}
	if len(f.scopes) == 0 {
		f.scopes = []string{""}
	}
	// Java calls Kotlin's top-level functions through a class named after the file.
	if f.language == "kotlin" && len(f.members) > 0 {
		base := strings.TrimSuffix(path.Base(f.path), ".kt")
		if base != "" {
			f.types = append(f.types, joinName(pkg, strings.ToUpper(base[:1])+base[1:]+"Kt"))
		}
	}
}

// memberName reads the name a fun, val, var or def declares, which is what its
// parameter list, type or value follows, and whether it has a receiver:
// fun <T> List<T>.name().
func (f *nameFile) memberName(i int, at func(int) string, count int) (name string, extension bool) {
	angles := func(i int) int {
		for level, end := 0, min(i+maxAngleTokens, count); i < end; i++ {
			switch at(i) {
			case "<":
				level++
			case ">":
				if level--; level == 0 {
					return i + 1
				}
			}
		}
		return i
	}
	if at(i) == "<" {
		i = angles(i)
	}
	for ; isIdentifier(at(i)); i++ {
		name = at(i)
		if i++; at(i) == "<" {
			i = angles(i)
		}
		if at(i) == "?" {
			i++
		}
		if at(i) != "." || f.language != "kotlin" {
			return name, extension
		}
		extension = true
	}
	return "", false
}

// jvmImport reads the clauses after "import" and returns the index after them.
func (f *nameFile) jvmImport(i int, at func(int) string, dotted func(int) (string, int)) int {
	if f.language == "java" && at(i) == "static" {
		i++
	}
	for {
		name, end := dotted(i)
		if name == "" {
			return end
		}
		name = strings.TrimPrefix(name, "_root_.")
		bind := func(alias, full string) {
			f.imports = append(f.imports, full)
			f.bound[alias] = full
		}
		last := name[strings.LastIndexByte(name, '.')+1:]
		switch {
		case at(end) == "." && (at(end+1) == "*" || at(end+1) == "_" || at(end+1) == "given"):
			f.imports = append(f.imports, name)
			f.wildcards = append(f.wildcards, name)
			end += 2
		case at(end) == "." && at(end+1) == "{": // Scala selectors
			for end += 2; at(end) != "}" && at(end) != ""; end++ {
				switch selected := at(end); {
				case selected == "_" || selected == "*":
					f.imports = append(f.imports, name)
					f.wildcards = append(f.wildcards, name)
				case isIdentifier(selected) && selected != "given":
					alias := selected
					if at(end+1) == "=>" || at(end+1) == "as" {
						alias = at(end + 2)
						end += 2
					}
					bind(alias, name+"."+selected)
				}
			}
			end++
		case at(end) == "as" || f.language == "scala" && at(end) == "=>":
			bind(at(end+1), name)
			end += 2
		default:
			bind(last, name)
		}
		if f.language != "scala" || at(end) != "," {
			return end
		}
		i = end + 1
	}
}
