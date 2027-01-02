package scanner

import "strings"

var phpTypeWords = map[string]bool{"class": true, "interface": true, "trait": true, "enum": true}

// parsePHP reads names with dots for backslashes and in lower case, which is
// how PHP compares them.
func (f *nameFile) parsePHP(tokens []nameToken) {
	f.init()
	at := func(i int) string {
		if i >= 0 && i < len(tokens) {
			return tokens[i].text
		}
		return ""
	}
	lower := func(i int) string { return strings.ToLower(at(i)) }
	// qualified reads A\B\C, with or without the leading backslash.
	qualified := func(i int) (name string, absolute bool, end int) {
		if at(i) == `\` {
			absolute = true
			i++
		}
		if !isIdentifier(at(i)) {
			return "", absolute, i
		}
		name = lower(i)
		parts := 1
		for i++; at(i) == `\` && !tokens[i].spaced && isIdentifier(at(i+1)); i += 2 {
			if parts++; parts <= maxNameParts {
				name += "." + lower(i+1)
			}
		}
		return name, absolute, i
	}
	last := func(name string) string { return name[strings.LastIndexByte(name, '.')+1:] }
	functions := map[string]string{} // use function

	namespace, depth, outer := "", 0, 0
	inType := 0 // depth of the innermost type body, 0 outside one
	pendingType := false
	f.scopes = []string{""}
	// PHP has one namespace per file in practice, so a later one only replaces
	// where unqualified names are looked up.
	for i := 0; i < len(tokens); i++ {
		token := at(i)
		switch {
		case token == "{":
			depth++
			if pendingType && inType == 0 {
				inType = depth
			}
			pendingType = false
			continue
		case token == "}":
			if depth == inType {
				inType = 0
			}
			depth = max(depth-1, 0)
			if depth < outer {
				outer = 0
			}
			continue
		case token == ";":
			pendingType = false
			continue
		case token != `\` && !isIdentifier(token):
			continue
		case at(i-1) == "->" || at(i-1) == "::":
			continue
		}
		word := strings.ToLower(token)
		switch {
		case word == "namespace" && at(i+1) != `\`:
			name, _, end := qualified(i + 1)
			namespace = name
			f.scopes = []string{namespace}
			if at(end) == "{" {
				depth++
				outer = depth
				end++
			}
			i = end - 1
			continue
		case word == "use" && inType == 0 && at(i+1) != "(":
			i = f.phpUse(i+1, at, lower, qualified, last, functions) - 1
			continue
		case phpTypeWords[word] && isIdentifier(at(i+1)) && lower(i+1) != "extends" && lower(i+1) != "implements":
			f.types = append(f.types, joinName(namespace, lower(i+1)))
			f.own[lower(i+1)] = true
			pendingType = true
			i++
			continue
		case word == "class": // new class { }
			pendingType = true
			continue
		case word == "function" || word == "fn":
			n := i + 1
			if at(n) == "&" {
				n++
			}
			if isIdentifier(at(n)) {
				if inType == 0 {
					f.members = append(f.members, joinName(namespace, lower(n)))
				}
				i = n
			}
			continue
		case word == "const":
			if isIdentifier(at(i+1)) && at(i+2) == "=" {
				i++
			}
			continue
		}

		name, absolute, end := qualified(i)
		if name == "" {
			continue
		}
		attribute := at(i-1) == "[" && at(i-2) == "#"
		call := at(end) == "(" && lower(i-1) != "new" && !attribute
		first, rest, nested := strings.Cut(name, ".")
		switch {
		case absolute:
			f.full[name] = true
		case first == "namespace" && nested:
			f.full[joinName(namespace, rest)] = true
		case nested:
			if full, ok := f.bound[first]; ok {
				f.full[joinName(full, rest)] = true
			} else {
				f.full[joinName(namespace, name)] = true
			}
		case call:
			if full, ok := functions[name]; ok {
				f.full[full] = true
			} else {
				f.calls[name] = true
			}
		default:
			f.names[name] = true
		}
		i = end - 1
	}
}

// phpUse reads a use statement: names, aliases, groups, functions, constants.
func (f *nameFile) phpUse(i int, at, lower func(int) string, qualified func(int) (string, bool, int), last func(string) string, functions map[string]string) int {
	kind := ""
	if (lower(i) == "function" || lower(i) == "const") && at(i+1) != ";" {
		kind = lower(i)
		i++
	}
	bind := func(kind, alias, full string) {
		switch kind {
		case "function":
			functions[alias] = full
			f.imports = append(f.imports, full)
		case "":
			f.bound[alias] = full
			f.imports = append(f.imports, full)
		}
	}
	clause := func(i int, kind, prefix string) int {
		name, _, end := qualified(i)
		if name == "" {
			return end
		}
		full := joinName(prefix, name)
		if at(end) == `\` && at(end+1) == "{" {
			for end += 2; at(end) != "}" && at(end) != ";" && at(end) != ""; {
				inner := kind
				if (lower(end) == "function" || lower(end) == "const") && isIdentifier(at(end+1)) {
					inner = lower(end)
					end++
				}
				member, _, next := qualified(end)
				if member == "" {
					end++
					continue
				}
				alias := last(member)
				if lower(next) == "as" {
					alias = lower(next + 1)
					next += 2
				}
				bind(inner, alias, full+"."+member)
				end = next
			}
			return end + 1
		}
		alias := last(full)
		if lower(end) == "as" {
			alias = lower(end + 1)
			end += 2
		}
		bind(kind, alias, full)
		return end
	}
	for {
		i = clause(i, kind, "")
		if at(i) != "," {
			return i
		}
		i++
	}
}
