package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"codemap/internal/projectpath"
)

// cachedRepo writes enough files to be cached, all changed long ago.
func cachedRepo(t *testing.T) (root string, write func(name, body string, age time.Duration)) {
	t.Helper()
	if s, err := NewAstGrepScanner(); err != nil || !s.Available() {
		t.Skip("ast-grep is not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	root = projectpath.CanonicalPath(t.TempDir())
	write = func(name, body string, age time.Duration) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, time.Now(), time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range analysisCacheMinFiles {
		write(fmt.Sprintf("f%03d.go", i), fmt.Sprintf("package a\n\nimport \"fmt\"\n\nfunc F%d() { fmt.Println() }\n", i), time.Hour)
	}
	write("Model.swift", "class Base {}\nclass Model: Base { func load() {} }\n", time.Hour)
	write("empty.go", "package a\n", time.Hour)
	return root, write
}

func analysesByPath(t *testing.T, root string) map[string]FileAnalysis {
	t.Helper()
	s, err := NewAstGrepScanner()
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := s.ScanDirectory(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]FileAnalysis{}
	for _, a := range outcome.Analyses {
		out[a.Path] = a
	}
	return out
}

func TestAnalysisCacheGivesTheSameAnswers(t *testing.T) {
	root, write := cachedRepo(t)
	// The files were created just now, which is too recent to record where the
	// system reports it. Wait that out once.
	time.Sleep(racyWindow + 100*time.Millisecond)
	first := analysesByPath(t, root)
	s, _ := NewAstGrepScanner()
	key := analysisCacheKey(s.binary, s.inlineRules)
	recorded := loadAnalysisCache(root, key)
	if len(recorded) != analysisCacheMinFiles+2 {
		t.Fatalf("recorded %d files", len(recorded))
	}
	if second := analysesByPath(t, root); !reflect.DeepEqual(first, second) {
		t.Fatal("a scan from the cache differs from the first")
	}
	if len(first["Model.swift"].swiftDecls) == 0 {
		t.Error("the fixture has no Swift declarations to keep")
	}
	if loadAnalysisCache(root, key+"x") != nil {
		t.Error("analyses made by other rules or binaries must not be used")
	}

	// Same size and same modification time, as after git checkout or a tool
	// that restores times: only the change time can tell.
	write("f001.go", "package a\n\nimport \"fmt\"\n\nfunc G1() { fmt.Println() }\n", time.Hour)
	if err := os.Remove(filepath.Join(root, "f002.go")); err != nil {
		t.Fatal(err)
	}
	write("new.go", "package a\n\nfunc New() {}\n", time.Hour)
	third := analysesByPath(t, root)
	if got := third["f001.go"].Functions; !slices.Equal(got, []string{"G1"}) {
		t.Errorf("an edited file kept its old answer: %v", got)
	}
	if _, ok := third["f002.go"]; ok {
		t.Error("a deleted file is still there")
	}
	if got := third["new.go"].Functions; !slices.Equal(got, []string{"New"}) {
		t.Errorf("new file: %v", got)
	}

	dir, err := projectpath.StateDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, analysisCacheFile), []byte("not a cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	fourth := analysesByPath(t, root)
	for path, want := range third {
		if !reflect.DeepEqual(fourth[path], want) {
			t.Errorf("with a damaged cache: got %#v, want %#v", fourth[path], want)
		}
	}
	if len(fourth) != len(third) {
		t.Errorf("with a damaged cache: %d files, want %d", len(fourth), len(third))
	}
}

func TestAnalysisCacheSkipsFilesStillBeingWritten(t *testing.T) {
	root, write := cachedRepo(t)
	write("hot.go", "package a\n\nfunc One() {}\n", 0)
	analysesByPath(t, root)
	s, _ := NewAstGrepScanner()
	if _, ok := loadAnalysisCache(root, analysisCacheKey(s.binary, s.inlineRules))["hot.go"]; ok {
		t.Error("a second write in the same moment would go unseen")
	}
}

func TestOneProcessParsesWhileOthersWait(t *testing.T) {
	root, _ := cachedRepo(t)
	release := takeAnalysisTurn(context.Background(), root)
	got := make(chan func())
	go func() { got <- takeAnalysisTurn(context.Background(), root) }()
	select {
	case <-got:
		t.Fatal("two held the turn at once")
	case <-time.After(200 * time.Millisecond):
	}
	release()
	second := <-got
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	takeAnalysisTurn(ctx, root)() // a command out of time does not wait
	second()

	// A holder that died leaves its lock behind, and nothing touches it.
	dir, _ := projectpath.CheckedRuntimeCodemapDir(root)
	lock := filepath.Join(dir, analysisTurnFile)
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	takeAnalysisTurn(context.Background(), root)()
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("waited %s for a dead process", took)
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Errorf("lock left behind: %v", err)
	}
}
