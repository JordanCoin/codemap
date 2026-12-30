package scanner

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var errGoFallbackUnavailable = errors.New("go dependency fallback unavailable")

func buildGoFallbackOutcome(ctx context.Context, root string, files []FileInfo) (ScanOutcome, error) {
	var analyses []FileAnalysis
	// Count only dependency-bearing files in the recovery note: type/const-only
	// files produce no analysis, so including them would read as data loss.
	goFiles := 0
	dependencyFiles := 0
	skipped := 0
	fset := token.NewFileSet()

	// Unlike ScanFiles, the ast-grep primary excludes hidden directories and
	// nested git repos; mirror that here so the fallback doesn't contribute
	// phantom importers from files the primary would never have seen.
	nestedRepos := findNestedGitRepos(root)
	for _, file := range files {
		if goFallbackFileExcluded(file.Path, nestedRepos) {
			continue
		}
		if !strings.EqualFold(filepath.Ext(file.Path), ".go") {
			continue
		}
		goFiles++
		if err := ctx.Err(); err != nil {
			return ScanOutcome{}, err
		}

		path := keyPath(file.Path)
		parsed, err := parser.ParseFile(fset, filepath.Join(root, path), nil, parser.SkipObjectResolution)
		if err != nil {
			skipped++
			continue
		}

		analysis := FileAnalysis{Path: path, Language: "go"}
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err == nil && importPath != "" {
				analysis.Imports = append(analysis.Imports, importPath)
				analysis.ImportSites = append(analysis.ImportSites, ImportSite{Specifier: importPath, Line: fset.Position(spec.Pos()).Line})
			}
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			// Skip methods; ast-grep only reports function_declaration.
			if ok && function.Recv == nil && function.Name != nil && function.Name.Name != "" {
				analysis.Functions = append(analysis.Functions, function.Name.Name)
			}
		}
		analysis.Imports = dedupe(analysis.Imports)
		analysis.Functions = dedupe(analysis.Functions)
		if len(analysis.Imports) > 0 || len(analysis.Functions) > 0 {
			analyses = append(analyses, analysis)
			dependencyFiles++
		}
	}

	if len(analyses) == 0 {
		return ScanOutcome{}, errGoFallbackUnavailable
	}
	sort.Slice(analyses, func(i, j int) bool {
		return analyses[i].Path < analyses[j].Path
	})

	detail := fmt.Sprintf("Go parser fallback recovered %d of %d Go files with dependency references", len(analyses), dependencyFiles)
	if skipped > 0 {
		detail += fmt.Sprintf(" (skipped %d with parse errors)", skipped)
	}
	return ScanOutcome{
		Analyses: analyses,
		Sources: []ScanSourceOutcome{{
			Name:      "go-parser",
			Status:    ScanSourceFallback,
			Detail:    detail,
			Languages: []string{"go"},
		}},
	}, nil
}

// goFallbackFileExcluded reports whether path lies in a hidden directory or
// under one of the given nested-repo subtrees, matching what the ast-grep
// primary would have skipped.
func goFallbackFileExcluded(path string, nestedRepos []string) bool {
	dir := pathpkg.Dir(keyPath(path))
	if dir != "." {
		for _, part := range strings.Split(dir, "/") {
			if strings.HasPrefix(part, ".") {
				return true
			}
		}
	}
	for _, repo := range nestedRepos {
		if path == repo || strings.HasPrefix(path, repo+"/") {
			return true
		}
	}
	return false
}
