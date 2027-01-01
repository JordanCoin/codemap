package runtimefile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestWriteAtomicWithPreservesDestinationAfterWriteFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("encode failed")
	err := WriteAtomicWith(path, 0o644, func(w io.Writer) error {
		_, _ = w.Write([]byte("partial"))
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old" {
		t.Fatalf("destination = %q, want old", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("directory entries = %d, want 1", len(entries))
	}
}

func TestWriteAtomicWithReplacesDestination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomicWith(path, 0o644, func(w io.Writer) error {
		_, err := io.WriteString(w, "new")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Fatalf("content = %q, want new", data)
	}
}

// Every state write and read refuses a planted symlink, leaving its target
// untouched.
func TestEveryStateAccessRefusesAPlantedLink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "state.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if f, err := OpenAppend(link, 0o600); err == nil {
		_, _ = f.Write([]byte("leak\n"))
		_ = f.Close()
		t.Error("OpenAppend followed the link")
	}
	if err := WriteAtomic(link, []byte("leak\n"), 0o600); err == nil {
		t.Error("WriteAtomic replaced the link")
	}
	if _, err := Read(link); err == nil {
		t.Error("Read followed the link")
	}
	if f, err := OpenRead(link); err == nil {
		_ = f.Close()
		t.Error("OpenRead followed the link")
	}
	if data, _ := os.ReadFile(outside); string(data) != "mine\n" {
		t.Fatalf("outside file changed: %q", data)
	}
}

func TestRetryBusyIsBoundedAndOnlyRetriesABusyFile(t *testing.T) {
	calls := 0
	err := RetryBusy(20*time.Millisecond, func() error { calls++; return ErrSharingViolation })
	if !errors.Is(err, ErrSharingViolation) || calls < 2 {
		t.Fatalf("held file: err = %v after %d calls, want the violation after retries", err, calls)
	}
	calls = 0
	err = RetryBusy(time.Minute, func() error { calls++; return os.ErrNotExist })
	if !errors.Is(err, os.ErrNotExist) || calls != 1 {
		t.Fatalf("missing file: err = %v after %d calls, want one call", err, calls)
	}
}

// A link swapped in after the check must not be read, and a path that never
// settles is refused as unsafe rather than read or reported as busy.
func TestOpenReadRefusesAPathChangedAfterTheCheck(t *testing.T) {
	t.Cleanup(func() { beforeOpen = func() {} })
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	reset := func() {
		_ = os.Remove(path)
		if err := os.WriteFile(path, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(name string) {
		t.Helper()
		f, err := OpenRead(path)
		if err == nil {
			data, _ := io.ReadAll(f)
			_ = f.Close()
			t.Fatalf("%s: OpenRead returned a file holding %q", name, data)
		}
		if !errors.Is(err, ErrUnsafe) {
			t.Fatalf("%s: err = %v, want ErrUnsafe", name, err)
		}
	}

	reset()
	swapped := false
	beforeOpen = func() {
		if !swapped {
			swapped = true
			_ = os.Remove(path)
			if err := os.Symlink(outside, path); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}
	}
	refused("link swapped in")

	// Windows resolves the identity of the Lstat result lazily, from the path,
	// when SameFile runs: a regular file renamed in compares equal and is read.
	// That file is what the path names, so only the Unix refusal is asserted.
	if runtime.GOOS == "windows" {
		return
	}
	reset()
	beforeOpen = func() {
		next := filepath.Join(dir, "next")
		if err := os.WriteFile(next, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, path); err != nil {
			t.Fatal(err)
		}
	}
	refused("path keeps changing")
}
