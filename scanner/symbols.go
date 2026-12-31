package scanner

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// SymbolUse is one place a file refers to a symbol.
type SymbolUse struct {
	File   string
	Line   int // 1-based
	Column int // 0-based; with Line it tells two uses apart
	Symbol string
	// Call is false when the symbol is passed or re-exported, not called.
	Call bool
	// Source is the trimmed source line.
	Source string
}

// SymbolScan is every use found, and the files that could not be read for it.
type SymbolScan struct {
	Uses []SymbolUse
	// Unparsed files have a syntax error, so uses in them can be missing.
	Unparsed []string
	// LongLines files are generated or minified and are not parsed (#269).
	LongLines []string
	// UnnamedImports files import a package of a symbol without an alias, under
	// a name its path does not show.
	UnnamedImports []string
}

// SymbolLanguage reports whether FindSymbols can read file.
func SymbolLanguage(file string) bool {
	return strings.EqualFold(path.Ext(file), ".go") || jsGrammar(file) != ""
}

// embedsScript are single-file components: their script is code, and no
// language here reads it.
var embedsScript = map[string]bool{".vue": true, ".svelte": true, ".astro": true}

// EmbedsScript reports whether file holds script that codemap does not read.
func EmbedsScript(file string) bool { return embedsScript[strings.ToLower(path.Ext(file))] }

func jsGrammar(file string) string {
	switch strings.ToLower(path.Ext(file)) {
	case ".ts", ".mts", ".cts":
		return "typescript"
	case ".tsx":
		return "tsx"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	}
	return ""
}

// FindSymbols finds where files refer to symbols, by syntax tree, so strings,
// comments, object keys, type positions and local names that hide the symbol do
// not count. Files are root-relative.
//
// In JS and TS a bare symbol is that name as a global, an import (renamed or
// not), or a member of an imported module or of window, globalThis, self or
// global. "Date.now" is that member of any expression that ends in Date. In Go
// "time.Sleep" is a package member and a bare name is a builtin
// or a name of the same package. One use can match two symbols: setTimeout and
// window.setTimeout.
func FindSymbols(ctx context.Context, root string, files, symbols []string) (SymbolScan, error) {
	var scan SymbolScan
	var js []string
	sources := map[string][]byte{}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return scan, err
		}
		if !SymbolLanguage(file) {
			continue
		}
		source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			return scan, fmt.Errorf("reading %s: %w", file, err)
		}
		// A file that never spells the name cannot use it, so most files are
		// never parsed.
		if !slices.ContainsFunc(symbols, func(symbol string) bool {
			return bytes.Contains(source, []byte(symbol[strings.LastIndex(symbol, ".")+1:]))
		}) {
			continue
		}
		if jsGrammar(file) == "" {
			uses, unnamed, err := goSymbols(file, source, symbols)
			if err != nil {
				scan.Unparsed = append(scan.Unparsed, file)
			} else if unnamed {
				scan.UnnamedImports = append(scan.UnnamedImports, file)
			}
			scan.Uses = append(scan.Uses, uses...)
			continue
		}
		if hasLineLongerThan(filepath.Join(root, filepath.FromSlash(file)), astGrepMaxLineBytes) {
			scan.LongLines = append(scan.LongLines, file)
			continue
		}
		js = append(js, file)
		sources[file] = source
	}
	if len(js) > 0 {
		matches, names, err := jsSymbolMatches(ctx, root, js, sources, symbols)
		if err != nil {
			return scan, err
		}
		for _, file := range js {
			uses, broken := jsSymbols(file, matches[file], names, symbols)
			if broken {
				scan.Unparsed = append(scan.Unparsed, file)
			}
			scan.Uses = append(scan.Uses, uses...)
		}
	}
	for i := range scan.Uses {
		use := &scan.Uses[i]
		if source := sources[use.File]; source != nil {
			use.Source = sourceLine(source, use.Line)
		}
	}
	sort.Strings(scan.Unparsed)
	sort.Strings(scan.UnnamedImports)
	sort.SliceStable(scan.Uses, func(i, j int) bool {
		a, b := scan.Uses[i], scan.Uses[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return scan, nil
}

func sourceLine(source []byte, line int) string {
	lines := bytes.Split(source, []byte("\n"))
	if line < 1 || line > len(lines) {
		return ""
	}
	return strings.TrimSpace(string(lines[line-1]))
}

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

// goPackageName is the name an import without an alias most likely binds.
func goPackageName(importPath string) string {
	name := path.Base(importPath)
	if majorVersion.MatchString(name) && strings.Contains(importPath, "/") {
		name = path.Base(path.Dir(importPath))
	}
	name, _, _ = strings.Cut(name, ".v")
	return strings.TrimPrefix(name, "go-")
}

// goImportNames returns the name each import binds, by position in
// file.Imports. Without an alias the package decides, and the path only suggests
// it: github.com/segmentio/kafka-go is package kafka. Every import is used, so
// when the suggestion is not, the name is one the file uses without an import
// for it. "" means the file does not settle it.
func goImportNames(file *ast.File) []string {
	used := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if name, ok := selector.X.(*ast.Ident); ok && name.Obj == nil {
				used[name.Name] = true
			}
		}
		return true
	})
	names := make([]string, len(file.Imports))
	free := maps.Clone(used)
	for i, spec := range file.Imports {
		if spec.Name != nil {
			names[i] = spec.Name.Name
		} else if importPath, err := strconv.Unquote(spec.Path.Value); err == nil && used[goPackageName(importPath)] {
			names[i] = goPackageName(importPath)
		}
		delete(free, names[i])
	}
	for i, spec := range file.Imports {
		if names[i] != "" {
			continue
		}
		importPath := strings.ToLower(spec.Path.Value)
		for name := range free {
			longer := len(name) > len(names[i]) || len(name) == len(names[i]) && name < names[i]
			if longer && strings.Contains(importPath, strings.ToLower(name)) {
				names[i] = name
			}
		}
	}
	return names
}

