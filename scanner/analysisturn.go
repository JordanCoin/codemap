package scanner

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"codemap/internal/projectpath"
)

// Several sub-agents often start on one repository together. Each used to
// parse all of it, and on a busy machine some of that timed out, so the same
// question got different answers. Now one parses and the others wait for what
// it records.

const (
	analysisTurnFile = "analyses.lock"
	// A holder touches its lock every beat. One that stopped is gone.
	analysisTurnBeat  = 500 * time.Millisecond
	analysisTurnStale = 5 * time.Second
)

// analysisTurnWait bounds how long one command waits for another. After that
// it parses for itself, as if it were alone.
var analysisTurnWait = 60 * time.Second

// takeAnalysisTurn waits until no other process is parsing root. Without a
// state directory, or when the wait runs out, it goes ahead.
func takeAnalysisTurn(ctx context.Context, root string) (release func()) {
	dir, err := projectpath.CheckedRuntimeCodemapDir(root)
	if err != nil {
		return func() {}
	}
	lock := filepath.Join(dir, analysisTurnFile)
	deadline := time.Now().Add(analysisTurnWait)
	for {
		file, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = file.Close()
			return holdAnalysisTurn(lock)
		}
		info, err := os.Lstat(lock)
		switch {
		case err == nil && !info.Mode().IsRegular():
			return func() {}
		case err == nil && time.Since(info.ModTime()) > analysisTurnStale:
			if os.Remove(lock) != nil {
				return func() {}
			}
			continue
		case err != nil && !os.IsNotExist(err) || time.Now().After(deadline):
			return func() {}
		}
		select {
		case <-ctx.Done():
			return func() {}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func holdAnalysisTurn(lock string) (release func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(analysisTurnBeat)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-tick.C:
				_ = os.Chtimes(lock, now, now)
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		_ = os.Remove(lock)
	}
}
