package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// findIn returns "line symbol call|ref" for each use in one file.
func findIn(t *testing.T, name, body string, symbols ...string) ([]string, SymbolScan) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	scan, err := FindSymbols(context.Background(), root, []string{name}, symbols)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, use := range scan.Uses {
		kind := "ref"
		if use.Call {
			kind = "call"
		}
		got = append(got, fmt.Sprintf("%d %s %s", use.Line, use.Symbol, kind))
	}
	return got, scan
}

func TestFindSymbolsJavaScript(t *testing.T) {
	if !NewAstGrepAnalyzer().Available() {
		t.Skip("ast-grep not available")
	}
	const E, T = "useEffect", "setTimeout"
	cases := []struct {
		name, body string
		symbols    []string
		want       string // joined with "; "
	}{
		{"named import", "import { useEffect } from 'react'\nuseEffect(f)", []string{E}, "2 useEffect call"},
		{"renamed import", "import { useEffect as fx } from 'react'\nfx(f)", []string{E}, "2 useEffect call"},
		{"namespace and default import", "import React from 'react'\nimport * as R from 'react'\nReact.useEffect(f)\nR.useEffect(f)\nR?.useEffect(f)", []string{E}, "3 useEffect call; 4 useEffect call; 5 useEffect call"},
		{"require", "const { useEffect } = require('react')\nuseEffect(f)\nrequire('react').useEffect(f)", []string{E}, "2 useEffect call; 3 useEffect call"},
		{"module in a variable", "const React = require('react')\nReact.useEffect(f)", []string{E}, "2 useEffect call"},
		{"module in a variable, dotted", "const React = require('react')\nReact.useEffect(f)", []string{"React.useEffect"}, "2 React.useEffect call"},
		{"awaited module", "async function f() { const React = await import('react'); React.useEffect(f) }", []string{E}, "1 useEffect call"},
		{"both spellings", "window.setTimeout(f)", []string{T, "window.setTimeout"}, "1 setTimeout call; 1 window.setTimeout call"},
		{"destructured from a module", "import React from 'react'\nconst { useEffect, useEffect: fx } = React\nuseEffect(f)", []string{E}, "2 useEffect ref; 3 useEffect call"},
		{"global and its owners", "setTimeout(f)\nwindow.setTimeout(f)\nglobalThis.setTimeout(f)\nsetTimeout?.(f)", []string{T}, "1 setTimeout call; 2 setTimeout call; 3 setTimeout call; 4 setTimeout call"},
		{"passed, stored, re-exported", "defer(setTimeout)\nconst later = setTimeout\nconst o = { setTimeout, b: setTimeout }\nexport { useEffect } from 'react'", []string{T, E}, "1 setTimeout ref; 2 setTimeout ref; 3 setTimeout ref; 3 setTimeout ref; 4 useEffect ref"},
		{"default value", "function f(wait = setTimeout) { }", []string{T}, "1 setTimeout ref"},
		{"dotted", "Date.now()\nwindow.Date.now()\nother.now()\nconst { now } = Date\nnow()", []string{"Date.now"}, "1 Date.now call; 2 Date.now call; 4 Date.now ref"},
		{"dotted owner of a longer path", "this.app.ownerWindow.setTimeout(f)\nmyownerWindow.setTimeout(f)", []string{"ownerWindow.setTimeout"}, "1 ownerWindow.setTimeout call"},
		{"bound", "setTimeout.bind(window)\nwindow.setTimeout.bind(window)", []string{T}, "1 setTimeout ref; 2 setTimeout ref"},
		{"component", "import { Modal } from 'ui'\nexport const a = <Modal>x</Modal>", []string{"Modal"}, "2 Modal ref"},
		{"two on a line", "setTimeout(f); setTimeout(g)", []string{T}, "1 setTimeout call; 1 setTimeout call"},

		{"text, keys, methods", "// setTimeout(f)\nconst s = 'setTimeout()'\nqueue.setTimeout(f)\nconst o = { setTimeout: 1 }\nclass C { setTimeout() {} }", []string{T}, ""},
		{"import alone", "import { useEffect } from 'react'", []string{E}, ""},
		{"renamed to the name", "import { wait as setTimeout } from './wait'\nsetTimeout(f)", []string{T}, ""},
		{"parameter", "function f(setTimeout) { setTimeout(g) }\nconst h = setTimeout => setTimeout(g)\nfunction i({ setTimeout }) { setTimeout(g) }", []string{T}, ""},
		{"local function", "function setTimeout() {}\nsetTimeout(f)", []string{T}, ""},
		{"exported local", "export const setTimeout = () => {}\nsetTimeout(f)", []string{T}, ""},
		{"destructured from elsewhere", "const { setTimeout } = props\nsetTimeout(f)", []string{T}, ""},
		{"a block only hides inside", "{ const setTimeout = x; setTimeout(f) }\nsetTimeout(f)", []string{T}, "2 setTimeout call"},
		{"one hidden name, one not", "function f(setTimeout) { setTimeout(useEffect) }", []string{T, E}, "1 useEffect ref"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, ext := range []string{".tsx", ".jsx", ".ts"} {
				if ext == ".ts" && tc.name == "component" {
					continue
				}
				got, scan := findIn(t, "a"+ext, tc.body, tc.symbols...)
				if strings.Join(got, "; ") != tc.want || len(scan.Unparsed) > 0 {
					t.Errorf("%s: got %q, want %q; unparsed %v", ext, strings.Join(got, "; "), tc.want, scan.Unparsed)
				}
			}
		})
	}
	body := "type T = ReturnType<typeof setTimeout>\nfunction f(a: typeof setTimeout, cb: (setTimeout: number) => void) { setTimeout(cb) }"
	if got, _ := findIn(t, "a.ts", body, T); !slices.Equal(got, []string{"2 setTimeout call"}) {
		t.Errorf("types: %q", got)
	}
}