func goSymbols(file string, source []byte, symbols []string) (uses []SymbolUse, unnamed bool, err error) {
	fset := token.NewFileSet()
	parsed, parseErr := parser.ParseFile(fset, file, source, 0)
	if parsed == nil {
		return nil, false, parseErr
	}
	bare := map[string][]string{}    // unqualified name -> symbols
	members := map[string][]string{} // "local package name.member" -> symbols
	names := goImportNames(parsed)
	for _, symbol := range symbols {
		dot := strings.LastIndex(symbol, ".")
		if dot < 0 {
			bare[symbol] = append(bare[symbol], symbol)
			continue
		}
		pkg, member := symbol[:dot], symbol[dot+1:]
		for i, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			named := !strings.Contains(pkg, "/") && (goPackageName(importPath) == pkg || spec.Name == nil && names[i] == pkg)
			if importPath != pkg && !named {
				continue
			}
			switch names[i] {
			case "":
				unnamed = true
			case ".":
				bare[member] = append(bare[member], symbol)
			default:
				local := names[i] + "." + member
				if !slices.Contains(members[local], symbol) {
					members[local] = append(members[local], symbol)
				}
			}
		}
	}
	calls := map[ast.Expr]bool{}
	add := func(node ast.Expr, symbols []string) {
		at := fset.PositionFor(node.Pos(), false)
		for _, symbol := range symbols {
			uses = append(uses, SymbolUse{File: file, Line: at.Line, Column: at.Column - 1, Symbol: symbol, Call: calls[node], Source: sourceLine(source, at.Line)})
		}
	}
	unresolved := map[*ast.Ident]bool{}
	for _, ident := range parsed.Unresolved {
		unresolved[ident] = true
	}
	// samePackage reports a use of a name this file declares itself.
	samePackage := func(ident *ast.Ident) bool {
		return ident.Obj != nil && ident.Obj == parsed.Scope.Lookup(ident.Name) && ident.Obj.Pos() != ident.Pos()
	}
	keys := map[*ast.Ident]bool{} // field names in composite literals
	ast.Inspect(parsed, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok {
				keys[key] = true
			}
		case *ast.CallExpr:
			calls[ast.Unparen(node.Fun)] = true
		case *ast.SelectorExpr:
			// Obj is set when a local variable hides the package name.
			if pkg, ok := node.X.(*ast.Ident); ok && pkg.Obj == nil {
				add(node, members[pkg.Name+"."+node.Sel.Name])
			}
		case *ast.Ident:
			if !keys[node] && (unresolved[node] || samePackage(node)) {
				add(node, bare[node.Name])
			}
		}
		return true
	})
	return uses, unnamed, parseErr
}

// jsGlobals hold every global as a member.
var jsGlobals = map[string]bool{"window": true, "globalThis": true, "self": true, "global": true}

