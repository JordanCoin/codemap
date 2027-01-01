package runtimefile

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"
)

// ErrSharingViolation is Windows ERROR_SHARING_VIOLATION. The file calls
// retried here never return this errno on Unix.
const ErrSharingViolation = syscall.Errno(32)

// busyWait bounds how long a read or a replace waits for the other side.
const busyWait = time.Second

// errReplaced means the path named a different file by the time it was opened.
var errReplaced = errors.New("file replaced while opening")

// RetryBusy repeats op for up to wait while another process has the file open:
// Windows then refuses to delete or replace it, and refuses to open a file
// that is just being replaced.
func RetryBusy(wait time.Duration, op func() error) error {
	deadline := time.Now().Add(wait)
	for {
		err := op()
		if !isBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

// Windows reports a rename onto an open file as access denied, errno 5, which
// is EIO on Unix.
func isBusy(err error) bool {
	return errors.Is(err, errReplaced) || errors.Is(err, ErrSharingViolation) ||
		runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(5))
}

// Replace renames source over destination, waiting out short-lived readers.
func Replace(source, destination string) error {
	return RetryBusy(busyWait, func() error { return os.Rename(source, destination) })
}