func TestFindSymbolsGo(t *testing.T) {
	cases := []struct{ name, body, symbol, want string }{
		{"member", "import \"time\"\nfunc f() { time.Sleep(1) }", "time.Sleep", "3 time.Sleep call"},
		{"alias and value", "import tm \"time\"\nvar s = tm.Sleep", "time.Sleep", "3 time.Sleep ref"},
		{"dot import", "import . \"time\"\nfunc f() { Sleep(1) }", "time.Sleep", "3 time.Sleep call"},
		{"full path", "import \"math/rand/v2\"\nvar n = rand.IntN(3)", "math/rand/v2.IntN", "3 math/rand/v2.IntN call"},
		{"package name", "import \"math/rand\"\nvar n = rand.Intn(3)", "rand.Intn", "3 rand.Intn call"},
		{"builtin", "func f() {\n panic(1) }", "panic", "3 panic call"},
		{"same package, same file", "func f() { load(); _ = T{load: 1} }\nfunc load() {}\ntype T struct{ load int }", "load", "2 load call"},
		{"name unlike the path", "import \"github.com/segmentio/kafka-go\"\nvar r = kafka.NewReader(1)", "github.com/segmentio/kafka-go.NewReader", "3 github.com/segmentio/kafka-go.NewReader call"},
		{"name unlike the path, by name", "import \"github.com/nats-io/nats.go\"\nvar r = nats.Connect(1)", "nats.Connect", "3 nats.Connect call"},
		{"package variable of another file", "import \"os\"\nvar _ = os.Args\nfunc f() { log.Print(1) }", "log.Print", ""},
		{"other package", "import \"math/rand\"\nvar n = rand.Intn(3)", "crypto/rand.Intn", ""},
		{"local variable", "import \"time\"\nvar _ time.Time\nfunc f(time clock) { time.Sleep(1) }", "time.Sleep", ""},
		{"text", "// time.Sleep(1)\nvar s = \"time.Sleep\"", "time.Sleep", ""},
	}
	for _, tc := range cases {
		if got, scan := findIn(t, "a.go", "package a\n"+tc.body, tc.symbol); strings.Join(got, "; ") != tc.want || len(scan.Unparsed) > 0 {
			t.Errorf("%s: got %q, want %q (%v)", tc.name, got, tc.want, scan.Unparsed)
		}
	}
}

func TestFindSymbolsNamesFilesItCannotRead(t *testing.T) {
	if _, scan := findIn(t, "a.go", "package a\nimport \"time\"\nfunc f() { time.Sleep( }", "time.Sleep"); len(scan.Unparsed) != 1 {
		t.Errorf("Go syntax error: %+v", scan)
	}
	if got, scan := findIn(t, "a.go", "package a\nimport \"example.com/x-lib\"\nvar r = other.New()", "example.com/x-lib.New"); len(got) != 0 || len(scan.UnnamedImports) != 1 {
		t.Errorf("unnamed import: %q %+v", got, scan)
	}
	if got, _ := findIn(t, "b.go", "package a\nimport \"math/rand\"\nvar n = rand.Intn(3)", "rand.Intn", "math/rand.Intn"); len(got) != 2 {
		t.Errorf("both spellings: %q", got)
	}
	if !NewAstGrepAnalyzer().Available() {
		t.Skip("ast-grep not available")
	}
	if got, _ := findIn(t, "c.ts", "import React = require('react')\nReact.useEffect(f)", "useEffect"); !slices.Equal(got, []string{"2 useEffect call"}) {
		t.Errorf("import = require: %q", got)
	}
	if _, scan := findIn(t, "a.ts", "const = = ) setTimeout(", "setTimeout"); len(scan.Unparsed) != 1 {
		t.Errorf("TS syntax error: %+v", scan)
	}
	if got, scan := findIn(t, "a.js", "setTimeout(f);"+strings.Repeat("a();", astGrepMaxLineBytes/4), "setTimeout"); len(scan.LongLines) != 1 || len(got) != 0 {
		t.Errorf("long line: %q %+v", got, scan.LongLines)
	}
}