// jsRenames finds "useEffect as fx" so the second name is looked up too. It is
// read from text; the syntax tree confirms which ones are imports.
var jsRenames = regexp.MustCompile(`([\w$]+)\s+as\s+([\w$]+)`)

func jsSymbolMatches(ctx context.Context, root string, files []string, sources map[string][]byte, symbols []string) (map[string][]ScanMatch, []string, error) {
	names := map[string]bool{}
	for _, symbol := range symbols {
		// A Go symbol such as net/http.Get is not a JavaScript name.
		if !strings.Contains(symbol, "/") {
			for _, part := range strings.Split(symbol, ".") {
				names[part] = true
			}
		}
	}
	renamed := map[string]bool{}
	for _, file := range files {
		for _, match := range jsRenames.FindAllSubmatch(sources[file], -1) {
			if names[string(match[1])] {
				renamed[string(match[2])] = true
			}
		}
	}
	for name := range renamed {
		names[name] = true
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	languages := map[string]bool{}
	for _, file := range files {
		languages[jsGrammar(file)] = true
	}
	byFile, err := runAstGrepRules(ctx, root, jsSymbolRules(ordered, languages), files)
	return byFile, ordered, err
}

// jsUseRules find a set of names and the imports that bind them.
const jsUseRules = `id: LANG-symbol-call
language: LANG
rule:
  any:
    - {kind: identifier, regex: 'NAMES'}
    - kind: member_expression
      all:
        - has: {field: property, regex: 'NAMES'}
        - has: {field: object, pattern: $OBJ}
  inside: {kind: call_expression, field: function}
---
id: LANG-symbol-ref
language: LANG
rule:
  any:
    - {kind: identifier, regex: 'NAMES'}
    - {kind: shorthand_property_identifier, regex: 'NAMES'}
    - kind: member_expression
      all:
        - has: {field: property, regex: 'NAMES'}
        - has: {field: object, pattern: $OBJ}
  not:
    any:
      - inside: {kind: call_expression, field: function}
      - inside: {any: [{kind: import_specifier}, {kind: import_clause}, {kind: namespace_import}CLOSING]}
      - inside: {kind: export_specifier, field: alias}
      - inside: {kind: for_in_statement, field: left}TYPEQUERY
---
id: LANG-symbol-import
language: LANG
rule:
  kind: import_specifier
  all:
    - has: {field: name, pattern: $NAME}
    - has: {field: alias, pattern: $ALIAS}
    - has: {kind: identifier, regex: 'NAMES'}
---
id: LANG-symbol-module
language: LANG
rule:
  kind: identifier
  any:
    - inside: {kind: import_clause}
    - inside: {kind: namespace_import}IMPORTREQUIRE
    - inside:
        kind: variable_declarator
        field: name
        has: REQUIRED
---
id: LANG-symbol-pick
language: LANG
rule:
  any:
    - {kind: shorthand_property_identifier_pattern, pattern: $NAME, regex: 'NAMES'}
    - kind: pair_pattern
      has: {field: key, pattern: $NAME, regex: 'NAMES'}
  inside:
    kind: object_pattern
    inside:
      kind: variable_declarator
      field: name
      has: {field: value, pattern: $VAL}
---
id: LANG-symbol-export
language: LANG
rule:
  regex: 'NAMES'
  any:
    - any: [{kind: identifier}CLASSNAME]
      inside:
        any: [{kind: function_declaration}, {kind: generator_function_declaration}, {kind: class_declaration}]
        field: name
        inside: {kind: export_statement}
    - kind: identifier
      inside:
        kind: variable_declarator
        field: name
        inside:
          any: [{kind: lexical_declaration}, {kind: variable_declaration}]
          inside: {kind: export_statement}
---
id: LANG-symbol-error
language: LANG
rule: {kind: ERROR}`

// jsRequired is the value of a variable that holds a whole module.
const jsRequired = `{field: value, any: [{kind: call_expression, has: {field: function, regex: '^require$'}}, {kind: await_expression, has: {kind: call_expression, has: {field: function, kind: import}}}]}`

// jsScopeRules find where a name is bound to something else. Each name has its
// own copy, because a match does not say which of several names it declares.
const jsScopeRules = `id: LANG-symbol-scope-INDEX
language: LANG
rule:
  any:
    - all:
        - any: [{kind: function_declaration}, {kind: function_expression}, {kind: generator_function}, {kind: generator_function_declaration}, {kind: arrow_function}, {kind: method_definition}]
        - any:
            - has: {field: parameter, kind: identifier, regex: 'NAME'}
            - has:
                field: parameters
                has:
                  stopBy: end
                  any: [{kind: identifier}, {kind: shorthand_property_identifier_pattern}]
                  regex: 'NAME'
                  not:
                    any:
                      - inside: {field: value, stopBy: {kind: formal_parameters}, any: PARAMS}
                      - inside: {kind: assignment_pattern, field: right, stopBy: {kind: formal_parameters}}
                      - inside: {kind: object_assignment_pattern, field: right, stopBy: {kind: formal_parameters}}TYPES
    - kind: catch_clause
      has: {field: parameter, regex: 'NAME'}
    - any: [{kind: program}, {kind: statement_block}, {kind: switch_case}, {kind: for_statement}]
      has:
        any:
          - any: [{kind: function_declaration}, {kind: generator_function_declaration}, {kind: class_declaration}]
            has: {field: name, regex: 'NAME'}
          - any: [{kind: lexical_declaration}, {kind: variable_declaration}]
            has:
              kind: variable_declarator
              has: {field: name, kind: identifier, regex: 'NAME'}
              not: {has: REQUIRED}
---
id: LANG-symbol-destructure-INDEX
language: LANG
rule:
  any: [{kind: program}, {kind: statement_block}, {kind: switch_case}]
  has:
    any: [{kind: lexical_declaration}, {kind: variable_declaration}]
    has:
      kind: variable_declarator
      all:
        - has: {field: value, pattern: $VAL}
        - has:
            field: name
            any: [{kind: object_pattern}, {kind: array_pattern}]
            has:
              stopBy: end
              any: [{kind: shorthand_property_identifier_pattern}, {kind: identifier}]
              regex: 'NAME'`

func jsSymbolRules(names []string, languages map[string]bool) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	any := "^(" + strings.Join(quoted, "|") + ")$"
	var out []string
	for _, language := range []string{"typescript", "tsx", "javascript"} {
		if !languages[language] {
			continue
		}
		params, types, typeQuery := "[{kind: required_parameter}, {kind: optional_parameter}]", "\n                      - inside: {kind: type_annotation, stopBy: {kind: formal_parameters}}\n                      - inside: {kind: function_type, stopBy: end}", "\n      - inside: {any: [{kind: type_query}, {kind: function_type}, {kind: method_signature}, {kind: function_signature}, {kind: call_signature}], stopBy: end}"
		importRequire := "\n    - inside: {kind: import_require_clause}"
		if language == "javascript" {
			params, types, typeQuery, importRequire = "[{kind: assignment_pattern}]", "", "", ""
		}
		className, closing := ", {kind: type_identifier}", ", {kind: jsx_closing_element}"
		switch language {
		case "javascript":
			className = ""
		case "typescript":
			closing = ""
		}
		out = append(out, strings.NewReplacer("LANG", language, "NAMES", any, "TYPEQUERY", typeQuery, "CLASSNAME", className, "CLOSING", closing, "IMPORTREQUIRE", importRequire, "REQUIRED", jsRequired).Replace(jsUseRules))
		for i, name := range quoted {
			out = append(out, strings.NewReplacer("LANG", language, "INDEX", strconv.Itoa(i), "NAME", "^"+name+"$", "PARAMS", params, "TYPES", types, "REQUIRED", jsRequired).Replace(jsScopeRules))
		}
	}
	return strings.Join(out, "\n---\n")
}

type byteRange struct{ start, end int }

// jsSymbols turns the matches of one file into uses. broken reports a syntax
// error in the file.
func jsSymbols(file string, matches []ScanMatch, names, symbols []string) (uses []SymbolUse, broken bool) {
	of := func(match ScanMatch, name string) string { return match.MetaVariables.Single[name].Text }
	aliases, modules, hidden := map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, match := range matches {
		switch _, rule, _ := strings.Cut(match.RuleID, "-symbol-"); rule {
		case "import":
			aliases[of(match, "ALIAS")] = of(match, "NAME")
		case "module":
			modules[match.Text] = true
		case "export":
			hidden[match.Text] = true
		case "error":
			broken = true
		}
	}
	// module reports whether text is an object whose members are the symbols
	// themselves, not a method that shares the name.
	module := func(text string) bool {
		return modules[text] || jsGlobals[text] || strings.HasPrefix(text, "require(") || strings.HasPrefix(text, "await import(")
	}
	scopes := map[string][]byteRange{}
	for _, match := range matches {
		_, rule, _ := strings.Cut(match.RuleID, "-symbol-")
		kind, index, _ := strings.Cut(rule, "-")
		if kind != "scope" && (kind != "destructure" || module(of(match, "VAL"))) {
			continue
		}
		if i, err := strconv.Atoi(index); err == nil && i < len(names) {
			scopes[names[i]] = append(scopes[names[i]], byteRange{match.Range.ByteOffset.Start, match.Range.ByteOffset.End})
		}
	}
	seen := map[byteRange]bool{}
	for _, match := range matches {
		_, rule, _ := strings.Cut(match.RuleID, "-symbol-")
		at := byteRange{match.Range.ByteOffset.Start, match.Range.ByteOffset.End}
		if rule != "call" && rule != "ref" && rule != "pick" || seen[at] {
			continue
		}
		name, object := match.Text, of(match, "OBJ")
		switch {
		case rule == "pick":
			name, object = of(match, "NAME"), of(match, "VAL")
		case object != "":
			name = match.Text[strings.LastIndex(match.Text, ".")+1:]
		}
		for _, symbol := range symbols {
			// "const { useEffect } = React" binds the name; its calls are the uses.
			if !jsRefersTo(symbol, name, object, aliases, module) || rule == "pick" && match.Text == name && !strings.Contains(symbol, ".") {
				continue
			}
			head := name
			if object != "" {
				head = object
			}
			if rule != "pick" && (hidden[head] || slices.ContainsFunc(scopes[head], func(scope byteRange) bool { return scope.start <= at.start && at.end <= scope.end })) {
				continue
			}
			seen[at] = true
			uses = append(uses, SymbolUse{File: file, Line: match.Range.Start.Line + 1, Column: match.Range.Start.Column, Symbol: symbol, Call: rule == "call"})
		}
	}
	return uses, broken
}

func jsRefersTo(symbol, name, object string, aliases map[string]string, module func(string) bool) bool {
	owner, member := "", symbol
	if dot := strings.LastIndex(symbol, "."); dot >= 0 {
		owner, member = symbol[:dot], symbol[dot+1:]
	}
	if object == "" {
		if imported, ok := aliases[name]; ok {
			name = imported
		}
		return owner == "" && name == member
	}
	if name != member {
		return false
	}
	if owner == "" {
		return module(object)
	}
	// "ownerWindow.setTimeout" also covers this.app.ownerWindow.setTimeout.
	return object == owner || strings.HasSuffix(object, "."+owner)
}

// runAstGrepRules runs rules, one YAML document each, over files and groups the
// matches by root-relative path.
func runAstGrepRules(ctx context.Context, root, rules string, files []string) (map[string][]ScanMatch, error) {
	binary := findAstGrepBinary()
	if isWindowsCmdShim(binary) {
		binary = resolveCmdShimTarget(binary)
	}
	if binary == "" {
		return nil, ErrAstGrepNotFound
	}
	// A rules file, not --inline-rules: symbol rules grow with the names,
	// and Windows caps a command line at 32 KiB.
	dir, err := os.MkdirTemp("", "codemap-rules-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.Mkdir(filepath.Join(dir, "rules"), 0o700); err != nil {
		return nil, err
	}
	config := filepath.Join(dir, "sgconfig.yml")
	for name, body := range map[string]string{
		config:                                   "ruleDirs:\n  - rules\n",
		filepath.Join(dir, "rules", "rules.yml"): rules,
	} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			return nil, err
		}
	}
	args := []string{"scan", "--json=compact", "--config", config}

	batches := batchPaths(files, astGrepBatchArgBytes)
	results, errs := make([][]ScanMatch, len(batches)), make([]error, len(batches))
	sem := make(chan struct{}, max(1, astGrepParallelism))
	var wg sync.WaitGroup
	for i, batch := range batches {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			results[i], errs[i] = runAstGrepBatch(ctx, root, binary, args, batch)
		}()
	}
	wg.Wait()
	byFile := map[string][]ScanMatch{}
	for i := range batches {
		if errs[i] != nil {
			return nil, errs[i]
		}
		for _, match := range results[i] {
			file := strings.TrimPrefix(filepath.ToSlash(match.File), "./")
			byFile[file] = append(byFile[file], match)
		}
	}
	return byFile, nil
}
